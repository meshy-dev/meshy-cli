package cmd

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	osexec "os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/auth"
	"github.com/meshy-dev/meshy-cli/internal/auth/oauthtest"
	"github.com/meshy-dev/meshy-cli/internal/catalog"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

// oauthEnv is an auth environment whose API and authorization server are a
// fake one.
func oauthEnv(t *testing.T) (authEnv, *oauthtest.Server) {
	t.Helper()
	srv := oauthtest.New(t)
	e := newAuthEnv(t)
	e["MESHY_BASE_URL_V2"] = srv.BaseURL()
	return e, srv
}

func (e authEnv) store(t *testing.T) *auth.Store {
	t.Helper()
	path, err := auth.CredentialsPath(func(k string) string { return e[k] }, e["MESHY_BASE_URL_V2"])
	if err != nil {
		t.Fatal(err)
	}
	return &auth.Store{Path: path, Keyring: &auth.Keyring{Getenv: func(k string) string { return e[k] }}}
}

func (e authEnv) profile(t *testing.T, name string) *auth.Profile {
	t.Helper()
	f, err := e.store(t).Read()
	if err != nil || f == nil {
		t.Fatalf("Read = %v, %v", f, err)
	}
	return f.Profiles[name]
}

func TestAuthLoginWithADeviceCode(t *testing.T) {
	e, srv := oauthEnv(t)
	srv.Set(func(s *oauthtest.Server) {
		s.DeviceAnswers = []string{"authorization_pending", "slow_down"}
		s.UserID, s.Name, s.Email = "user-7", "Ada", "ada@example.com"
	})

	r, env := e.run(t, "auth", "login")
	res := result(env)
	if r.code != 0 || res["kind"] != "oauth" || res["profile"] != "default" || res["account"] == nil {
		t.Fatalf("exit %d, envelope %v\n%s", r.code, env, r.stderr)
	}
	if !strings.Contains(r.stderr, "ABCD-EFGH") || !strings.Contains(r.stderr, srv.URL+"/oauth/device") || strings.Contains(r.stderr, "Opened it") {
		t.Errorf("stderr does not show the code and link alone:\n%s", r.stderr)
	}
	if _, _, polls, _, _ := srv.Counts(); polls != 3 {
		t.Errorf("%d polls, want 3 (pending, slow_down, approved)", polls)
	}
	asked := strings.Fields(srv.LastScope())
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, scope := range slices.Concat([]string{"openid", "profile", "email"}, cat.Scopes, cat.ResponseScopes, []string{"asset:file:download"}) {
		if !slices.Contains(asked, scope) {
			t.Errorf("the login asked for %q, without %s", srv.LastScope(), scope)
		}
	}
	p := e.profile(t, "default")
	if p.Kind != auth.KindOAuth || p.UserID != "user-7" || p.LoginID == "" || p.NeedsLoginAt != 0 || p.Secret == "" || p.AccessToken != "" {
		t.Errorf("stored profile %+v", p)
	}

	r, env = e.run(t, "balance", "get")
	if r.code != 0 {
		t.Errorf("balance get after the login: exit %d %v", r.code, env)
	}
}

func TestAuthLoginFailures(t *testing.T) {
	cases := map[string]struct {
		setup        func(*oauthtest.Server)
		wantExit     int
		wantRecovery string
	}{
		"no OAuth metadata":       {func(s *oauthtest.Server) { s.NoMetadata = true }, output.ExitAuth, "use_api_key"},
		"no device endpoint":      {func(s *oauthtest.Server) { s.NoDevice = true }, output.ExitAuth, "use_api_key"},
		"the login is denied":     {func(s *oauthtest.Server) { s.DeviceAnswers = []string{"access_denied"} }, output.ExitAuth, "login"},
		"the code expires unused": {func(s *oauthtest.Server) { s.DeviceAnswers = []string{"expired_token"} }, output.ExitTimedOut, "login"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e, srv := oauthEnv(t)
			srv.Set(c.setup)
			r, env := e.run(t, "auth", "login")
			recovery, _ := env["error"].(map[string]any)["recovery"].(map[string]any)
			if r.code != c.wantExit || recovery["action"] != c.wantRecovery {
				t.Errorf("exit %d, envelope %v; want exit %d with recovery %s", r.code, env, c.wantExit, c.wantRecovery)
			}
			if f, _ := e.store(t).Read(); f != nil && len(f.Profiles) > 0 {
				t.Errorf("a failed login stored %v", f.Profiles)
			}
		})
	}
}

