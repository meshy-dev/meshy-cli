package cmd

import (
	"context"
	"io"
	"net/http"
	"os"
	osexec "os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/auth"
	"github.com/meshy-dev/meshy-cli/internal/auth/oauthtest"
	"github.com/meshy-dev/meshy-cli/internal/credential"
	"github.com/meshy-dev/meshy-cli/internal/exec"
	"github.com/meshy-dev/meshy-cli/internal/files"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

// recoveryOf is what an auth failure tells a person (the hint on stderr)
// and a script (the envelope's hint and recovery): action "" is a null
// recovery.
type recoveryOf struct {
	exit            int
	hint            string
	action, command string
	retryable       bool
}

// checkRecovery fails unless r failed as want says, on stderr and in its
// envelope alike.
func checkRecovery(t *testing.T, r run, env map[string]any, want recoveryOf) {
	t.Helper()
	if r.code != want.exit {
		t.Errorf("exit %d, want %d\n%s", r.code, want.exit, r.stdout)
	}
	if !strings.Contains(r.stderr, "hint: "+want.hint) {
		t.Errorf("stderr %q, want the hint %q", r.stderr, want.hint)
	}
	if hint, _ := field(env, "error.hint").(string); !strings.HasPrefix(hint, want.hint) {
		t.Errorf("error.hint %q, want %q", hint, want.hint)
	}
	if retryable := field(env, "error.retryable"); retryable != want.retryable {
		t.Errorf("error.retryable %v, want %v", retryable, want.retryable)
	}
	if want.action == "" {
		if rec := field(env, "error.recovery"); rec != nil {
			t.Errorf("error.recovery %v, want null", rec)
		}
		return
	}
	command, _ := field(env, "error.recovery.command").(string)
	if field(env, "error.recovery.action") != want.action || command != want.command {
		t.Errorf("error.recovery %v, want action %q, command %q", field(env, "error.recovery"), want.action, want.command)
	}
}

// productionEnv is an auth environment on the production site, with a
// proxy that answers nothing, so a request that should not be sent fails
// rather than reach the API.
func productionEnv(t *testing.T) authEnv {
	t.Helper()
	e := newAuthEnv(t)
	e["HTTPS_PROXY"] = "http://127.0.0.1:9"
	return e
}

// writeCredentials writes a credentials file as it is, in the directory
// e's commands read.
func writeCredentials(t *testing.T, e authEnv, body string) {
	t.Helper()
	path := e.store(t).Path
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// expiredOAuth stores profile name as an OAuth login whose access token
// expired a minute ago, with refresh as its refresh token.
func expiredOAuth(t *testing.T, e authEnv, name, region, access, refresh string) {
	t.Helper()
	issued := time.Now().Add(-16 * time.Minute)
	if _, err := e.store(t).SaveProfile(t.Context(), name, auth.Profile{Kind: auth.KindOAuth, Region: region,
		AccessToken: access, RefreshToken: refresh, LoginID: "login-1",
		IssuedAt: issued.UnixMilli(), ExpiresAt: issued.Add(15 * time.Minute).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
}

// Each auth failure an API command can meet says how to recover from it:
// on the stored login's own site and under its own profile, or after what
// has to come first, and never a bare login where that could sign in to
// another site or overwrite another profile.
func TestAuthErrorsSayHowToRecover(t *testing.T) {
	const custom = "With MESHY_BASE_URL_V2 pointing at the site this login came from, run: meshy auth login"
	const unlock = "Unlock the OS keychain and retry, or sign in again. "
	type recoveryCase struct {
		setup func(t *testing.T) authEnv
		args  []string
		want  func(e authEnv) recoveryOf
	}
	cases := map[string]recoveryCase{
		"no login, production": {
			setup: productionEnv,
			want:  func(authEnv) recoveryOf { return recoveryOf{exit: 3, hint: auth.LoginHint, action: "login"} },
		},
		"no login, another site": {
			setup: func(t *testing.T) authEnv { e, _ := oauthEnv(t); return e },
			want: func(authEnv) recoveryOf {
				return recoveryOf{exit: 3, hint: "With MESHY_BASE_URL_V2 still set to this API base, run: meshy auth login  (or export MESHY_API_KEY)", action: "login"}
			},
		},
		"the active profile is not stored": {
			setup: func(t *testing.T) authEnv {
				e := productionEnv(t)
				writeCredentials(t, e, `{"active_profile":"work","profiles":{"default":{"kind":"api_key","secret":"v1.file.AAAA"}}}`)
				return e
			},
			want: func(authEnv) recoveryOf {
				return recoveryOf{exit: 3, hint: "Run: meshy auth login --profile work  (or export MESHY_API_KEY)", action: "login"}
			},
		},
		"a placeholder key in a China profile, not the active one": {
			setup: func(t *testing.T) authEnv {
				e := productionEnv(t)
				writeCredentials(t, e, `{"active_profile":"default","profiles":{"default":{"kind":"api_key","secret":"v1.file.AAAA"},`+
					`"cn-work":{"kind":"api_key","region":"cn","api_key":"YOUR_MESHY_API_KEY_HERE"}}}`)
				return e
			},
			args: []string{"--profile", "cn-work"},
			want: func(authEnv) recoveryOf {
				return recoveryOf{exit: 3, hint: "Run: meshy auth login --profile cn-work --region cn  (or export MESHY_API_KEY)",
					action: "login", command: "meshy auth login --profile cn-work --region cn"}
			},
		},
		"--profile names no stored login, another site": {
			setup: func(t *testing.T) authEnv { e, _ := oauthEnv(t); return e },
			args:  []string{"--profile", "work"},
			want: func(authEnv) recoveryOf {
				return recoveryOf{exit: 3, hint: "With MESHY_BASE_URL_V2 still set to this API base, run: meshy auth login --profile work  (or export MESHY_API_KEY)"}
			},
		},
		"an expired login without a refresh token, production": {
			setup: func(t *testing.T) authEnv {
				e := productionEnv(t)
				expiredOAuth(t, e, "work", "cn", "at_expired", "")
				return e
			},
			args: []string{"--profile", "work"},
			want: func(authEnv) recoveryOf {
				return recoveryOf{exit: 3, hint: "Run: meshy auth login --profile work --region cn  (or export MESHY_API_KEY)",
					action: "login", command: "meshy auth login --profile work --region cn"}
			},
		},
		"an expired login without a refresh token, another site": {
			setup: func(t *testing.T) authEnv {
				e, srv := oauthEnv(t)
				expiredOAuth(t, e, "default", "", srv.Issue().AccessToken, "")
				return e
			},
			want: func(authEnv) recoveryOf { return recoveryOf{exit: 3, hint: custom, action: "login"} },
		},
		"a stored login whose key does not open, production": {
			setup: func(t *testing.T) authEnv {
				e := productionEnv(t)
				writeCredentials(t, e, `{"active_profile":"work","profiles":{"work":{"kind":"api_key","region":"cn","secret":"v1.file.AAAA"}}}`)
				return e
			},
			want: func(authEnv) recoveryOf {
				return recoveryOf{exit: 3, hint: unlock + "Run: meshy auth login --profile work --region cn  (or export MESHY_API_KEY)",
					action: "login", command: "meshy auth login --profile work --region cn"}
			},
		},
		"a stored login whose key does not open, another site": {
			setup: func(t *testing.T) authEnv {
				e, _ := oauthEnv(t)
				writeCredentials(t, e, `{"active_profile":"default","profiles":{"default":{"kind":"api_key","secret":"v1.file.AAAA"}}}`)
				return e
			},
			want: func(authEnv) recoveryOf { return recoveryOf{exit: 3, hint: unlock + custom, action: "login"} },
		},
		"the token endpoint refuses the refresh, another site": {
			setup: func(t *testing.T) authEnv {
				e, srv := oauthEnv(t)
				l := srv.Issue()
				expiredOAuth(t, e, "default", "", l.AccessToken, l.RefreshToken)
				srv.Set(func(s *oauthtest.Server) { s.RefreshStatus = http.StatusBadRequest })
				return e
			},
			want: func(authEnv) recoveryOf { return recoveryOf{exit: 3, hint: custom, action: "login"} },
		},
	}
	if runtime.GOOS != "windows" { // a read-only directory is not enforced there
		// A sandbox that reads the credentials but cannot write them: no
		// refresh is sent, and the expired login is an auth failure (exit
		// 3), which says where it can be refreshed.
		cases["an expired login where the credentials cannot be written"] = recoveryCase{
			setup: func(t *testing.T) authEnv {
				e, srv := oauthEnv(t)
				l := srv.Issue()
				expiredOAuth(t, e, "default", "", l.AccessToken, l.RefreshToken)
				dir := e["MESHY_CONFIG_DIR"]
				if err := os.Chmod(dir, 0o500); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
				return e
			},
			want: func(e authEnv) recoveryOf {
				return recoveryOf{exit: output.ExitAuth, hint: "Run any meshy command where " + e["MESHY_CONFIG_DIR"] +
					" is writable (outside a sandbox) to refresh the login, then retry; or export MESHY_API_KEY."}
			},
		}
		cases["refreshed, but the new tokens cannot be stored"] = recoveryCase{
			setup: func(t *testing.T) authEnv {
				e, srv := oauthEnv(t)
				l := srv.Issue()
				expiredOAuth(t, e, "default", "", l.AccessToken, l.RefreshToken)
				dir := e["MESHY_CONFIG_DIR"]
				t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
				srv.Set(func(s *oauthtest.Server) {
					s.OnRefresh = func() bool { return os.Chmod(dir, 0o500) == nil }
				})
				return e
			},
			// A new login writes the same file: no recovery signs in now.
			want: func(e authEnv) recoveryOf {
				return recoveryOf{exit: output.ExitLocalIO, hint: "First fix what kept " + filepath.Join(e["MESHY_CONFIG_DIR"], "credentials.v2.dev.json") +
					" from being written (see the error message), then sign in again. " + custom}
			},
		}
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e := c.setup(t)
			r, env := e.run(t, append([]string{"balance", "get"}, c.args...)...)
			checkRecovery(t, r, env, c.want(e))
		})
	}
}

// replaceOnPeek saves another login under the profile right after the
// executor peeks at the credential: between the read a create starts with
// and the one it sends with.
type replaceOnPeek struct {
	credential.Resolver
	replace func(ctx context.Context)
}

func (r replaceOnPeek) Peek(ctx context.Context, q credential.Query) (credential.Credential, error) {
	c, err := r.Resolver.(credential.Peeker).Peek(ctx, q)
	r.replace(ctx)
	return c, err
}

// oauthLogin stores profile name as an OAuth login of user, valid for an
// hour.
func oauthLogin(ctx context.Context, t *testing.T, e authEnv, name, login, user string) {
	now := time.Now()
	if _, err := e.store(t).SaveProfile(ctx, name, auth.Profile{Kind: auth.KindOAuth, AccessToken: "at_" + login, RefreshToken: "rt_" + login,
		LoginID: login, UserID: user, IssuedAt: now.UnixMilli(), ExpiresAt: now.Add(time.Hour).UnixMilli()}); err != nil {
		t.Error(err)
	}
}

const (
	sameAccountAgain = "Run the command again: profile 'work' now holds a new login of the same account."
	checkAccount     = "Another run may use another account or site: check which it would use (meshy auth status), and run the command again only if that is the account to use."
)

// A login replaced under the same profile before a create is sent stops the
// create with nothing sent and nothing recorded. The way on is another run,
// not a login (one without --profile writes the default profile), and only
// when the profile holds the same account: otherwise that run would pay
// with another account, so a person checks it first.
func TestALoginReplacedBeforeACreateIsSent(t *testing.T) {
	cases := map[string]struct {
		user string
		want recoveryOf
	}{
		"by a login of the same account": {"user-1", recoveryOf{exit: 3, hint: sameAccountAgain, action: "retry", retryable: true}},
		"by a login of another account":  {"user-2", recoveryOf{exit: 3, hint: checkAccount}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			a := newAPI(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTeapot) })
			e := newAuthEnv(t)
			e["MESHY_BASE_URL_V2"] = a.srv.URL + "/openapi/v2"
			oauthLogin(t.Context(), t, e, "work", "login-1", "user-1")
			orig := newExecutor
			t.Cleanup(func() { newExecutor = orig })
			newExecutor = func(inv *Invocation) *exec.Executor {
				x := orig(inv)
				x.Credentials = replaceOnPeek{x.Credentials, func(ctx context.Context) { oauthLogin(ctx, t, e, "work", "login-2", c.user) }}
				return x
			}
			r, env := e.run(t, "rigging", "create", "--model-url", "https://assets.test/m.glb")
			checkRecovery(t, r, env, c.want)
			if len(a.got) != 0 {
				t.Errorf("requests %v, want none", a.got)
			}
			if records, _ := filepath.Glob(filepath.Join(e["MESHY_CONFIG_DIR"], "operations", "*.json")); len(records) != 0 {
				t.Errorf("operation records %v, want none", records)
			}
		})
	}
}

