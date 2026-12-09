package auth

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/auth/oauthtest"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

// clock is a settable clock shared by a fake server and the resolvers that
// talk to it.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// oauthFixture is a fake server and a credentials file of its site holding
// one OAuth login, issued by the server at the clock's start.
type oauthFixture struct {
	srv    *oauthtest.Server
	clock  *clock
	getenv func(string) string
	store  *Store
	login  *oauthtest.Login
}

func newOAuthFixture(t *testing.T) *oauthFixture {
	t.Helper()
	c := newClock()
	srv := oauthtest.New(t)
	srv.Set(func(s *oauthtest.Server) { s.Now = c.Now })
	getenv, _ := testEnv(t, BaseURLEnv, srv.BaseURL())
	fx := &oauthFixture{srv: srv, clock: c, getenv: getenv, store: testStore(t, getenv, srv.BaseURL()), login: srv.Issue()}
	fx.save(t, DefaultProfile, fx.login.AccessToken, fx.login.RefreshToken)
	return fx
}

// save stores an OAuth profile issued now with the server's lifetime.
func (fx *oauthFixture) save(t *testing.T, name, access, refresh string) {
	t.Helper()
	now := fx.clock.Now()
	if _, err := fx.store.SaveProfile(t.Context(), name, Profile{
		Kind: KindOAuth, AccessToken: access, RefreshToken: refresh, LoginID: "login-1", UserID: "user-1",
		IssuedAt: now.UnixMilli(), ExpiresAt: now.Add(15 * time.Minute).UnixMilli(),
	}); err != nil {
		t.Fatal(err)
	}
}

func (fx *oauthFixture) resolver() *Resolver {
	r := NewResolver(fx.getenv, "", "")
	r.Now = fx.clock.Now
	return r
}

// resolve is what a command does before its first request.
func (fx *oauthFixture) resolve(ctx context.Context) (*Credential, error) {
	r := fx.resolver()
	site, err := r.Site()
	if err != nil {
		return nil, err
	}
	return r.ResolveAt(ctx, site)
}

// stored is the default profile and its secrets as the file holds them.
func (fx *oauthFixture) stored(t *testing.T) (*Profile, Secrets) {
	t.Helper()
	f, err := fx.store.Read()
	if err != nil || f == nil || f.Profiles[DefaultProfile] == nil {
		t.Fatalf("Read = %v, %v", f, err)
	}
	p := f.Profiles[DefaultProfile]
	s, err := fx.store.Secrets(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	return p, s
}

func TestRefreshWaitsUntilAThirdOfTheLifetimeIsGone(t *testing.T) {
	cases := map[string]struct {
		elapsed     time.Duration
		wantRefresh bool
	}{
		"4 of 15 minutes gone: the token is used as it is": {4 * time.Minute, false},
		"6 of 15 minutes gone: the token is refreshed":     {6 * time.Minute, true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			fx := newOAuthFixture(t)
			fx.clock.Advance(c.elapsed)
			cred, err := fx.resolve(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			refreshes, _, _, _, _ := fx.srv.Counts()
			want, wantRefreshes := "at_1", 0
			if c.wantRefresh {
				want, wantRefreshes = "at_2", 1
			}
			if oauthtest.Name(cred.Token) != want || refreshes != wantRefreshes {
				t.Errorf("token %s after %d refreshes; want %s after %d", oauthtest.Name(cred.Token), refreshes, want, wantRefreshes)
			}
			p, s := fx.stored(t)
			if oauthtest.Name(s.AccessToken) != want {
				t.Errorf("stored access token %s, want %s", oauthtest.Name(s.AccessToken), want)
			}
			if c.wantRefresh && (s.RefreshToken != "rt_2" || p.IssuedAt != fx.clock.Now().UnixMilli() ||
				p.ExpiresAt != fx.clock.Now().Add(15*time.Minute).UnixMilli() || p.LoginID != "login-1") {
				t.Errorf("stored after the refresh: %+v %+v", p, s)
			}
		})
	}
}

// Agents run the CLI side by side: however many refresh at once, one token
// request goes out, and the rest use what it stored, so no rotated-out
// refresh token ever reaches the server.
func TestConcurrentRefreshesSendOneRequest(t *testing.T) {
	fx := newOAuthFixture(t)
	fx.clock.Advance(10 * time.Minute)
	const n = 8
	tokens := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			cred, err := fx.resolve(t.Context())
			errs[i] = err
			if cred != nil {
				tokens[i] = oauthtest.Name(cred.Token)
			}
		})
	}
	wg.Wait()
	refreshes, replays, _, _, _ := fx.srv.Counts()
	if refreshes != 1 || replays != 0 {
		t.Errorf("%d refresh requests and %d replay revocations; want 1 and 0", refreshes, replays)
	}
	for i := range n {
		if errs[i] != nil || tokens[i] != "at_2" {
			t.Errorf("resolver %d: %q, %v; want at_2", i, tokens[i], errs[i])
		}
	}
}