func TestAuthLoginOpensTheBrowserOnlyForSomeoneAtATerminal(t *testing.T) {
	cases := map[string]struct {
		terminal bool
		env      map[string]string
		want     int
	}{
		"a terminal":                     {true, nil, 1},
		"no terminal":                    {false, nil, 0},
		"a terminal, browser turned off": {true, map[string]string{NoBrowserEnv: "1"}, 0},
		"a terminal over SSH":            {true, map[string]string{"SSH_CONNECTION": "10.0.0.1 22 10.0.0.2 22"}, 0},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e, srv := oauthEnv(t)
			e["DISPLAY"] = ":0" // a Linux desktop
			for k, v := range c.env {
				e[k] = v
			}
			var opened []string
			orig := openBrowser
			t.Cleanup(func() { openBrowser = orig })
			openBrowser = func(u string) error { opened = append(opened, u); return nil }
			var out, errOut bytes.Buffer
			code := Execute(t.Context(), Options{Args: []string{"auth", "login", "--format", "json"}, Stdout: &out, Stderr: &errOut,
				Getenv: func(k string) string { return e[k] }, StderrIsTerminal: c.terminal})
			if code != 0 || len(opened) != c.want || (c.want == 1 && opened[0] != srv.URL+"/oauth/device?user_code=ABCD-EFGH") {
				t.Errorf("exit %d, opened %v; want %d openings of the link with the code\n%s", code, opened, c.want, errOut.String())
			}
		})
	}
}

// markedProfile stores a login the server stopped accepting, as a refresh
// refused with invalid_grant leaves it.
func markedProfile(t *testing.T, e authEnv) int64 {
	t.Helper()
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC).UnixMilli()
	if _, err := e.store(t).SaveProfile(t.Context(), "default", auth.Profile{Kind: auth.KindOAuth, LoginID: "login-old",
		NeedsLoginAt: at, NeedsLoginReason: "invalid_grant"}); err != nil {
		t.Fatal(err)
	}
	return at
}

func TestAuthStatusOfALoginTheServerStoppedAccepting(t *testing.T) {
	e, _ := oauthEnv(t)
	at := markedProfile(t, e)
	r, env := e.run(t, "auth", "status")
	res := result(env)
	mark, _ := res["needs_login"].(map[string]any)
	if r.code != output.ExitAuth || res["authenticated"] != false || mark["reason"] != "invalid_grant" ||
		mark["profile"] != "default" || mark["at"] != float64(at) {
		t.Errorf("exit %d, envelope %v", r.code, env)
	}
	if !strings.Contains(r.stderr, "meshy auth login") {
		t.Errorf("stderr does not say how to sign in again:\n%s", r.stderr)
	}
}

func TestAuthLoginReplacesALoginThatNeededOne(t *testing.T) {
	e, _ := oauthEnv(t)
	markedProfile(t, e)
	if r, env := e.run(t, "auth", "login"); r.code != 0 {
		t.Fatalf("exit %d, envelope %v", r.code, env)
	}
	if p := e.profile(t, "default"); p.NeedsLoginAt != 0 || p.NeedsLoginReason != "" || p.LoginID == "login-old" {
		t.Errorf("stored profile %+v; want a new login without the mark", p)
	}
	if r, env := e.run(t, "balance", "get"); r.code != 0 {
		t.Errorf("balance get: exit %d %v", r.code, env)
	}
}