// A login replaced under the same profile after create --wait created its
// task: nothing says to run the create again, which could create another
// task. The same account waits for the task with that profile, also when
// another profile became active; another account cannot (the task is the
// first account's), so the hint says to wait signed in as it.
func TestCreateWaitAfterALoginWasReplaced(t *testing.T) {
	const baseMark = "<base>" // the run's API base, known once the server is up
	// The run's API base, which MESHY_BASE_URL_V2 chose; the profile also
	// when it was the active one: another may be active by the time the
	// command runs.
	wait := "meshy tasks wait " + taskID + " --base-url-v2 " + baseMark + " --profile work"
	sameWait := recoveryOf{exit: 3, hint: "Run: " + wait + "  (running the create again could create another task)", action: "wait", command: wait}
	// The run's profile no longer holds the login: the hint says what reads
	// the task (that account, on the run's site, under a profile of its own,
	// with a sign-in as the run's login was) and waits with it, <name>
	// standing for it.
	belongs := "Task " + taskID + " belongs to the account this command started with, on " + baseMark +
		", and profile 'work' no longer holds that login. To wait for it, sign that account in on that site, under a profile of its own, " +
		"with the kind of credential this command used (a sign-in through the browser), then run: meshy tasks wait " + taskID + " --base-url-v2 " + baseMark + " --profile <name>"
	cases := map[string]struct {
		was, user string // the user id of the run's login and of the new one
		// otherActive also makes another profile active; active runs
		// without --profile, which the wait names all the same.
		otherActive, active bool
		want                recoveryOf
	}{
		"by a login of the same account":   {"user-1", "user-1", false, false, sameWait},
		"by a login of another account":    {"user-1", "user-2", false, false, recoveryOf{exit: 3, hint: belongs}},
		"by a login of an unknown account": {"", "", false, false, recoveryOf{exit: 3, hint: belongs}},
		"by a login of the same account, with another profile made active, under --profile": {"user-1", "user-1", true, false, sameWait},
		"by a login of the same account, with another profile made active":                  {"user-1", "user-1", true, true, sameWait},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			var e authEnv
			a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost {
					t.Errorf("%s %s after the create", r.Method, r.URL)
					return
				}
				oauthLogin(r.Context(), t, e, "work", "login-2", c.user)
				if c.otherActive {
					oauthLogin(r.Context(), t, e, "other", "login-3", "user-2")
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusAccepted)
				io.WriteString(w, task("PENDING", 0, ""))
			})
			e = newAuthEnv(t)
			e["MESHY_BASE_URL_V2"] = a.srv.URL + "/openapi/v2"
			oauthLogin(t.Context(), t, e, "work", "login-1", c.was)
			args := []string{"rigging", "create", "--model-url", "https://assets.test/m.glb", "--wait"}
			if !c.active {
				args = append(args, "--profile", "work")
			}
			r, env := e.run(t, args...)
			want := c.want
			want.hint = strings.ReplaceAll(want.hint, baseMark, e["MESHY_BASE_URL_V2"])
			want.command = strings.ReplaceAll(want.command, baseMark, e["MESHY_BASE_URL_V2"])
			checkRecovery(t, r, env, want)
			// Only an outcome that waits as the same account carries a
			// command to run as it is, in the message as anywhere else.
			msg, _ := field(env, "error.message").(string)
			if runnable := strings.Contains(msg, "`meshy tasks wait"); runnable != (c.want.action == "wait") {
				t.Errorf("error.message %q: a command to run as it is: %v, want %v", msg, runnable, c.want.action == "wait")
			}
			if field(env, "result.task_id") != taskID || field(env, "result.submission.state") != "accepted" {
				t.Errorf("result %v, want the created task", field(env, "result"))
			}
			// The commands that read the task on, only where they run as
			// the account that created it.
			withNext := c.want.action == "wait"
			if (field(env, "result.next") != nil) != withNext || (withNext && field(env, "result.next.wait") != want.command) {
				t.Errorf("result.next %v, want it only with the wait recovery", field(env, "result.next"))
			}
			if strings.Contains(r.stderr, "Run the command again") {
				t.Errorf("stderr %q says to run the create again", r.stderr)
			}
			if len(a.got) != 1 {
				t.Errorf("requests %v, want the create alone", a.got)
			}
		})
	}
}