func TestInvalidGrantMarksTheLoginAndIsNotSentAgain(t *testing.T) {
	fx := newOAuthFixture(t)
	fx.save(t, DefaultProfile, fx.srv.Mint("at_unknown"), "rt_unknown")
	fx.clock.Advance(10 * time.Minute)

	for attempt := 1; attempt <= 2; attempt++ {
		_, err := fx.resolve(t.Context())
		e, ok := errors.AsType[*output.Error](err)
		// A non-production site: the way back names the site to set first,
		// and no command runs as it is.
		if !ok || e.Code != output.CodeAuth || e.ExitCode() != 3 || e.Recovery == nil || e.Recovery.Action != "login" || e.Recovery.Command != "" ||
			!strings.HasPrefix(e.Hint, "With MESHY_BASE_URL_V2 pointing at the site this login came from, run: meshy auth login") {
			t.Fatalf("attempt %d: %v (hint %q); want auth with a login recovery naming the site to set", attempt, err, e.Hint)
		}
		mark, _ := e.Details.(map[string]any)["needs_login"].(*NeedsLogin)
		if mark == nil || mark.Reason != "invalid_grant" || mark.At != fx.clock.Now().UnixMilli() {
			t.Errorf("attempt %d: details %v", attempt, e.Details)
		}
	}
	if seen := fx.srv.Seen("rt_unknown"); seen != 1 {
		t.Errorf("the refused refresh token was sent %d times, want 1", seen)
	}
	p, s := fx.stored(t)
	if p.NeedsLoginReason != "invalid_grant" || p.NeedsLoginAt == 0 || p.Secret != "" || s != (Secrets{}) || p.LoginID != "login-1" {
		t.Errorf("stored profile %+v, secrets %+v; want marked, tokens dropped", p, s)
	}
}

// A refresh whose answer never arrives (the process was killed, the network
// dropped) has rotated the tokens on the server. The login keeps working on
// its access token; once that is due again the old refresh token comes back
// past the grace period, the server revokes the login, and the CLI asks for
// a new one instead of sending it again.
func TestLostRefreshAnswerEndsInOneRefusal(t *testing.T) {
	fx := newOAuthFixture(t)
	dropped := false
	fx.srv.Set(func(s *oauthtest.Server) {
		s.OnRefresh = func() bool {
			if dropped {
				return true
			}
			dropped = true
			return false
		}
	})
	fx.clock.Advance(6 * time.Minute)
	cred, err := fx.resolve(t.Context())
	if err != nil || oauthtest.Name(cred.Token) != "at_1" {
		t.Fatalf("after the lost answer: %v, %v; want the still-valid at_1", cred, err)
	}
	if _, s := fx.stored(t); s.RefreshToken != "rt_1" {
		t.Fatalf("stored refresh token %s, want rt_1 kept", s.RefreshToken)
	}

	fx.clock.Advance(oauthtest.Grace + time.Second)
	if _, err := fx.resolve(t.Context()); err == nil {
		t.Fatal("the replayed refresh token was accepted")
	}
	fx.clock.Advance(time.Minute)
	if _, err := fx.resolve(t.Context()); err == nil {
		t.Fatal("the marked login was used")
	}
	refreshes, replays, _, _, _ := fx.srv.Counts()
	if refreshes != 2 || replays != 1 || fx.srv.Seen("rt_1") != 2 {
		t.Errorf("%d refresh requests, %d replay revocations, rt_1 sent %d times; want 2, 1, 2",
			refreshes, replays, fx.srv.Seen("rt_1"))
	}
}

// A command canceled while its refresh is in flight still stores the
// rotated tokens: the server has already retired the old ones.
func TestCanceledCommandStoresTheRefresh(t *testing.T) {
	fx := newOAuthFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	fx.srv.Set(func(s *oauthtest.Server) { s.OnRefresh = func() bool { cancel(); return true } })
	fx.clock.Advance(6 * time.Minute)
	_, _ = fx.resolve(ctx)
	if _, s := fx.stored(t); s.RefreshToken != "rt_2" || oauthtest.Name(s.AccessToken) != "at_2" {
		t.Errorf("stored %+v; want the rotated at_2, rt_2", s)
	}
}