func TestAuthLogoutRevokesOnTheServer(t *testing.T) {
	cases := map[string]struct {
		args            []string
		profiles        []string
		revokeStatus    int
		wantRevocations int
		wantRevoked     []any
		wantWarning     bool
	}{
		"the active login":            {[]string{"auth", "logout"}, []string{"default"}, 0, 1, []any{"default"}, false},
		"every login of the file":     {[]string{"auth", "logout", "--all"}, []string{"a", "b"}, 0, 2, []any{"a", "b"}, false},
		"the server cannot revoke it": {[]string{"auth", "logout"}, []string{"default"}, 503, 0, []any{}, true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e, srv := oauthEnv(t)
			for _, p := range c.profiles {
				if r, env := e.run(t, "auth", "login", "--profile", p); r.code != 0 {
					t.Fatalf("login %s: exit %d %v", p, r.code, env)
				}
			}
			srv.Set(func(s *oauthtest.Server) { s.RevokeStatus = c.revokeStatus })
			r, env := e.run(t, c.args...)
			res := result(env)
			_, _, _, revocations, _ := srv.Counts()
			warnings, _ := env["warnings"].([]any)
			if r.code != 0 || revocations != c.wantRevocations || !slices.Equal(res["revoked"].([]any), c.wantRevoked) || (len(warnings) > 0) != c.wantWarning {
				t.Errorf("exit %d, %d revocations, envelope %v", r.code, revocations, env)
			}
			// A failed revocation may still have reached the server: the
			// warning does not say the login is still valid there.
			for _, w := range warnings {
				if msg, _ := w.(map[string]any)["message"].(string); !strings.Contains(msg, "may stay valid on the server") {
					t.Errorf("warning %q; want it to say the login may stay valid", msg)
				}
			}
			for _, l := range srv.Logins() {
				if l.Revoked != (c.revokeStatus == 0) {
					t.Errorf("login %s revoked = %v", l.RefreshToken, l.Revoked)
				}
			}
			if f, _ := e.store(t).Read(); f != nil && len(f.Profiles) > 0 {
				t.Errorf("profiles left after the logout: %v", f.ProfileNames())
			}
			if !slices.Contains(c.args, "--all") {
				// The last profile is gone: an empty list, not null.
				if left, ok := res["profiles"].([]any); !ok || len(left) != 0 {
					t.Errorf("profiles = %#v; want []", res["profiles"])
				}
			}
		})
	}
}

func TestAuthLogoutOfAnAPIKeySendsNothing(t *testing.T) {
	e, srv := oauthEnv(t)
	if r, env := e.run(t, "auth", "login", "--with-key", "msy_stored_key_000000"); r.code != 0 {
		t.Fatalf("exit %d %v", r.code, env)
	}
	r, env := e.run(t, "auth", "logout")
	if _, _, _, revocations, _ := srv.Counts(); r.code != 0 || revocations != 0 || result(env)["status"] != "removed" {
		t.Errorf("exit %d, %d revocations, envelope %v", r.code, revocations, env)
	}
}

// The server keeps a scope of at most 512 bytes; a longer one fails every
// login.
func TestLoginScopeFitsTheServerLimit(t *testing.T) {
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	if scope := loginScope(cat); len(scope) > 512 {
		t.Errorf("the login scope is %d bytes: %s", len(scope), scope)
	}
}

// helperArgsEnv runs this test binary as the CLI with these arguments
// (TestCLIProcess).
const helperArgsEnv = "MESHY_TEST_CLI_ARGS"

// TestCLIProcess is not a test: run with helperArgsEnv set, it is the CLI,
// so other tests can run the CLI in processes of its own.
func TestCLIProcess(t *testing.T) {
	args := os.Getenv(helperArgsEnv)
	if args == "" {
		return
	}
	os.Exit(Execute(t.Context(), Options{Args: strings.Fields(args), Stdout: os.Stdout, Stderr: os.Stderr, Getenv: os.Getenv}))
}

// cli is the CLI in a process of its own, in environment e.
func (e authEnv) cli(args ...string) *osexec.Cmd {
	c := osexec.Command(os.Args[0], "-test.run=^TestCLIProcess$")
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "MESHY_") && !strings.HasPrefix(kv, "DSH_") {
			c.Env = append(c.Env, kv)
		}
	}
	for k, v := range e {
		c.Env = append(c.Env, k+"="+v)
	}
	c.Env = append(c.Env, helperArgsEnv+"="+strings.Join(append(args, "--format", "json"), " "))
	return c
}