// A refresh the token endpoint rate-limits after create --wait created its
// task is retryable: running the create again could create another task, so
// the way on is waiting for it.
func TestCreateWaitRefreshRateLimitedAfterTheCreate(t *testing.T) {
	var e authEnv
	var origin string
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case auth.MetadataPath:
			io.WriteString(w, `{"issuer":"`+origin+`","token_endpoint":"`+origin+`/openapi/oauth/token","grant_types_supported":["refresh_token"]}`)
		case "/openapi/oauth/token":
			w.WriteHeader(http.StatusTooManyRequests)
			io.WriteString(w, `{"error":"slow_down","error_description":"slow down"}`)
		case "/openapi/v2/rigging":
			// The same login, its access token expired once the task
			// was accepted: the next read refreshes it.
			past := time.Now().Add(-time.Hour)
			access := oauthtest.MintAt(origin, "login-1", past, past.Add(15*time.Minute))
			if _, err := e.store(t).SaveProfile(r.Context(), "work", auth.Profile{Kind: auth.KindOAuth, AccessToken: access, RefreshToken: "rt_login-1",
				LoginID: "login-1", UserID: "user-1", IssuedAt: past.UnixMilli(), ExpiresAt: past.Add(15 * time.Minute).UnixMilli()}); err != nil {
				t.Error(err)
			}
			w.WriteHeader(http.StatusAccepted)
			io.WriteString(w, task("PENDING", 0, ""))
		default:
			t.Errorf("%s %s", r.Method, r.URL)
		}
	})
	origin = a.srv.URL
	e = newAuthEnv(t)
	e["MESHY_BASE_URL_V2"] = origin + "/openapi/v2"
	oauthLogin(t.Context(), t, e, "work", "login-1", "user-1")
	r, env := e.run(t, "rigging", "create", "--model-url", "https://assets.test/m.glb", "--wait", "--profile", "work")
	wait := "meshy tasks wait " + taskID + " --base-url-v2 " + e["MESHY_BASE_URL_V2"] + " --profile work"
	checkRecovery(t, r, env, recoveryOf{exit: output.ExitRateLimit,
		hint: "Run: " + wait + "  (running the create again could create another task)", action: "wait", command: wait})
	if field(env, "result.task_id") != taskID || field(env, "result.next.wait") != wait {
		t.Errorf("result %v, want the task and the wait command", field(env, "result"))
	}
	posts := 0
	for _, l := range a.requests() {
		if strings.HasPrefix(l, "POST /openapi/v2/") {
			posts++
		}
	}
	if posts != 1 {
		t.Errorf("requests %v, want one create", a.requests())
	}
}