func TestRefreshFailureKeepsTheLogin(t *testing.T) {
	cases := map[string]struct {
		elapsed  time.Duration
		wantCode output.Code
	}{
		"the access token is still valid: it is used": {6 * time.Minute, ""},
		"the access token has expired: the failure":   {16 * time.Minute, output.CodeServer},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			fx := newOAuthFixture(t)
			fx.srv.Set(func(s *oauthtest.Server) { s.RefreshStatus = http.StatusServiceUnavailable })
			fx.clock.Advance(c.elapsed)
			cred, err := fx.resolve(t.Context())
			if c.wantCode == "" {
				if err != nil || oauthtest.Name(cred.Token) != "at_1" {
					t.Errorf("%v, %v; want at_1", cred, err)
				}
			} else if e, ok := errors.AsType[*output.Error](err); !ok || e.Code != c.wantCode || !e.Retryable {
				t.Errorf("%v; want a retryable %s error", err, c.wantCode)
			}
			if p, s := fx.stored(t); p.NeedsLoginAt != 0 || s.RefreshToken != "rt_1" {
				t.Errorf("stored %+v %+v; want the login kept", p, s)
			}
		})
	}
}

// The site and the stored credential of a run come from one read of the
// file: a login another process writes in between moves neither.
func TestSiteAndCredentialComeFromOneRead(t *testing.T) {
	getenv, _ := testEnv(t)
	store := testStore(t, getenv, "")
	if _, err := store.SaveProfile(t.Context(), DefaultProfile, Profile{Kind: KindAPIKey, APIKey: "msy_china_login_000000", Region: "cn"}); err != nil {
		t.Fatal(err)
	}
	r := NewResolver(getenv, "", "")
	site, err := r.Site()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveProfile(t.Context(), DefaultProfile, Profile{Kind: KindAPIKey, APIKey: "msy_global_login_00000"}); err != nil {
		t.Fatal(err)
	}
	cred, err := r.ResolveAt(t.Context(), site)
	if err != nil || site.BaseURL != "https://api.meshy.cn/openapi/v2" || cred.Token != "msy_china_login_000000" {
		t.Errorf("site %s, credential %v, %v; want the China site and its login", site.BaseURL, cred, err)
	}
}

func TestRenewedAfterA401(t *testing.T) {
	type stored struct {
		access, loginID string
		expired, marked bool
	}
	cases := map[string]struct {
		rejected Credential
		stored   stored
		want     string
	}{
		"another process refreshed the login": {
			Credential{Token: "at_1", Kind: KindOAuth, Source: SourceFile, Profile: DefaultProfile, LoginID: "login-1", Subject: "user-1"},
			stored{access: "at_2", loginID: "login-1"}, "at_2"},
		"the file holds the rejected token": {
			Credential{Token: "at_1", Kind: KindOAuth, Source: SourceFile, Profile: DefaultProfile, LoginID: "login-1"},
			stored{access: "at_1", loginID: "login-1"}, ""},
		"another login replaced the profile": {
			Credential{Token: "at_1", Kind: KindOAuth, Source: SourceFile, Profile: DefaultProfile, LoginID: "login-1"},
			stored{access: "at_9", loginID: "login-9"}, ""},
		"the stored token has expired": {
			Credential{Token: "at_1", Kind: KindOAuth, Source: SourceFile, Profile: DefaultProfile, LoginID: "login-1"},
			stored{access: "at_2", loginID: "login-1", expired: true}, ""},
		"the stored login needs a new login": {
			Credential{Token: "at_1", Kind: KindOAuth, Source: SourceFile, Profile: DefaultProfile, LoginID: "login-1"},
			stored{access: "at_2", loginID: "login-1", marked: true}, ""},
		"an API key": {
			Credential{Token: "msy_key", Kind: KindAPIKey, Source: SourceEnv},
			stored{access: "at_2", loginID: "login-1"}, ""},
		"a host credential of the stored login": {
			Credential{Token: "at_1", Kind: KindOAuth, Source: SourceHost, Subject: "user-1"},
			stored{access: "at_2", loginID: "login-1"}, "at_2"},
		"a host credential of another account": {
			Credential{Token: "at_1", Kind: KindOAuth, Source: SourceHost, Subject: "user-2"},
			stored{access: "at_2", loginID: "login-1"}, ""},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			getenv, _ := testEnv(t)
			store := testStore(t, getenv, "")
			now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
			p := Profile{Kind: KindOAuth, AccessToken: c.stored.access, RefreshToken: "rt", LoginID: c.stored.loginID, UserID: "user-1",
				IssuedAt: now.Add(-time.Minute).UnixMilli(), ExpiresAt: now.Add(14 * time.Minute).UnixMilli()}
			if c.stored.expired {
				p.ExpiresAt = now.Add(-time.Second).UnixMilli()
			}
			if c.stored.marked {
				p.NeedsLoginAt, p.NeedsLoginReason = now.UnixMilli(), "invalid_grant"
			}
			if _, err := store.SaveProfile(t.Context(), DefaultProfile, p); err != nil {
				t.Fatal(err)
			}
			r := NewResolver(getenv, "", "")
			r.Now = func() time.Time { return now }
			got, ok := r.Renewed(t.Context(), &Site{BaseURL: RegionBaseURL(RegionGlobal)}, &c.rejected)
			if c.want == "" {
				if ok {
					t.Errorf("renewed to %s; want the 401 to stand", got.Token)
				}
			} else if !ok || got.Token != c.want || got.Source != c.rejected.Source {
				t.Errorf("Renewed = %v, %v; want %s", got, ok, c.want)
			}
		})
	}
}