// dueLogin stores a login of srv whose access token is due for a refresh:
// 10 of its 15 minutes are gone.
func dueLogin(t *testing.T, e authEnv, srv *oauthtest.Server) {
	t.Helper()
	l := srv.Issue()
	issued := time.Now().Add(-10 * time.Minute)
	if _, err := e.store(t).SaveProfile(t.Context(), "default", auth.Profile{Kind: auth.KindOAuth,
		AccessToken: l.AccessToken, RefreshToken: l.RefreshToken, LoginID: "login-1",
		IssuedAt: issued.UnixMilli(), ExpiresAt: issued.Add(15 * time.Minute).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
}

// Several CLI processes whose login is due at once (agents side by side):
// one refresh between them, no replay, every command succeeds.
func TestConcurrentProcessesRefreshOnce(t *testing.T) {
	e, srv := oauthEnv(t)
	dueLogin(t, e, srv)
	const n = 6
	errs := make([]error, n)
	outs := make([][]byte, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { outs[i], errs[i] = e.cli("balance", "get").CombinedOutput() })
	}
	wg.Wait()
	for i := range n {
		if errs[i] != nil {
			t.Errorf("process %d: %v\n%s", i, errs[i], outs[i])
		}
	}
	refreshes, replays, _, _, calls := srv.Counts()
	if refreshes != 1 || replays != 0 || calls != n {
		t.Errorf("%d refreshes, %d replay revocations, %d API calls; want 1, 0, %d", refreshes, replays, calls, n)
	}
}

// A process killed while its refresh is in flight never stores the rotated
// tokens. The next process's refresh is refused; from then on the login
// asks to be signed in again, and no process sends its refresh token.
func TestRefreshAfterAProcessWasKilledMidRefresh(t *testing.T) {
	e, srv := oauthEnv(t)
	dueLogin(t, e, srv)
	inFlight, killed := make(chan struct{}), make(chan struct{})
	var once sync.Once
	srv.Set(func(s *oauthtest.Server) {
		s.OnRefresh = func() bool {
			first := false
			once.Do(func() { first = true })
			if first {
				close(inFlight)
				<-killed
			}
			return true
		}
	})
	victim := e.cli("balance", "get")
	if err := victim.Start(); err != nil {
		t.Fatal(err)
	}
	<-inFlight
	if err := victim.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = victim.Wait()
	close(killed)
	// The killed process still holds the credentials lock. Another process
	// breaks a lock once it is a minute old; age it rather than wait.
	store := e.store(t).Path
	lock := filepath.Join(filepath.Dir(store), "locks", filepath.Base(store)+".lock")
	old := time.Now().Add(-2 * time.Minute)
	if err := os.Chtimes(lock, old, old); err != nil {
		t.Fatal(err)
	}

	for i, wantExit := range []int{output.ExitAuth, output.ExitAuth} {
		out, err := e.cli("balance", "get").Output()
		exit, _ := err.(*osexec.ExitError)
		if exit == nil || exit.ExitCode() != wantExit || !strings.Contains(string(out), "meshy auth login") {
			t.Errorf("run %d after the kill: %v\n%s", i+1, err, out)
		}
	}
	if refreshes, _, _, _, _ := srv.Counts(); refreshes != 2 {
		t.Errorf("%d refresh requests; want 2: the killed one and the refused one", refreshes)
	}
	if p := e.profile(t, "default"); p.NeedsLoginReason != "invalid_grant" {
		t.Errorf("stored profile %+v; want it marked", p)
	}
}

// A login another process saves while a logout is revoking is not the one
// revoked: it stays, and the result says so.
func TestAuthLogoutKeepsALoginSavedMeanwhile(t *testing.T) {
	cases := map[string]struct {
		args      []string
		saveAs    string
		wantState string
		wantKept  []any
	}{
		"a new login under the same profile": {[]string{"auth", "logout"}, "default", "replaced", nil},
		"a new profile, with --all":          {[]string{"auth", "logout", "--all"}, "fresh", "kept_new_logins", []any{"fresh"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e, srv := oauthEnv(t)
			if r, env := e.run(t, "auth", "login"); r.code != 0 {
				t.Fatalf("login: exit %d %v", r.code, env)
			}
			var once sync.Once
			srv.Set(func(s *oauthtest.Server) {
				s.OnRevoke = func() {
					once.Do(func() {
						l := srv.Issue()
						if _, err := e.store(t).SaveProfile(t.Context(), c.saveAs, auth.Profile{Kind: auth.KindOAuth,
							AccessToken: l.AccessToken, RefreshToken: l.RefreshToken, LoginID: "login-new"}); err != nil {
							t.Error(err)
						}
					})
				}
			})
			r, env := e.run(t, c.args...)
			res := result(env)
			if r.code != 0 || res["status"] != c.wantState {
				t.Fatalf("exit %d, envelope %v; want status %s", r.code, env, c.wantState)
			}
			if c.wantKept != nil && !slices.Equal(res["kept"].([]any), c.wantKept) {
				t.Errorf("kept = %v, want %v", res["kept"], c.wantKept)
			}
			if p := e.profile(t, c.saveAs); p == nil || p.LoginID != "login-new" {
				t.Errorf("the login saved meanwhile is gone: %+v", p)
			}
			logins := srv.Logins()
			if !logins[0].Revoked || logins[1].Revoked {
				t.Errorf("revoked: old %v, new %v; want only the old one", logins[0].Revoked, logins[1].Revoked)
			}
		})
	}
}

// After the server stopped accepting a stored login, the way back is a
// login of that profile on that site, whichever profile is active.
func TestRecoveryFromAMarkedLogin(t *testing.T) {
	cases := map[string]struct {
		profile, region, baseURL string
		wantCommand, wantHint    string
	}{
		"a China-site login":           {"cn-work", "cn", "", "meshy auth login --profile cn-work --region cn", "Run: meshy auth login --profile cn-work --region cn"},
		"a global login, China active": {"global-work", "", "", "meshy auth login --profile global-work --region global", "Run: meshy auth login --profile global-work --region global"},
		"a base that would override the region: no command": {"global-work", "", "https://api.meshy.cn/openapi/v2",
			"", "Unset MESHY_BASE_URL_V2, then run: meshy auth login --profile global-work --region global"},
		"a name to quote: no command": {"global work", "", "", "", "Run: meshy auth login --profile global work --region global, with the profile name quoted"},
		"a name to quote and a base to unset": {"global work", "", "https://api.meshy.cn/openapi/v2", "",
			"Unset MESHY_BASE_URL_V2, then run: meshy auth login --profile global work --region global, with the profile name quoted"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e := newAuthEnv(t)
			store := e.store(t)
			if _, err := store.SaveProfile(t.Context(), c.profile, auth.Profile{Kind: auth.KindOAuth, LoginID: "l", Region: c.region,
				NeedsLoginAt: 1, NeedsLoginReason: "invalid_grant"}); err != nil {
				t.Fatal(err)
			}
			if _, err := store.SaveProfile(t.Context(), "active-cn", auth.Profile{Kind: auth.KindAPIKey, APIKey: "msy_active_cn_00000000", Region: "cn"}); err != nil {
				t.Fatal(err)
			}
			if c.baseURL != "" {
				e["MESHY_BASE_URL_V2"] = c.baseURL
			}
			r, env := e.run(t, "auth", "status", "--profile", c.profile)
			errBody, _ := env["error"].(map[string]any)
			recovery, _ := errBody["recovery"].(map[string]any)
			details, _ := errBody["details"].(map[string]any)
			hint, _ := errBody["hint"].(string)
			command, _ := recovery["command"].(string)
			if r.code != output.ExitAuth || recovery["action"] != "login" || command != c.wantCommand || !strings.HasPrefix(hint, c.wantHint) || details["oauth_error"] != "invalid_grant" {
				t.Errorf("exit %d, error %v", r.code, errBody)
			}
		})
	}
}

