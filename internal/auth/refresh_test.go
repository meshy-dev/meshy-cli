package auth

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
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
			if cred.Token != want || refreshes != wantRefreshes {
				t.Errorf("token %s after %d refreshes; want %s after %d", cred.Token, refreshes, want, wantRefreshes)
			}
			p, s := fx.stored(t)
			if s.AccessToken != want {
				t.Errorf("stored access token %s, want %s", s.AccessToken, want)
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
				tokens[i] = cred.Token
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
	fx.save(t, DefaultProfile, "at_unknown", "rt_unknown")
	fx.clock.Advance(10 * time.Minute)

	for attempt := 1; attempt <= 2; attempt++ {
		_, err := fx.resolve(t.Context())
		e, ok := errors.AsType[*output.Error](err)
		if !ok || e.Code != output.CodeAuth || e.ExitCode() != 3 || e.Recovery == nil || e.Recovery.Command != "meshy auth login" {
			t.Fatalf("attempt %d: %v; want auth with recovery meshy auth login", attempt, err)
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
	if err != nil || cred.Token != "at_1" {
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
	if _, s := fx.stored(t); s.RefreshToken != "rt_2" || s.AccessToken != "at_2" {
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
				if err != nil || cred.Token != "at_1" {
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

// rotateBehindTheLock stores another refresh token while a token request is
// on its way, as a release that refreshes without the lock (0.x before
// 0.8.1) would.
type rotateBehindTheLock struct {
	store   *Store
	profile Profile
}

func (r rotateBehindTheLock) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Path == "/openapi/oauth/token" {
		p := r.profile
		if err := r.store.write(context.Background(), &File{AuthVersion: AuthVersion, ActiveProfile: DefaultProfile, Profiles: map[string]*Profile{DefaultProfile: &p}}); err != nil {
			return nil, err
		}
	}
	return http.DefaultTransport.RoundTrip(req)
}

// A refusal of a refresh token another process rotated meanwhile is not the
// login's end: its new token is used.
func TestInvalidGrantAfterAnUnlockedRotationAdoptsIt(t *testing.T) {
	fx := newOAuthFixture(t)
	fx.save(t, DefaultProfile, "at_old", "rt_old")
	fx.clock.Advance(6 * time.Minute)
	now := fx.clock.Now()
	r := fx.resolver()
	r.HTTPClient = &http.Client{Transport: rotateBehindTheLock{fx.store, Profile{
		Kind: KindOAuth, AccessToken: fx.login.AccessToken, RefreshToken: fx.login.RefreshToken, LoginID: "login-1", UserID: "user-1",
		IssuedAt: now.UnixMilli(), ExpiresAt: now.Add(15 * time.Minute).UnixMilli(),
	}}}
	site, err := r.Site()
	if err != nil {
		t.Fatal(err)
	}
	cred, err := r.ResolveAt(t.Context(), site)
	if err != nil || cred.Token != fx.login.AccessToken {
		t.Fatalf("%v, %v; want %s", cred, err, fx.login.AccessToken)
	}
	if p, _ := fx.stored(t); p.NeedsLoginAt != 0 {
		t.Errorf("the login was marked: %+v", p)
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

func TestOAuthBaseIsTheLoginsOwnSite(t *testing.T) {
	cases := map[string]struct {
		site, region, want string
	}{
		"a global login while requests go to the China site": {"https://api.meshy.cn/openapi/v2", "", "https://api.meshy.ai/openapi/v2"},
		"a China login while requests go to the global site": {"https://api.meshy.ai/openapi/v2", "cn", "https://api.meshy.cn/openapi/v2"},
		"a login on a non-production site":                   {"https://api.example.com/openapi/v2", "", "https://api.example.com/openapi/v2"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if got := oauthBase(c.site, &Profile{Region: c.region}); got != c.want {
				t.Errorf("oauthBase(%s, region %q) = %s, want %s", c.site, c.region, got, c.want)
			}
		})
	}
}

// Where the credentials file cannot be written (a sandbox), no refresh is
// sent: its result could not be stored. The access token is used while it
// is valid; after that the error says where the login can be refreshed.
func TestNoRefreshWhereTheFileCannotBeWritten(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a read-only directory is not enforced on Windows")
	}
	cases := map[string]struct {
		elapsed time.Duration
		wantErr bool
	}{
		"the access token is still valid": {6 * time.Minute, false},
		"the access token has expired":    {16 * time.Minute, true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			fx := newOAuthFixture(t)
			locks := filepath.Join(filepath.Dir(fx.store.Path), "locks")
			if err := os.Chmod(locks, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(locks, 0o700) })
			fx.clock.Advance(c.elapsed)
			cred, err := fx.resolve(t.Context())
			if refreshes, _, _, _, _ := fx.srv.Counts(); refreshes != 0 {
				t.Errorf("%d refresh requests, want none", refreshes)
			}
			if !c.wantErr {
				if err != nil || cred.Token != "at_1" {
					t.Errorf("%v, %v; want at_1", cred, err)
				}
				return
			}
			e, ok := errors.AsType[*output.Error](err)
			if !ok || e.Code != output.CodeLocalIO || !strings.Contains(e.Hint, filepath.Dir(fx.store.Path)) {
				t.Errorf("%v; want local_io naming the directory to refresh from", err)
			}
		})
	}
}