// A login is refreshed only by the site that issued it, which its access
// token names: never by the site the run's requests go to, when that is
// another one.
func TestRefreshGoesOnlyToTheIssuer(t *testing.T) {
	fx := newOAuthFixture(t)
	other := oauthtest.New(t)
	other.Set(func(s *oauthtest.Server) { s.Now = fx.clock.Now })
	getenv, _ := testEnv(t, BaseURLEnv, other.BaseURL(), CredentialsPathEnv, fx.store.Path)
	fx.clock.Advance(6 * time.Minute)
	r := NewResolver(getenv, "", "")
	r.Now = fx.clock.Now
	site, err := r.Site()
	if err != nil {
		t.Fatal(err)
	}
	cred, err := r.ResolveAt(t.Context(), site)
	issuerRefreshes, _, _, _, _ := fx.srv.Counts()
	otherRefreshes, _, _, _, _ := other.Counts()
	if err != nil || oauthtest.Name(cred.Token) != "at_2" || issuerRefreshes != 1 || otherRefreshes != 0 {
		t.Errorf("%v, %v; refreshes at the issuer %d, at the other site %d; want at_2 from 1 refresh at the issuer", cred, err, issuerRefreshes, otherRefreshes)
	}
}

// A login whose token names no issuer cannot be told apart from another
// site's on a non-production base: its refresh token is not sent there.
func TestNoRefreshOfALoginOfUnknownOrigin(t *testing.T) {
	fx := newOAuthFixture(t)
	fx.save(t, DefaultProfile, "opaque-access-token", fx.login.RefreshToken)
	fx.clock.Advance(16 * time.Minute)
	_, err := fx.resolve(t.Context())
	if refreshes, _, _, _, _ := fx.srv.Counts(); refreshes != 0 {
		t.Errorf("%d refresh requests, want none", refreshes)
	}
	if e, ok := errors.AsType[*output.Error](err); !ok || e.Code != output.CodeAuth {
		t.Errorf("%v; want an auth error", err)
	}
	if p, _ := fx.stored(t); p.NeedsLoginAt != 0 {
		t.Errorf("the login was marked: %+v", p)
	}
}

func TestIssuerBase(t *testing.T) {
	cases := map[string]struct {
		site, path, region, token, want string
	}{
		"the token's issuer, not the site in use":             {"https://api.meshy.cn/openapi/v2", "", "", oauthtest.MintFor("https://api.meshy.ai", "a"), "https://api.meshy.ai"},
		"a non-production issuer":                             {"https://api.example.com/openapi/v2", "", "", oauthtest.MintFor("https://auth.example.org", "a"), "https://auth.example.org"},
		"no issuer, production file: the login's own region":  {"https://api.meshy.ai/openapi/v2", "", "cn", "opaque", "https://api.meshy.cn/openapi/v2"},
		"no issuer, production file, global region":           {"https://api.meshy.cn/openapi/v2", "", "", "opaque", "https://api.meshy.ai/openapi/v2"},
		"no issuer, non-production: refused (empty)":          {"https://api.example.com/openapi/v2", "", "", "opaque", ""},
		"no issuer, a shared MESHY_CREDENTIALS_PATH: refused": {"https://api.meshy.ai/openapi/v2", "/shared/credentials.json", "", "opaque", ""},
		"an issuer that is not a web origin: as no issuer":    {"https://api.example.com/openapi/v2", "", "", oauthtest.MintFor("file:///etc", "a"), ""},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			r := NewResolver(mapEnv(map[string]string{CredentialsPathEnv: c.path}), "", "")
			got, err := r.issuerBase(c.site, "default", &Profile{Region: c.region}, c.token)
			if got != c.want || (c.want == "") != (err != nil) {
				t.Errorf("issuerBase = %q, %v; want %q", got, err, c.want)
			}
		})
	}
}