// A refresh after create --wait created its task, which moved a pre-0.8
// plain-text login to the v2 file but could not delete the old one: the
// error says to delete it by hand and nothing about running the command
// again, which would create another task; the task, the commands that pick
// it up and the one create stay.
func TestCreateWaitWhoseRefreshLeftThePre08File(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("only macOS lets a user keep a file from being deleted in a directory they can write (chflags uchg)")
	}
	var e authEnv
	var origin, legacy string
	plain := func(access string, expires time.Time) string {
		return `{"active_profile":"work","profiles":{"work":{"kind":"oauth","access_token":"` + access +
			`","refresh_token":"rt_login-1","user_id":"user-1","login_id":"login-1","expires_at":` + strconv.FormatInt(expires.UnixMilli(), 10) + `}}}`
	}
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case auth.MetadataPath:
			io.WriteString(w, `{"issuer":"`+origin+`","token_endpoint":"`+origin+`/openapi/oauth/token","grant_types_supported":["refresh_token"]}`)
		case "/openapi/oauth/token":
			now := time.Now()
			io.WriteString(w, `{"access_token":"`+oauthtest.MintAt(origin, "login-1", now, now.Add(15*time.Minute))+
				`","refresh_token":"rt_login-2","expires_in":900,"token_type":"Bearer"}`)
		case "/openapi/v2/rigging":
			// The same login, its access token expired once the task was
			// accepted, still in the pre-0.8 file, which is now locked.
			past := time.Now().Add(-time.Hour)
			if err := os.WriteFile(legacy, []byte(plain(oauthtest.MintAt(origin, "login-1", past, past.Add(15*time.Minute)), past.Add(15*time.Minute))), 0o600); err != nil {
				t.Error(err)
			}
			if out, err := osexec.Command("chflags", "uchg", legacy).CombinedOutput(); err != nil {
				t.Errorf("chflags: %v %s", err, out)
			}
			w.WriteHeader(http.StatusAccepted)
			io.WriteString(w, task("PENDING", 0, ""))
		default:
			t.Errorf("%s %s", r.Method, r.URL)
		}
	})
	origin = a.srv.URL
	e = newAuthEnv(t)
	e["MESHY_BASE_URL_V2"] = origin + "/openapi/v2"
	dir := e["MESHY_CONFIG_DIR"]
	legacy = filepath.Join(dir, "credentials.dev.json")
	os.MkdirAll(dir, 0o700)
	now := time.Now()
	if err := os.WriteFile(legacy, []byte(plain(oauthtest.MintAt(origin, "login-1", now, now.Add(time.Hour)), now.Add(time.Hour))), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if out, err := osexec.Command("chflags", "nouchg", legacy).CombinedOutput(); err != nil {
			t.Errorf("chflags nouchg: %v %s", err, out)
		}
	})
	r, env := e.run(t, "rigging", "create", "--model-url", "https://assets.test/m.glb", "--wait", "--profile", "work")
	wait := "meshy tasks wait " + taskID + " --base-url-v2 " + e["MESHY_BASE_URL_V2"] + " --profile work"
	want := "Delete " + legacy + " by hand: it may still hold the login in plain text, and the CLI no longer reads it once " +
		filepath.Join(dir, "credentials.v2.dev.json") + " exists."
	if hint, _ := field(env, "error.hint").(string); r.code != output.ExitLocalIO || field(env, "error.code") != "local_io" || hint != want {
		t.Errorf("exit %d, error %v; want %d, local_io and the hint %q", r.code, field(env, "error"), output.ExitLocalIO, want)
	}
	if rec := field(env, "error.recovery"); rec != nil {
		t.Errorf("error.recovery %v, want null", rec)
	}
	if msg, _ := field(env, "error.message").(string); !strings.Contains(msg, "`"+wait+"` waits for it") {
		t.Errorf("error.message %q, want it to name %q", msg, wait)
	}
	if field(env, "result.task_id") != taskID || field(env, "result.submission.state") != "accepted" || field(env, "result.next.wait") != wait {
		t.Errorf("result %v, want the created task and its wait command", field(env, "result"))
	}
	posts := 0
	for _, l := range a.requests() {
		if strings.HasPrefix(l, "POST /openapi/v2/") {
			posts++
		}
	}
	if posts != 1 {
		t.Errorf("requests %v, want one create", a.requests())
	}
}