// A login that fails for a reason of the site's, not the user's, offers an
// API key too, keeping its own code.
func TestAuthLoginFailureOffersAnAPIKey(t *testing.T) {
	e, srv := oauthEnv(t)
	srv.Set(func(s *oauthtest.Server) { s.DeviceAnswers = []string{"invalid_client"} })
	r, env := e.run(t, "auth", "login")
	errBody, _ := env["error"].(map[string]any)
	recovery, _ := errBody["recovery"].(map[string]any)
	if r.code != output.ExitAuth || recovery["action"] != "use_api_key" {
		t.Errorf("exit %d, error %v; want auth with use_api_key", r.code, errBody)
	}
	srv.Close() // no answer at all: a network error, retryable
	r, env = e.run(t, "auth", "login")
	errBody, _ = env["error"].(map[string]any)
	if r.code != output.ExitNetwork || errBody["retryable"] != true || !strings.Contains(errBody["hint"].(string), "--with-key") {
		t.Errorf("exit %d, error %v; want a retryable network error that names --with-key", r.code, errBody)
	}
}

// create --wait reads the credential again after its create: a stored
// login removed meanwhile stops the wait, and the task it created is kept
// in the error (with the real resolver, not a stub).
func TestCreateWaitAfterTheLoginWasRemoved(t *testing.T) {
	e, _ := oauthEnv(t)
	var gets int
	var mu sync.Mutex
	api := http.NewServeMux()
	api.HandleFunc("POST /openapi/v2/rigging", func(w http.ResponseWriter, r *http.Request) {
		if _, err := e.store(t).Delete(t.Context()); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, task("PENDING", 0, ""))
	})
	api.HandleFunc("GET /openapi/v2/tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gets++
		mu.Unlock()
		io.WriteString(w, task("SUCCEEDED", 100, ""))
	})
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	e["MESHY_BASE_URL_V2"] = srv.URL + "/openapi/v2"
	if r, env := e.run(t, "auth", "login", "--with-key", "msy_stored_key_000000"); r.code != 0 {
		t.Fatalf("exit %d %v", r.code, env)
	}
	r, env := e.run(t, "rigging", "create", "--model-url", "https://assets.test/m.glb", "--wait")
	mu.Lock()
	defer mu.Unlock()
	if r.code != output.ExitAuth || field(env, "result.task_id") != taskID || gets != 0 {
		t.Errorf("exit %d, %d task reads, envelope %v; want exit 3 with the task and no read", r.code, gets, env)
	}
}