// Where the credentials file cannot be written (a sandbox), no refresh is
// sent: its result could not be stored. The access token is used while it
// is valid; after that the error is an auth one (exit 3, as for any login
// that has to be renewed) and says where the login can be refreshed.
// The lock has a directory of its own, so a writable lock proves nothing.
func TestNoRefreshWhereTheFileCannotBeWritten(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a read-only directory is not enforced on Windows")
	}
	cases := map[string]struct {
		readOnly string // relative to the credentials file's directory
		elapsed  time.Duration
		wantErr  bool
	}{
		"no lock can be taken, the token is still valid": {"locks", 6 * time.Minute, false},
		"no lock can be taken, the token has expired":    {"locks", 16 * time.Minute, true},
		"the lock, but not the file":                     {".", 16 * time.Minute, true},
		// A directory a release before 1.0 wrote, with no lock directory.
		"no lock directory, and none can be made": {".", 16 * time.Minute, true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			fx := newOAuthFixture(t)
			if name == "no lock directory, and none can be made" {
				if err := os.RemoveAll(filepath.Join(filepath.Dir(fx.store.Path), "locks")); err != nil {
					t.Fatal(err)
				}
			}
			dir := filepath.Join(filepath.Dir(fx.store.Path), c.readOnly)
			if err := os.Chmod(dir, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
			fx.clock.Advance(c.elapsed)
			cred, err := fx.resolve(t.Context())
			if refreshes, _, _, _, _ := fx.srv.Counts(); refreshes != 0 {
				t.Errorf("%d refresh requests, want none", refreshes)
			}
			if !c.wantErr {
				if err != nil || oauthtest.Name(cred.Token) != "at_1" {
					t.Errorf("%v, %v; want at_1", cred, err)
				}
				return
			}
			e, ok := errors.AsType[*output.Error](err)
			if !ok || e.Code != output.CodeAuth || !strings.Contains(e.Hint, filepath.Dir(fx.store.Path)) {
				t.Errorf("%v; want auth naming the directory to refresh from", err)
			}
		})
	}
}

// Only a write the system refuses (a directory that is read-only or not
// ours, as in a sandbox) makes the expired login an auth failure. Any other
// local failure on the way, here a file where the lock directory should be,
// stays local_io (exit 11): it is not a login to renew. No refresh is sent
// either way.
func TestNoRefreshWhereTheLockPathIsBroken(t *testing.T) {
	fx := newOAuthFixture(t)
	locks := filepath.Join(filepath.Dir(fx.store.Path), "locks")
	if err := os.RemoveAll(locks); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(locks, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	fx.clock.Advance(16 * time.Minute)
	_, err := fx.resolve(t.Context())
	if refreshes, _, _, _, _ := fx.srv.Counts(); refreshes != 0 {
		t.Errorf("%d refresh requests, want none", refreshes)
	}
	if e, ok := errors.AsType[*output.Error](err); !ok || e.Code != output.CodeLocalIO {
		t.Errorf("%v; want local_io", err)
	}
}

// A read refused on the way to a refresh is not a write refused: the
// credentials file becomes unreadable after the run read it, and the
// re-read under the lock fails while the directory can still be written.
// That stays local_io (exit 11), not a login to renew; no refresh is sent.
func TestNoRefreshWhereTheReReadIsRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file modes do not refuse reads on Windows")
	}
	fx := newOAuthFixture(t)
	fx.clock.Advance(16 * time.Minute)
	r := fx.resolver()
	site, err := r.Site()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(fx.store.Path, 0o600) })
	var once sync.Once
	now := r.Now
	r.Now = func() time.Time {
		once.Do(func() {
			if err := os.Chmod(fx.store.Path, 0o200); err != nil {
				t.Error(err)
			}
		})
		return now()
	}
	_, err = r.ResolveAt(t.Context(), site)
	if refreshes, _, _, _, _ := fx.srv.Counts(); refreshes != 0 {
		t.Errorf("%d refresh requests, want none", refreshes)
	}
	e, ok := errors.AsType[*output.Error](err)
	if !ok || e.Code != output.CodeLocalIO || !strings.Contains(e.Message, "reading the credentials file") {
		t.Errorf("%v; want local_io from the re-read", err)
	}
}

// A write the system refused is a permission error, a read-only file
// system or, on Windows, a write-protected volume, as the OS reports them
// under a path; nothing else is. The marked error reads as it did.
func TestWriteFailedMarksARefusedWrite(t *testing.T) {
	cases := map[error]bool{
		syscall.EACCES: true,
		syscall.EPERM:  true,
		syscall.EROFS:  true,
		// ERROR_WRITE_PROTECT on Windows; ENODEV elsewhere.
		syscall.Errno(19): runtime.GOOS == "windows",
		syscall.ENOTDIR:   false,
		errors.New("x"):   false,
	}
	for errno, want := range cases {
		err := &fs.PathError{Op: "open", Path: "credentials.v2.json", Err: errno}
		got := writeFailed(err)
		if errors.Is(got, errWriteRefused) != want || !errors.Is(got, errno) || got.Error() != err.Error() {
			t.Errorf("writeFailed(%v) = %v, refused %v; want refused %v, the same error", err, got, errors.Is(got, errWriteRefused), want)
		}
	}
}

// A credentials lock another process holds past the wait says nothing about
// whether the file can be written: the error stays local_io (exit 11) with
// a retry, not the auth failure of a directory that cannot be written.
func TestCannotStoreKeepsALockTimeoutRetryable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &Store{Path: filepath.Join(t.TempDir(), "credentials.v2.json")}
		release, err := lockFile(t.Context(), store.Path)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		_, err = lockFile(t.Context(), store.Path)
		if err == nil {
			t.Fatal("took a lock another holder has")
		}
		e, ok := errors.AsType[*output.Error](cannotStore("default", store, err))
		if !ok || e.Code != output.CodeLocalIO || !e.Retryable || e.Recovery == nil || e.Recovery.Action != "retry" {
			t.Errorf("%+v; want local_io, retryable, with a retry", e)
		}
	})
}