// A credential the v2 API refuses for its permissions (403
// scope_not_granted) is an auth error that names the ones it lacks. A
// stored login is signed in again under its own profile, on its own site,
// after the API reference that names the permissions is fetched; a host
// app's login in that app; an API key needs other permissions, or another
// key, never a login.
func TestAPermissionTheCredentialLacks(t *testing.T) {
	const (
		body  = `{"type":"permission_denied","code":"scope_not_granted","message":"This credential lacks the permissions the request needs: task:task:read","doc_url":null,"required_scopes":["task:task:read"]}`
		lacks = "The login lacks a permission this request needs (task:task:read). "
	)
	refreshFor := func(cmd string) string {
		return lacks + "Run " + cmd + ", so that a login asks for the permissions of every command, then sign in again and approve them all. "
	}
	orig := newExecutor
	t.Cleanup(func() { newExecutor = orig })
	newExecutor = func(inv *Invocation) *exec.Executor {
		x := orig(inv)
		x.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		return x
	}
	login := func(name, region string) func(e authEnv) {
		return func(e authEnv) {
			now := time.Now()
			if _, err := e.store(t).SaveProfile(t.Context(), name, auth.Profile{Kind: auth.KindOAuth, Region: region, AccessToken: "at_1", RefreshToken: "rt_1",
				LoginID: "login-1", UserID: "user-1", IssuedAt: now.UnixMilli(), ExpiresAt: now.Add(time.Hour).UnixMilli()}); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, c := range map[string]struct {
		setup func(e authEnv)
		args  []string
		want  recoveryOf
	}{
		"a stored login": {login("default", ""), nil, recoveryOf{exit: 3, action: "login", command: "meshy auth login --region global",
			hint: refreshFor("meshy catalog refresh --base-url-v2 https://api.meshy.ai/openapi/v2") + "Run: meshy auth login --region global  (or export MESHY_API_KEY)"}},
		"a stored login of the China site": {login("work", "cn"), nil, recoveryOf{exit: 3, action: "login", command: "meshy auth login --profile work --region cn",
			hint: refreshFor("meshy catalog refresh --base-url-v2 https://api.meshy.cn/openapi/v2 --profile work") + "Run: meshy auth login --profile work --region cn  (or export MESHY_API_KEY)"}},
		"a China profile selected while global is active": {func(e authEnv) {
			login("work", "cn")(e)
			login("default", "")(e) // leaves default (global) active
		}, []string{"--profile", "work"}, recoveryOf{exit: 3, action: "login", command: "meshy auth login --profile work --region cn",
			hint: refreshFor("meshy catalog refresh --base-url-v2 https://api.meshy.cn/openapi/v2 --profile work") + "Run: meshy auth login --profile work --region cn  (or export MESHY_API_KEY)"}},
		"a profile name needing shell quotes": {func(e authEnv) {
			login("work 'cn'", "cn")(e)
			login("default", "")(e)
		}, []string{"--profile", "work 'cn'"}, recoveryOf{exit: 3, action: "login",
			hint: refreshFor("meshy catalog refresh --base-url-v2 https://api.meshy.cn/openapi/v2 --profile "+files.ShellWord("work 'cn'")) + "Run: meshy auth login --profile work 'cn' --region cn, with the profile name quoted for your shell  (or export MESHY_API_KEY)"}},
		"a stored login on another API base": {func(e authEnv) {
			e["MESHY_BASE_URL_V2"] = "https://api.example.test/openapi/v2"
			login("default", "")(e)
		}, nil, recoveryOf{exit: 3, action: "login",
			hint: refreshFor("meshy catalog refresh --base-url-v2 https://api.example.test/openapi/v2") + "With MESHY_BASE_URL_V2 pointing at the site this login came from, run: meshy auth login"}},
		"a host app's login": {func(e authEnv) { e["DSH_MESHY_CREDENTIAL"] = "aaa.bbb.ccc" }, nil, recoveryOf{exit: 3, action: "login",
			hint: lacks + "Sign in again in the host app that supplied the credential, and approve every permission it asks for."}},
		"an API key": {func(e authEnv) { e["MESHY_API_KEY"] = "msy_test_key" }, nil, recoveryOf{exit: 3,
			hint: "The API key lacks a permission this request needs (task:task:read): use a key with that access, or give it to this one with Edit access in the key's menu on the API Keys page (https://www.meshy.ai/developers/keys)."}},
	} {
		// tasks stream opens its request apart from every other command.
		for _, verb := range []string{"get", "stream"} {
			t.Run(name+", tasks "+verb, func(t *testing.T) {
				e := newAuthEnv(t)
				c.setup(e)
				args := append([]string{"tasks", verb, taskID}, c.args...)
				r, env := e.run(t, args...)
				checkRecovery(t, r, env, c.want)
				scopes, _ := field(env, "error.details.required_scopes").([]any)
				if field(env, "error.code") != "auth" || field(env, "error.details.code") != "scope_not_granted" || len(scopes) != 1 || scopes[0] != "task:task:read" {
					t.Errorf("error %v; want auth with the missing permission", field(env, "error"))
				}
			})
		}
	}
}