// A login whose site cannot be told is not revoked anywhere: the logout
// says where it can be ended, and how to use it again.
func TestAuthLogoutOfALoginOfUnknownOrigin(t *testing.T) {
	e, srv := oauthEnv(t)
	e["MESHY_CREDENTIALS_PATH"] = filepath.Join(t.TempDir(), "shared.json")
	if _, err := e.store(t).SaveProfile(t.Context(), "default", auth.Profile{Kind: auth.KindOAuth,
		AccessToken: "opaque-access-token", RefreshToken: "rt_opaque", LoginID: "l"}); err != nil {
		t.Fatal(err)
	}
	r, env := e.run(t, "auth", "logout")
	warnings, _ := env["warnings"].([]any)
	var msg string
	if len(warnings) == 1 {
		msg, _ = warnings[0].(map[string]any)["message"].(string)
	}
	if _, _, _, revocations, _ := srv.Counts(); r.code != 0 || revocations != 0 || result(env)["status"] != "removed" ||
		!strings.Contains(msg, "on the site it came from") || !strings.Contains(msg, "To use it again: With MESHY_BASE_URL_V2 pointing at the site this login came from") {
		t.Errorf("exit %d, %d revocations, envelope %v", r.code, revocations, env)
	}
}

// A logout whose removal fails here still says the login was not revoked
// on the server.
func TestAuthLogoutFailingHereKeepsTheRevokeWarning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a read-only directory is not enforced on Windows")
	}
	e, _ := oauthEnv(t)
	dir := t.TempDir()
	e["MESHY_CREDENTIALS_PATH"] = filepath.Join(dir, "shared.json")
	if _, err := e.store(t).SaveProfile(t.Context(), "default", auth.Profile{Kind: auth.KindOAuth,
		AccessToken: "opaque-access-token", RefreshToken: "rt_opaque", LoginID: "l"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	r, env := e.run(t, "auth", "logout")
	warnings, _ := env["warnings"].([]any)
	if r.code != output.ExitLocalIO || len(warnings) != 1 || warnings[0].(map[string]any)["code"] != "revoke_failed" {
		t.Fatalf("exit %d, envelope %v; want local_io with the revoke_failed warning", r.code, env)
	}
	// The login is still here, and the warning does not say otherwise.
	if msg, _ := warnings[0].(map[string]any)["message"].(string); strings.Contains(msg, "removed") {
		t.Errorf("the warning claims a removal that failed: %q", msg)
	}
	if f, err := e.store(t).Read(); err != nil || f == nil || f.Profiles["default"] == nil {
		t.Errorf("after the failed logout: %v, %v; want the profile kept", f, err)
	}
}