// readOnlyDuringTokenRequest makes the credentials directory read-only
// while a token request is on its way: the file could be written before,
// and cannot be after.
type readOnlyDuringTokenRequest struct{ dir string }

func (r readOnlyDuringTokenRequest) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Path == "/openapi/oauth/token" {
		if err := os.Chmod(r.dir, 0o500); err != nil {
			return nil, err
		}
	}
	return http.DefaultTransport.RoundTrip(req)
}

// A refusal whose mark cannot be stored says so, with the server's answer,
// rather than claim the login is marked.
func TestAMarkThatCannotBeStoredIsReported(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a read-only directory is not enforced on Windows")
	}
	fx := newOAuthFixture(t)
	fx.save(t, DefaultProfile, fx.srv.Mint("at_unknown"), "rt_unknown")
	fx.clock.Advance(10 * time.Minute)
	dir := filepath.Dir(fx.store.Path)
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	r := fx.resolver()
	r.HTTPClient = &http.Client{Transport: readOnlyDuringTokenRequest{dir}}
	site, err := r.Site()
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.ResolveAt(t.Context(), site)
	e, ok := errors.AsType[*output.Error](err)
	if !ok || e.Code != output.CodeLocalIO || e.Details.(map[string]any)["oauth_error"] != "invalid_grant" {
		t.Errorf("%v; want local_io with oauth_error invalid_grant", err)
	}
	// A new login writes the same file: nothing says to sign in before
	// that write can succeed.
	if e != nil && (e.Recovery != nil || !strings.HasPrefix(e.Hint, "First fix what kept "+fx.store.Path+" from being written (see the error message), then sign in again. With MESHY_BASE_URL_V2")) {
		t.Errorf("recovery %v, hint %q; want none, and the file made writable first", e.Recovery, e.Hint)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if p, _ := fx.stored(t); p.NeedsLoginAt != 0 {
		t.Errorf("the file says marked: %+v", p)
	}
}

// A command that reads the credential again (create --wait, after its
// create) gets the login it started with: refreshed meanwhile is fine;
// removed, or replaced by another login, is an error; another profile made
// active meanwhile does not move it.
func TestLaterReadsKeepTheRunsLogin(t *testing.T) {
	otherActive := func(t *testing.T, fx *oauthFixture) {
		if _, err := fx.store.SaveProfile(t.Context(), "other", Profile{Kind: KindAPIKey, APIKey: "msy_other_login_000000"}); err != nil {
			t.Fatal(err)
		}
	}
	// replaced saves a new login of user under the default profile, and
	// with other, makes another profile active.
	replaced := func(user string, other bool) func(*testing.T, *oauthFixture) {
		return func(t *testing.T, fx *oauthFixture) {
			l := fx.srv.Issue()
			now := fx.clock.Now()
			if _, err := fx.store.SaveProfile(t.Context(), DefaultProfile, Profile{Kind: KindOAuth, AccessToken: l.AccessToken, RefreshToken: l.RefreshToken,
				LoginID: "login-2", UserID: user, IssuedAt: now.UnixMilli(), ExpiresAt: now.Add(15 * time.Minute).UnixMilli()}); err != nil {
				t.Fatal(err)
			}
			if other {
				otherActive(t, fx)
			}
		}
	}
	cases := map[string]struct {
		change   func(t *testing.T, fx *oauthFixture)
		want     string
		wantCode output.Code
		// way is how another run goes on after the error.
		way goesOn
	}{
		"refreshed by another process": {func(t *testing.T, fx *oauthFixture) {
			fx.clock.Advance(6 * time.Minute)
			if _, err := fx.resolve(t.Context()); err != nil {
				t.Fatal(err)
			}
		}, "at_2", "", checkFirst},
		"another profile made active": {otherActive, "at_1", "", checkFirst},
		"removed": {func(t *testing.T, fx *oauthFixture) {
			if _, _, err := fx.store.RemoveProfile(t.Context(), DefaultProfile); err != nil {
				t.Fatal(err)
			}
		}, "", output.CodeAuth, checkFirst},
		"replaced by another login of the same account": {replaced("user-1", false), "", output.CodeAuth, runAgain},
		// Another run takes the active profile, another account's; one that
		// names the profile takes the same account.
		"replaced by a login of the same account, another profile made active": {replaced("user-1", true), "", output.CodeAuth, namingIt},
		"replaced by a login of another account":                               {replaced("user-2", false), "", output.CodeAuth, checkFirst},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			fx := newOAuthFixture(t)
			r := fx.resolver()
			site, err := r.Site()
			if err != nil {
				t.Fatal(err)
			}
			if first, err := r.ResolveAt(t.Context(), site); err != nil || oauthtest.Name(first.Token) != "at_1" {
				t.Fatalf("first read: %v, %v", first, err)
			}
			c.change(t, fx)
			cred, err := r.ResolveAt(t.Context(), site)
			if c.wantCode != "" {
				// Never a login: one without --profile writes the default
				// profile.
				e, ok := errors.AsType[*output.Error](err)
				if !ok || e.Code != c.wantCode || !errors.Is(err, ErrLoginChanged) {
					t.Fatalf("%v, %v; want %s", cred, err, c.wantCode)
				}
				checkLoginGone(t, e, c.way)
				return
			}
			if err != nil || oauthtest.Name(cred.Token) != c.want || cred.Profile != DefaultProfile {
				t.Errorf("%v, %v; want %s of the default profile", cred, err, c.want)
			}
		})
	}
}

// goesOn is how another run goes on once a run's stored login was removed
// or replaced (checkLoginGone).
type goesOn int

const (
	// checkFirst: nothing runs before a person checks the account.
	checkFirst goesOn = iota
	// namingIt: the same, but a run that names the profile (--profile) is
	// the same account on the same site.
	namingIt
	// runAgain: the command run again as it is, which names it or takes
	// it as the active one.
	runAgain
)

// checkLoginGone fails unless e is the error of a login replaced while a
// command ran: another run when the profile holds a login of the same
// account, else no recovery and a hint to check the account first;
// ErrSameAccountLogin in its chain unless a person checks first.
func checkLoginGone(t *testing.T, e *output.Error, way goesOn) {
	t.Helper()
	if got, want := errors.Is(e, ErrSameAccountLogin), way != checkFirst; got != want {
		t.Errorf("ErrSameAccountLogin in the chain: %v, want %v", got, want)
	}
	if way == runAgain {
		if !e.Retryable || e.Recovery == nil || e.Recovery.Action != "retry" || e.Hint != "Run the command again: profile 'default' now holds a new login of the same account." {
			t.Errorf("retryable %v, recovery %v, hint %q; want another run", e.Retryable, e.Recovery, e.Hint)
		}
		return
	}
	if e.Retryable || e.Recovery != nil || e.Hint != "Another run may use another account or site: check which it would use (meshy auth status), and run the command again only if that is the account to use." {
		t.Errorf("retryable %v, recovery %v, hint %q; want no recovery, the account checked first", e.Retryable, e.Recovery, e.Hint)
	}
}

// A login replaced on the production file, found by a later read or, under
// the refresh lock, by the read that chose the site, is not refreshed.
// From that read alone, another run is the same one only with the same
// account, the same profile and the same site: the region the profile is
// stored for, unless MESHY_REGION chooses it for every run; one that names
// the profile, with the same account and site. Nothing is sent: the check
// comes first.
func TestALoginReplacedOnTheProductionFile(t *testing.T) {
	for name, c := range map[string]struct {
		later       bool // found by a later read; else under the refresh lock
		user        string
		region, env Region
		otherActive bool
		way         goesOn
	}{
		"before its refresh, by a login of the same account":                                   {false, "user-1", "", "", false, runAgain},
		"before its refresh, by a login of another account":                                    {false, "user-2", "", "", false, checkFirst},
		"before its refresh, by a login of the same account, with another profile made active": {false, "user-1", "", "", true, namingIt},
		"before its refresh, by a login of the same account on the other site":                 {false, "user-1", RegionCN, "", false, checkFirst},
		"later, on the same site":                                                              {true, "user-1", "", "", false, runAgain},
		"later, on the other site":                                                             {true, "user-1", RegionCN, "", false, checkFirst},
		"later, on the other site, MESHY_REGION chooses":                                       {true, "user-1", RegionCN, RegionGlobal, false, runAgain},
	} {
		t.Run(name, func(t *testing.T) {
			kv := []string{"HTTPS_PROXY", "http://127.0.0.1:9"}
			if c.env != "" {
				kv = append(kv, RegionEnv, string(c.env))
			}
			getenv, _ := testEnv(t, kv...)
			store := testStore(t, getenv, "")
			clock := newClock()
			save := func(name, login, user string, region Region, issued time.Time) {
				if _, err := store.SaveProfile(t.Context(), name, Profile{Kind: KindOAuth, AccessToken: "at_" + login, RefreshToken: "rt_" + login,
					LoginID: login, UserID: user, Region: string(region), IssuedAt: issued.UnixMilli(), ExpiresAt: issued.Add(15 * time.Minute).UnixMilli()}); err != nil {
					t.Fatal(err)
				}
			}
			issued := clock.Now()
			if !c.later {
				issued = issued.Add(-16 * time.Minute) // due: the first read refreshes it
			}
			save(DefaultProfile, "login-1", "user-1", "", issued)
			r := NewResolver(getenv, "", "")
			r.Now = clock.Now
			site, err := r.Site()
			if err != nil {
				t.Fatal(err)
			}
			if c.later {
				if _, err := r.ResolveAt(t.Context(), site); err != nil {
					t.Fatal(err)
				}
			}
			save(DefaultProfile, "login-2", c.user, c.region, clock.Now())
			if c.otherActive {
				save("other", "login-3", "user-2", "", clock.Now())
			}
			cred, err := r.ResolveAt(t.Context(), site)
			e, ok := errors.AsType[*output.Error](err)
			if !ok || e.Code != output.CodeAuth || !errors.Is(err, ErrLoginChanged) {
				t.Fatalf("%v, %v; want auth", cred, err)
			}
			checkLoginGone(t, e, c.way)
		})
	}
}

// On the production file the run's site came from a read of the file; a
// later credential read is a new read, not that one.
func TestLaterReadsOfTheProductionFileAreNew(t *testing.T) {
	getenv, _ := testEnv(t)
	store := testStore(t, getenv, "")
	if _, err := store.SaveProfile(t.Context(), DefaultProfile, Profile{Kind: KindAPIKey, APIKey: "msy_first_login_000000"}); err != nil {
		t.Fatal(err)
	}
	r := NewResolver(getenv, "", "")
	site, err := r.Site()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.ResolveAt(t.Context(), site); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.RemoveProfile(t.Context(), DefaultProfile); err != nil {
		t.Fatal(err)
	}
	cred, err := r.ResolveAt(t.Context(), site)
	if e, ok := errors.AsType[*output.Error](err); !ok || e.Code != output.CodeAuth {
		t.Errorf("%v, %v; want an auth error: the login was removed", cred, err)
	}
}

// advanceOnTokenRequest moves the clock while a token request is on its
// way: the refresh takes until after the token expired.
type advanceOnTokenRequest struct {
	clock *clock
	by    time.Duration
}

func (a advanceOnTokenRequest) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Path == "/openapi/oauth/token" {
		a.clock.Advance(a.by)
	}
	return http.DefaultTransport.RoundTrip(req)
}

// A refresh that fails is followed by the stored token only if that token
// is still valid when the failure arrives, not when the refresh began.
func TestARefreshFailingPastExpiryReturnsItsError(t *testing.T) {
	fx := newOAuthFixture(t)
	fx.srv.Set(func(s *oauthtest.Server) { s.RefreshStatus = http.StatusServiceUnavailable })
	fx.clock.Advance(15*time.Minute - time.Second)
	r := fx.resolver()
	r.HTTPClient = &http.Client{Transport: advanceOnTokenRequest{fx.clock, 2 * time.Second}}
	site, err := r.Site()
	if err != nil {
		t.Fatal(err)
	}
	cred, err := r.ResolveAt(t.Context(), site)
	if e, ok := errors.AsType[*output.Error](err); !ok || e.Code != output.CodeServer || !e.Retryable {
		t.Errorf("%v, %v; want the refresh's retryable server error", cred, err)
	}
}

// A profile 0.8.7 or earlier wrote carries no issued_at: its token's own
// issue and expiry times give the lifetime, and it is refreshed once a
// third of that is gone, as any other. Without them, 30 minutes ahead.
func TestRefreshTimingWithoutIssuedAt(t *testing.T) {
	cases := map[string]struct {
		jwtTimes    bool
		elapsed     time.Duration
		wantRefresh bool
	}{
		"the token's times, 4 of 15 minutes gone": {true, 4 * time.Minute, false},
		"the token's times, 6 of 15 minutes gone": {true, 6 * time.Minute, true},
		"no times at all, 1 of 15 minutes gone":   {false, time.Minute, true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			fx := newOAuthFixture(t)
			issued := fx.clock.Now()
			access := fx.srv.Mint("at_old")
			if c.jwtTimes {
				access = oauthtest.MintAt(fx.srv.URL, "at_old", issued, issued.Add(15*time.Minute))
			}
			if _, err := fx.store.SaveProfile(t.Context(), DefaultProfile, Profile{Kind: KindOAuth, AccessToken: access,
				RefreshToken: fx.login.RefreshToken, LoginID: "login-1", UserID: "user-1",
				ExpiresAt: issued.Add(15 * time.Minute).UnixMilli()}); err != nil {
				t.Fatal(err)
			}
			fx.clock.Advance(c.elapsed)
			if _, err := fx.resolve(t.Context()); err != nil {
				t.Fatal(err)
			}
			if refreshes, _, _, _, _ := fx.srv.Counts(); (refreshes == 1) != c.wantRefresh {
				t.Errorf("%d refresh requests; want a refresh: %v", refreshes, c.wantRefresh)
			}
		})
	}
}
