package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	osexec "os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/auth"
	"github.com/meshy-dev/meshy-cli/internal/auth/oauthtest"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

// doctor runs meshy doctor in e, with waits between GET attempts skipped.
func doctor(t *testing.T, e authEnv, args ...string) (run, map[string]any) {
	t.Helper()
	r := runEnv(t, e, append(append([]string{"doctor"}, args...), "--format", "json")...)
	return r, r.envelope(t)
}

// checks are a doctor result's checks by id.
func checks(t *testing.T, env map[string]any) map[string]map[string]any {
	t.Helper()
	res := result(env)
	out := map[string]map[string]any{}
	list, _ := res["checks"].([]any)
	for _, c := range list {
		m := c.(map[string]any)
		out[m["id"].(string)] = m
	}
	if len(out) != 10 {
		t.Fatalf("checks %v, want the ten", list)
	}
	return out
}

// expect fails when a check's status is not status or its detail lacks
// part.
func expect(t *testing.T, cs map[string]map[string]any, id, status, part string) {
	t.Helper()
	c := cs[id]
	if c["status"] != status || !strings.Contains(c["detail"].(string), part) {
		t.Errorf("%s: %v, want %s with %q", id, c, status, part)
	}
}

// Without --check-api, doctor sends nothing, exits 0 though nothing is set
// up, and creates nothing.
func TestDoctorSendsNothingWithoutCheckAPI(t *testing.T) {
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) { t.Errorf("request %s %s", r.Method, r.URL) })
	e := newAuthEnv(t)
	e["MESHY_BASE_URL_V2"] = a.srv.URL + "/openapi/v2"
	r, env := doctor(t, e)
	if r.code != 0 || env["ok"] != true {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
	cs := checks(t, env)
	expect(t, cs, "cli", "ok", "meshy-cli")
	expect(t, cs, "agent", "ok", "no AI agent detected")
	expect(t, cs, "config_dir", "ok", "does not exist yet")
	expect(t, cs, "base_url", "ok", a.srv.URL+"/openapi/v2 (from MESHY_BASE_URL_V2)")
	expect(t, cs, "credential", "warn", "no credential")
	// The shared error's hint: a login lands here only while
	// MESHY_BASE_URL_V2 stays set.
	expect(t, cs, "credential", "warn", "With MESHY_BASE_URL_V2 still set to this API base, run: meshy auth login  (or export MESHY_API_KEY)")
	expect(t, cs, "key_store", "skipped", "no stored login")
	expect(t, cs, "workspace", "skipped", "--workspace not given")
	expect(t, cs, "oauth", "skipped", "--check-api")
	expect(t, cs, "api", "skipped", "--check-api")
	// No error names a profile to sign in to, so there is no fix.
	if fix, ok := cs["credential"]["fix"]; ok {
		t.Errorf("credential fix %v, want none", fix)
	}
	res := result(env)
	if v, ok := res["login_ready"]; !ok || v != nil {
		t.Errorf("login_ready %v, want null", v)
	}
	if v, ok := res["api_ready"]; !ok || v != nil {
		t.Errorf("api_ready %v, want null", v)
	}
	if _, err := os.Stat(e["MESHY_CONFIG_DIR"]); !os.IsNotExist(err) {
		t.Errorf("the configuration directory: %v, want it not created", err)
	}
	// The probe of the parent leaves nothing behind.
	if ents, err := os.ReadDir(filepath.Dir(e["MESHY_CONFIG_DIR"])); err != nil || len(ents) != 0 {
		t.Errorf("the parent holds %v (%v), want nothing", ents, err)
	}
}

// After a login, every check passes, --check-api sends the metadata GET and
// one balance GET, and no token is printed.
func TestDoctorAfterALogin(t *testing.T) {
	e, srv := oauthEnv(t)
	if r, env := e.run(t, "auth", "login"); r.code != 0 {
		t.Fatalf("login: exit %d %v", r.code, env)
	}
	_, _, _, _, before := srv.Counts()
	r, env := doctor(t, e, "--check-api")
	if r.code != 0 {
		t.Fatalf("exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	cs := checks(t, env)
	expect(t, cs, "config_dir", "ok", "is a writable directory")
	expect(t, cs, "credential", "ok", `the stored login "default" (oauth) is in effect`)
	expect(t, cs, "key_store", "ok", `the stored login "default" opens with its file key`)
	expect(t, cs, "oauth", "ok", "the OAuth metadata of "+srv.URL+" names the device and token endpoints meshy auth login uses (not called by this check)")
	expect(t, cs, "api", "ok", "GET /v2/balance answered: 100 credits")
	res := result(env)
	if res["login_ready"] != true || res["api_ready"] != true {
		t.Errorf("login_ready %v, api_ready %v", res["login_ready"], res["api_ready"])
	}
	if _, _, _, _, after := srv.Counts(); after-before != 1 {
		t.Errorf("%d API calls, want the one balance GET", after-before)
	}
	for _, l := range srv.Logins() {
		for _, secret := range []string{l.AccessToken, l.RefreshToken} {
			if strings.Contains(r.stdout+r.stderr, secret) {
				t.Errorf("a token is printed:\n%s%s", r.stdout, r.stderr)
			}
		}
	}
	entries, _ := os.ReadDir(e["MESHY_CONFIG_DIR"])
	for _, d := range entries {
		if strings.HasPrefix(d.Name(), ".meshy-doctor-") {
			t.Errorf("left %s in the configuration directory", d.Name())
		}
	}
}

// With --check-api, doctor exits as the balance GET does, with the report
// as the error's result; the OAuth check alone never fails the run.
func TestDoctorCheckAPI(t *testing.T) {
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gone := "http://" + closed.Addr().String() + "/openapi/v2"
	closed.Close()

	cases := map[string]struct {
		login       bool
		apiKey      bool
		keyFile     bool // --api-key-file names a file that is not there
		base        string
		setup       func(*oauthtest.Server)
		code        int
		errCode     string
		login_ready bool
		api_ready   bool
		oauth, api  string // status
		part        string // in the oauth check's detail
		retried     bool   // the balance read was tried again
	}{
		"an API key the API refuses": {
			apiKey: true, code: 3, errCode: "auth", login_ready: true, oauth: "ok", api: "fail", part: "names the device and token endpoints",
		},
		// Exits as meshy balance get does: a usage error, not auth.
		"an --api-key-file that is not there": {
			keyFile: true, code: 2, errCode: "usage", login_ready: true, oauth: "ok", api: "fail",
		},
		"an API that cannot be reached": {
			apiKey: true, base: gone, code: 7, errCode: "network", oauth: "fail", api: "fail", part: "", retried: true,
		},
		"a server with no device login": {
			login: true, setup: func(s *oauthtest.Server) { s.NoDevice = true }, code: 0, api_ready: true, oauth: "fail", api: "ok", part: "offers no device login",
		},
		"a server that names no revocation endpoint": {
			login: true, setup: func(s *oauthtest.Server) { s.NoRevocation = true }, code: 0, login_ready: true, api_ready: true, oauth: "ok", api: "ok",
			part: "names no revocation endpoint",
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e, srv := oauthEnv(t)
			if c.login {
				if r, env := e.run(t, "auth", "login"); r.code != 0 {
					t.Fatalf("login: exit %d %v", r.code, env)
				}
			}
			if c.apiKey {
				e["MESHY_API_KEY"] = "msy_test_key"
			}
			if c.base != "" {
				e["MESHY_BASE_URL_V2"] = c.base
			}
			if c.setup != nil {
				srv.Set(c.setup)
			}
			args := []string{"--check-api"}
			if c.keyFile {
				args = append(args, "--api-key-file", filepath.Join(t.TempDir(), "gone.env"))
			}
			r, env := doctor(t, e, args...)
			if r.code != c.code {
				t.Fatalf("exit %d, want %d\n%s", r.code, c.code, r.stdout)
			}
			res := result(env)
			if c.code != 0 && field(env, "error.code") != c.errCode {
				t.Errorf("error %v, want %s", field(env, "error"), c.errCode)
			}
			if res["login_ready"] != c.login_ready || res["api_ready"] != c.api_ready {
				t.Errorf("login_ready %v, api_ready %v; want %v, %v", res["login_ready"], res["api_ready"], c.login_ready, c.api_ready)
			}
			cs := checks(t, env)
			expect(t, cs, "oauth", c.oauth, c.part)
			expect(t, cs, "api", c.api, "")
			// A login would not replace the API key, which takes priority.
			if fix, ok := cs["api"]["fix"]; ok {
				t.Errorf("api fix %v, want none", fix)
			}
			if c.keyFile {
				expect(t, cs, "credential", "fail", "gone.env")
			}
			if strings.Contains(r.stdout+r.stderr, "msy_test_key") {
				t.Errorf("the API key is printed:\n%s%s", r.stdout, r.stderr)
			}
			// The read's warnings reach the envelope.
			if got := strings.Contains(r.stdout, `"request_retried"`); got != c.retried {
				t.Errorf("request_retried warning %v, want %v\n%s", got, c.retried, r.stdout)
			}
		})
	}
}

// A setup that is broken is reported, with its fix, and still exits 0.
func TestDoctorReportsWhatIsBroken(t *testing.T) {
	t.Run("a stored login whose key is gone", func(t *testing.T) {
		e, _ := oauthEnv(t)
		if r, env := e.run(t, "auth", "login"); r.code != 0 {
			t.Fatalf("login: exit %d %v", r.code, env)
		}
		if err := os.Remove(filepath.Join(e["MESHY_CONFIG_DIR"], "master.key")); err != nil {
			t.Fatal(err)
		}
		r, env := doctor(t, e)
		if r.code != 0 {
			t.Fatalf("exit %d\n%s", r.code, r.stdout)
		}
		cs := checks(t, env)
		expect(t, cs, "credential", "fail", "cannot be read")
		expect(t, cs, "key_store", "fail", "cannot be read")
		// MESHY_BASE_URL_V2 has to point at the login's own site first,
		// which no command can say: the detail does, in place of the
		// generic login hint.
		if fix, ok := cs["key_store"]["fix"]; ok {
			t.Errorf("key_store fix %v, want none", fix)
		}
		expect(t, cs, "key_store", "fail", "Unlock the OS keychain and retry, or sign in again. With MESHY_BASE_URL_V2 pointing at the site this login came from, run: meshy auth login")
		if d := cs["key_store"]["detail"].(string); strings.Contains(d, auth.LoginHint) {
			t.Errorf("key_store detail keeps the generic hint: %q", d)
		}
	})
	t.Run("a China login, not the default profile, that does not open", func(t *testing.T) {
		e := newAuthEnv(t)
		os.MkdirAll(e["MESHY_CONFIG_DIR"], 0o700)
		body := `{"active_profile":"work","profiles":{"work":{"kind":"api_key","region":"cn","secret":"v1.file.AAAA"}}}`
		if err := os.WriteFile(filepath.Join(e["MESHY_CONFIG_DIR"], "credentials.v2.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		r, env := doctor(t, e)
		if r.code != 0 {
			t.Fatalf("exit %d\n%s", r.code, r.stdout)
		}
		cs := checks(t, env)
		expect(t, cs, "key_store", "fail", "cannot be read")
		if cs["key_store"]["fix"] != "meshy auth login --profile work --region cn" {
			t.Errorf("key_store fix %v", cs["key_store"]["fix"])
		}
	})
	t.Run("a plain-text login from before 0.8", func(t *testing.T) {
		e := newAuthEnv(t)
		os.MkdirAll(e["MESHY_CONFIG_DIR"], 0o700)
		legacy := `{"active_profile":"default","profiles":{"default":{"kind":"api_key","api_key":"msy_legacy_key"}}}`
		if err := os.WriteFile(filepath.Join(e["MESHY_CONFIG_DIR"], "credentials.json"), []byte(legacy), 0o600); err != nil {
			t.Fatal(err)
		}
		r, env := doctor(t, e, "--profile", "default")
		if r.code != 0 {
			t.Fatalf("exit %d\n%s", r.code, r.stdout)
		}
		cs := checks(t, env)
		expect(t, cs, "key_store", "warn", "in plain text, in the credentials file a release before 0.8 wrote")
		if cs["key_store"]["fix"] != "meshy auth login --region global" {
			t.Errorf("key_store fix %v", cs["key_store"]["fix"])
		}
		if strings.Contains(r.stdout+r.stderr, "msy_legacy_key") {
			t.Errorf("the API key is printed:\n%s%s", r.stdout, r.stderr)
		}
	})
	t.Run("a plain-text login whose name needs quoting", func(t *testing.T) {
		e := newAuthEnv(t)
		os.MkdirAll(e["MESHY_CONFIG_DIR"], 0o700)
		legacy := `{"active_profile":"my work","profiles":{"my work":{"kind":"api_key","api_key":"msy_legacy_key"}}}`
		if err := os.WriteFile(filepath.Join(e["MESHY_CONFIG_DIR"], "credentials.json"), []byte(legacy), 0o600); err != nil {
			t.Fatal(err)
		}
		r, env := doctor(t, e, "--profile", "my work")
		if r.code != 0 {
			t.Fatalf("exit %d\n%s", r.code, r.stdout)
		}
		cs := checks(t, env)
		// No command runs as it is; the detail says how to sign in again.
		expect(t, cs, "key_store", "warn", "with the profile name quoted for your shell")
		if fix, ok := cs["key_store"]["fix"]; ok {
			t.Errorf("key_store fix %v, want none", fix)
		}
	})
	t.Run("an active profile whose stored key is the placeholder", func(t *testing.T) {
		e := newAuthEnv(t)
		// A working default, then work, which SaveProfile makes the active
		// profile, as auth use does.
		if _, err := e.store(t).SaveProfile(t.Context(), "default", auth.Profile{Kind: auth.KindAPIKey, APIKey: "msy_working_default_key"}); err != nil {
			t.Fatal(err)
		}
		if _, err := e.store(t).SaveProfile(t.Context(), "work", auth.Profile{Kind: auth.KindAPIKey, APIKey: "YOUR_MESHY_API_KEY_HERE"}); err != nil {
			t.Fatal(err)
		}
		r, env := doctor(t, e)
		if r.code != 0 {
			t.Fatalf("exit %d\n%s", r.code, r.stdout)
		}
		cs := checks(t, env)
		expect(t, cs, "credential", "warn", "no credential")
		// A bare meshy auth login writes the default profile, not work.
		if fix, ok := cs["credential"]["fix"]; ok {
			t.Errorf("credential fix %v, want none", fix)
		}
	})
	t.Run("a configuration directory that is a file", func(t *testing.T) {
		e := newAuthEnv(t)
		os.WriteFile(e["MESHY_CONFIG_DIR"], nil, 0o600)
		r, env := doctor(t, e)
		if r.code != 0 {
			t.Fatalf("exit %d\n%s", r.code, r.stdout)
		}
		expect(t, checks(t, env), "config_dir", "fail", "is not a directory")
	})
	t.Run("a configuration directory that takes no file", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("permission bits stop neither Windows nor root")
		}
		e := newAuthEnv(t)
		os.MkdirAll(e["MESHY_CONFIG_DIR"], 0o555)
		t.Cleanup(func() { os.Chmod(e["MESHY_CONFIG_DIR"], 0o755) })
		r, env := doctor(t, e)
		if r.code != 0 {
			t.Fatalf("exit %d\n%s", r.code, r.stdout)
		}
		expect(t, checks(t, env), "config_dir", "fail", "is not writable")
	})
	t.Run("a configuration directory that cannot be created", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("permission bits stop neither Windows nor root")
		}
		e := newAuthEnv(t)
		ro := filepath.Join(t.TempDir(), "ro")
		os.Mkdir(ro, 0o555)
		t.Cleanup(func() { os.Chmod(ro, 0o755) })
		e["MESHY_CONFIG_DIR"] = filepath.Join(ro, "a", "meshy")
		r, env := doctor(t, e)
		if r.code != 0 {
			t.Fatalf("exit %d\n%s", r.code, r.stdout)
		}
		expect(t, checks(t, env), "config_dir", "fail", "meshy auth login cannot create it: "+ro+" is not writable")
	})
	t.Run("a configuration directory behind a broken symbolic link", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symbolic links need a privilege on Windows")
		}
		broken := filepath.Join(t.TempDir(), "broken")
		if err := os.Symlink(filepath.Join(filepath.Dir(broken), "gone"), broken); err != nil {
			t.Fatal(err)
		}
		for _, dir := range []string{broken, filepath.Join(broken, "a", "meshy")} {
			e := newAuthEnv(t)
			e["MESHY_CONFIG_DIR"] = dir
			r, env := doctor(t, e)
			if r.code != 0 {
				t.Fatalf("exit %d\n%s", r.code, r.stdout)
			}
			expect(t, checks(t, env), "config_dir", "fail", "meshy auth login cannot create it: "+broken+" is not writable")
		}
	})
	t.Run("a workspace that does not exist", func(t *testing.T) {
		e := newAuthEnv(t)
		r, env := doctor(t, e, "--workspace", filepath.Join(t.TempDir(), "nope"))
		if r.code != 0 {
			t.Fatalf("exit %d\n%s", r.code, r.stdout)
		}
		expect(t, checks(t, env), "workspace", "warn", "does not exist yet")
	})
	t.Run("an API base that is not a URL", func(t *testing.T) {
		e := newAuthEnv(t)
		e["MESHY_REGION"] = "mars"
		r, env := doctor(t, e)
		if r.code != 0 {
			t.Fatalf("exit %d\n%s", r.code, r.stdout)
		}
		cs := checks(t, env)
		expect(t, cs, "base_url", "fail", "")
		expect(t, cs, "credential", "skipped", "see base_url")
	})
}

// --check-api reads the balance as balance get does: a stored login due for
// a refresh is refreshed once, and the new tokens are stored.
func TestDoctorCheckAPIRefreshesALogin(t *testing.T) {
	e, srv := oauthEnv(t)
	dueLogin(t, e, srv)
	store := e.store(t)
	before, err := store.Secrets(t.Context(), e.profile(t, "default"))
	if err != nil {
		t.Fatal(err)
	}
	r, env := doctor(t, e, "--check-api")
	if r.code != 0 {
		t.Fatalf("exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	expect(t, checks(t, env), "api", "ok", "GET /v2/balance answered: 100 credits")
	if refreshes, _, _, _, calls := srv.Counts(); refreshes != 1 || calls != 1 {
		t.Errorf("%d refreshes, %d API calls; want 1, 1", refreshes, calls)
	}
	p := e.profile(t, "default")
	after, err := store.Secrets(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	if now := srv.Logins()[0]; after.AccessToken != now.AccessToken || after.RefreshToken != now.RefreshToken || after.AccessToken == before.AccessToken {
		t.Errorf("stored tokens are not the refreshed ones")
	}
	if p.ExpiresAt <= time.Now().UnixMilli()+10*time.Minute.Milliseconds() {
		t.Errorf("stored expiry %d is not the new one", p.ExpiresAt)
	}
}

// Without --check-api, a stored login due for a refresh is not refreshed:
// no request, and the credentials file is left as it was.
func TestDoctorDoesNotRefresh(t *testing.T) {
	e, srv := oauthEnv(t)
	dueLogin(t, e, srv)
	path := e.store(t).Path
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	r, env := doctor(t, e)
	if r.code != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
	cs := checks(t, env)
	expect(t, cs, "credential", "ok", `the stored login "default" (oauth) is in effect`)
	expect(t, cs, "key_store", "ok", "opens")
	if refreshes, _, _, _, calls := srv.Counts(); refreshes != 0 || calls != 0 {
		t.Errorf("%d refreshes, %d API calls; want none", refreshes, calls)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(after, before) {
		t.Errorf("the credentials file changed")
	}
}

// The balance read uses the login the report names, though another login
// becomes active while doctor runs.
func TestDoctorReadsWithTheLoginItReports(t *testing.T) {
	var a *api
	var e authEnv
	var sent []string
	a = newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/oauth-authorization-server":
			// Another terminal signs in meanwhile.
			if _, err := e.store(t).SaveProfile(r.Context(), "second", auth.Profile{Kind: auth.KindAPIKey, APIKey: "msy_second"}); err != nil {
				t.Error(err)
			}
			io.WriteString(w, `{"issuer":"`+a.srv.URL+`","token_endpoint":"`+a.srv.URL+`/t","device_authorization_endpoint":"`+a.srv.URL+`/d"}`)
		case "/openapi/v2/balance":
			sent = append(sent, r.Header.Get("Authorization"))
			io.WriteString(w, `{"balance":1}`)
		}
	})
	e = newAuthEnv(t)
	e["MESHY_BASE_URL_V2"] = a.srv.URL + "/openapi/v2"
	if _, err := e.store(t).SaveProfile(t.Context(), "first", auth.Profile{Kind: auth.KindAPIKey, APIKey: "msy_first"}); err != nil {
		t.Fatal(err)
	}
	r, env := doctor(t, e, "--check-api")
	if r.code != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
	expect(t, checks(t, env), "credential", "ok", `the stored login "first"`)
	if len(sent) != 1 || sent[0] != "Bearer msy_first" {
		t.Errorf("balance read with %v, want first's key", sent)
	}
}

// A fix is the login command the error itself carries, and nothing when it
// carries none.
func TestDoctorFixes(t *testing.T) {
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"a login error with no command": {&output.Error{Code: output.CodeAuth, Recovery: &output.Recovery{Action: "login"}}, ""},
		"the error's own command": {
			&output.Error{Code: output.CodeAuth, Recovery: &output.Recovery{Action: "login", Command: "meshy auth login --region global"}},
			"meshy auth login --region global",
		},
		"not a login error": {&output.Error{Code: output.CodeNetwork, Recovery: &output.Recovery{Action: "retry", Command: "meshy balance get"}}, ""},
	} {
		if got := loginFix(c.err); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// A login replaced under the same name while doctor runs fails the balance
// read, and the report names no login to run: one would overwrite the new
// login. Nor does it say to run doctor again before the account is
// checked, in the detail and the error alike.
func TestDoctorReplacedLoginHasNoFix(t *testing.T) {
	var a *api
	var e authEnv
	balance := 0
	a = newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/oauth-authorization-server":
			// Another terminal signs in again as the same profile.
			if _, err := e.store(t).SaveProfile(r.Context(), "first", auth.Profile{Kind: auth.KindAPIKey, APIKey: "msy_first_again"}); err != nil {
				t.Error(err)
			}
			io.WriteString(w, `{"issuer":"`+a.srv.URL+`","token_endpoint":"`+a.srv.URL+`/t","device_authorization_endpoint":"`+a.srv.URL+`/d"}`)
		case "/openapi/v2/balance":
			balance++
			io.WriteString(w, `{"balance":1}`)
		}
	})
	e = newAuthEnv(t)
	e["MESHY_BASE_URL_V2"] = a.srv.URL + "/openapi/v2"
	if _, err := e.store(t).SaveProfile(t.Context(), "first", auth.Profile{Kind: auth.KindAPIKey, APIKey: "msy_first"}); err != nil {
		t.Fatal(err)
	}
	r, env := doctor(t, e, "--check-api")
	if r.code != 3 || balance != 0 {
		t.Fatalf("exit %d after %d balance reads, want 3 after none\n%s", r.code, balance, r.stdout)
	}
	cs := checks(t, env)
	// An API key names no account: the account is for a person to check
	// before another run.
	check := "Another run may use another account or site: check which it would use (meshy auth status), and run the command again only if that is the account to use."
	expect(t, cs, "api", "fail", "was removed or replaced by another login while this command ran "+check)
	if fix, ok := cs["api"]["fix"]; ok {
		t.Errorf("api fix %v, want none", fix)
	}
	checkRecovery(t, r, env, recoveryOf{exit: 3, hint: check})
}

// A refresh whose result cannot be written back (here: a master key that
// does not decode, so nothing can be sealed) leaves a login to sign in
// again, which writes the same file. Nothing in the report says to sign in
// before what stopped that write is fixed, as the error, which has no
// recovery, does not: the key_store check of a plain-text login from before
// 0.8, which otherwise offers a login to move it, says to fix the write
// first and has no fix, and the oauth check of a site without a device
// login puts saving an API key after it too. A refresh that was written,
// though the pre-0.8 file could not be deleted after it, offers no login
// either (it would not delete that file): the error and the key_store check
// say the login is stored and the old file is deleted by hand. A request
// that fails otherwise leaves the report as it is.
func TestDoctorOffersNoLoginBeforeTheFileCanBeWritten(t *testing.T) {
	const (
		fileMark  = "<file>" // the encrypted credentials file, known once the directory is
		oldMark   = "<old>"  // the pre-0.8 file
		left      = "Delete " + oldMark + " by hand: it may still hold the login in plain text, and the CLI no longer reads it once " + fileMark + " exists. "
		moved     = `the stored login "work" is now in ` + fileMark + ", but the credentials file a release before 0.8 wrote could not be deleted (see api): delete it by hand, since it may still hold the login in plain text"
		plain     = `the stored login "work" is in plain text, in the credentials file a release before 0.8 wrote; `
		prodLogin = "Run: meshy auth login --profile work --region global  (or export MESHY_API_KEY)"
		siteLogin = "With MESHY_BASE_URL_V2 pointing at the site this login came from, run: meshy auth login --profile work  (or export MESHY_API_KEY)"
		fixFirst  = "First fix what kept " + fileMark + " from being written (see the error message), then sign in again. "
		heldBack  = plain + "first fix what kept " + fileMark + " from being written (see api), then sign in again to move it there, encrypted. "
	)
	work := func(access, refresh string, expiresAt int64) string {
		return fmt.Sprintf(`"work":{"kind":"oauth","access_token":%q,"refresh_token":%q,"user_id":"user-1","login_id":"login-1","expires_at":%d}`, access, refresh, expiresAt)
	}
	for name, c := range map[string]struct {
		production bool
		noDevice   bool // the site's metadata names no device endpoint
		// locked: the pre-0.8 file cannot be deleted, and the master key
		// is fine; otherwise the master key does not decode.
		locked bool
		// profiles are the pre-0.8 file's, work active.
		profiles  func(srv *oauthtest.Server) string
		exit      int
		hint      string // error.hint, checked when set
		message   string // in error.message, checked when set
		keyStore  string
		fix       string // key_store's
		oauth     string // oauth's detail, checked when set
		refreshes int
	}{
		"production: refreshed, but the new tokens cannot be stored": {
			production: true,
			profiles:   func(srv *oauthtest.Server) string { l := srv.Issue(); return work(l.AccessToken, l.RefreshToken, 1) },
			exit:       11, hint: fixFirst + prodLogin, keyStore: heldBack + prodLogin, refreshes: 1,
		},
		"another site: refreshed, but the new tokens cannot be stored": {
			profiles: func(srv *oauthtest.Server) string { l := srv.Issue(); return work(l.AccessToken, l.RefreshToken, 1) },
			exit:     11, hint: fixFirst + siteLogin, keyStore: heldBack + siteLogin, refreshes: 1,
		},
		"production: the refresh token is refused, and the mark cannot be stored": {
			production: true,
			// Another plain-text login is sealed when the file is written.
			profiles: func(srv *oauthtest.Server) string {
				return work(srv.Mint("at_unknown"), "rt_unknown", 1) + `,"other":{"kind":"api_key","api_key":"msy_other"}`
			},
			exit: 11, hint: fixFirst + prodLogin, keyStore: heldBack + prodLogin, refreshes: 1,
		},
		"another site without a device login: refreshed, but the new tokens cannot be stored": {
			noDevice: true,
			profiles: func(srv *oauthtest.Server) string { l := srv.Issue(); return work(l.AccessToken, l.RefreshToken, 1) },
			exit:     11, hint: fixFirst + siteLogin, keyStore: heldBack + siteLogin, refreshes: 1,
			oauth: "<issuer> offers no device login, so meshy auth login cannot sign in there. Use an API key instead: export MESHY_API_KEY; " +
				"saving one with meshy auth login --with-key comes after what kept the credentials file from being written is fixed (see api)",
		},
		"production: refreshed and stored, but the pre-0.8 file cannot be deleted": {
			production: true, locked: true,
			profiles: func(srv *oauthtest.Server) string { l := srv.Issue(); return work(l.AccessToken, l.RefreshToken, 1) },
			// The error still fails the run, once: the next one reads the
			// file that holds the login.
			exit:      11,
			hint:      strings.TrimSpace(left),
			message:   "the login stored as profile 'work' was refreshed and its new tokens stored in " + fileMark + ", but deleting " + oldMark,
			keyStore:  moved,
			refreshes: 1,
		},
		"another site: the refresh token is refused and the mark stored, but the pre-0.8 file cannot be deleted": {
			locked:   true,
			profiles: func(srv *oauthtest.Server) string { return work(srv.Mint("at_unknown"), "rt_unknown", 1) },
			exit:     11, hint: left + "Then sign in again. " + siteLogin, keyStore: moved, refreshes: 1,
			message: "the server refused the refresh token of the login stored as profile 'work' (invalid_grant); it is marked in " + fileMark +
				" as needing a new login, but deleting " + oldMark,
		},
		"production: the balance read fails otherwise": {
			production: true,
			profiles: func(srv *oauthtest.Server) string {
				return work(srv.Issue().AccessToken, "rt_unused", time.Now().Add(time.Hour).UnixMilli())
			},
			exit:     7,
			keyStore: plain + "sign in again to move it, encrypted, to " + fileMark,
			fix:      "meshy auth login --profile work --region global",
		},
	} {
		t.Run(name, func(t *testing.T) {
			if c.locked && runtime.GOOS != "darwin" {
				t.Skip("only macOS lets a user keep a file from being deleted in a directory they can write (chflags uchg)")
			}
			e, srv := oauthEnv(t)
			srv.Set(func(s *oauthtest.Server) { s.NoDevice = c.noDevice })
			legacy, file := "credentials.dev.json", "credentials.v2.dev.json"
			if c.production {
				delete(e, "MESHY_BASE_URL_V2")
				e["HTTPS_PROXY"] = "http://127.0.0.1:9" // the API answers nothing
				e["NO_PROXY"] = "127.0.0.1"             // the fake authorization server issued the login
				legacy, file = "credentials.json", "credentials.v2.json"
			}
			dir := e["MESHY_CONFIG_DIR"]
			file = filepath.Join(dir, file)
			os.MkdirAll(dir, 0o700)
			body := `{"active_profile":"work","profiles":{` + c.profiles(srv) + `}}`
			if err := os.WriteFile(filepath.Join(dir, legacy), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if c.locked {
				if out, err := osexec.Command("chflags", "uchg", filepath.Join(dir, legacy)).CombinedOutput(); err != nil {
					t.Fatalf("chflags: %v %s", err, out)
				}
				t.Cleanup(func() {
					if out, err := osexec.Command("chflags", "nouchg", filepath.Join(dir, legacy)).CombinedOutput(); err != nil {
						t.Errorf("chflags nouchg: %v %s", err, out)
					}
				})
			} else if err := os.WriteFile(filepath.Join(dir, "master.key"), []byte("not a key"), 0o600); err != nil {
				t.Fatal(err)
			}
			r, env := doctor(t, e, "--check-api")
			if r.code != c.exit {
				t.Fatalf("exit %d, want %d\n%s%s", r.code, c.exit, r.stdout, r.stderr)
			}
			cs := checks(t, env)
			if c.hint != "" {
				hint := strings.NewReplacer(fileMark, file, oldMark, filepath.Join(dir, legacy)).Replace(c.hint)
				checkRecovery(t, r, env, recoveryOf{exit: c.exit, hint: hint})
				expect(t, cs, "api", "fail", hint)
			}
			if want := strings.NewReplacer(fileMark, file, oldMark, filepath.Join(dir, legacy)).Replace(c.message); c.message != "" {
				if msg, _ := field(env, "error.message").(string); !strings.Contains(msg, want) {
					t.Errorf("error.message %q, want it to say %q", msg, want)
				}
			}
			ks := cs["key_store"]
			if want := strings.ReplaceAll(c.keyStore, fileMark, file); ks["status"] != "warn" || ks["detail"] != want {
				t.Errorf("key_store %v, want warn with %q", ks, want)
			}
			for id, check := range cs {
				if fix, ok := check["fix"]; ok && (id != "key_store" || fix != c.fix) {
					t.Errorf("%s fix %v", id, fix)
				}
			}
			if _, ok := ks["fix"]; c.fix != "" && !ok {
				t.Errorf("key_store has no fix, want %q", c.fix)
			}
			if want := strings.ReplaceAll(c.oauth, "<issuer>", srv.URL); c.oauth != "" && cs["oauth"]["detail"] != want {
				t.Errorf("oauth %v, want %q", cs["oauth"], want)
			}
			if refreshes, _, _, _, calls := srv.Counts(); refreshes != c.refreshes || calls != 0 {
				t.Errorf("%d refreshes, %d API calls; want %d, none", refreshes, calls, c.refreshes)
			}
			if c.keyStore == moved && c.production {
				// The next run reads the v2 file: the login opens, nothing is
				// refreshed again, and the request goes out (to the proxy,
				// which answers nothing).
				r, env := doctor(t, e, "--check-api")
				cs := checks(t, env)
				if r.code != output.ExitNetwork || cs["key_store"]["status"] != "ok" {
					t.Errorf("the next run: exit %d, key_store %v; want %d and ok", r.code, cs["key_store"], output.ExitNetwork)
				}
				if refreshes, _, _, _, _ := srv.Counts(); refreshes != c.refreshes {
					t.Errorf("the next run refreshed again: %d refreshes", refreshes)
				}
			}
		})
	}
}

// .env files in the working directory are named, never read.
// doctor names the agent API requests to Meshy carry and the variable that
// decided it, never a value (D-107).
func TestDoctorNamesTheAgent(t *testing.T) {
	cases := []struct {
		name   string
		env    map[string]string
		status string
		detail string
		agent  map[string]any
	}{
		{"none", nil, "ok", "no AI agent detected; requests name none", nil},
		{"cursor", map[string]string{"CURSOR_AGENT": "1"}, "ok", `API requests to Meshy name the agent "cursor" (from CURSOR_AGENT)`,
			map[string]any{"id": "cursor", "surface": "", "via": "CURSOR_AGENT"}},
		{"claude desktop", map[string]string{"AI_AGENT": "claude-code_2-1-317_agent", "CLAUDE_CODE_ENTRYPOINT": "claude-desktop"}, "ok",
			`API requests to Meshy name the agent "claude-code/desktop" (from AI_AGENT)`, map[string]any{"id": "claude-code", "surface": "desktop", "via": "AI_AGENT"}},
		{"off", map[string]string{"CURSOR_AGENT": "1", "MESHY_CLI_AGENT": "none"}, "ok", "agent detection is off (MESHY_CLI_AGENT=none)", nil},
		{"invalid", map[string]string{"CURSOR_AGENT": "1", "MESHY_CLI_AGENT": "not valid!"}, "warn",
			`MESHY_CLI_AGENT is ignored: use lowercase letters, digits, '.' and '-', starting with a letter or digit (at most 32), optionally '/<surface>' of the same (at most 16), or 'none'; API requests to Meshy name the agent "cursor" (from CURSOR_AGENT)`,
			map[string]any{"id": "cursor", "surface": "", "via": "CURSOR_AGENT"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newAuthEnv(t)
			for k, v := range c.env {
				e[k] = v
			}
			r, env := doctor(t, e)
			if r.code != 0 {
				t.Fatalf("exit %d\n%s", r.code, r.stdout)
			}
			cs := checks(t, env)
			if cs["agent"]["status"] != c.status || cs["agent"]["detail"] != c.detail {
				t.Errorf("agent check %v, want %s %q", cs["agent"], c.status, c.detail)
			}
			got, ok := result(env)["agent"]
			if !ok || (c.agent == nil && got != nil) || (c.agent != nil && !reflect.DeepEqual(got, c.agent)) {
				t.Errorf("agent %v (present %v), want %v", got, ok, c.agent)
			}
			if strings.Contains(r.stdout+r.stderr, "not valid!") {
				t.Errorf("the ignored value is printed:\n%s", r.stdout)
			}
		})
	}
}

// --debug names the agent API requests to Meshy add to the User-Agent it
// logs.
func TestDebugNamesTheAPIAgent(t *testing.T) {
	e := newAuthEnv(t)
	e["CURSOR_AGENT"] = "1"
	e["MESHY_CLI_CLIENT"] = "meshy-dcc/0.2.2"
	r := runEnv(t, e, "doctor", "--debug", "--format", "json")
	if !strings.Contains(r.stderr, "api_agent=cursor") || !strings.Contains(r.stderr, ") meshy-dcc/0.2.2") {
		t.Errorf("--debug: %q", r.stderr)
	}
}

func TestDoctorNamesEnvFiles(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	os.WriteFile(filepath.Join(dir, ".env"), []byte("MESHY_API_KEY=msy_in_dotenv\n"), 0o600)
	r, env := doctor(t, newAuthEnv(t))
	if r.code != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
	cs := checks(t, env)
	expect(t, cs, "cwd_env_files", "ok", ".env in ")
	expect(t, cs, "credential", "warn", "no credential")
	if strings.Contains(r.stdout+r.stderr, "msy_in_dotenv") {
		t.Errorf("the .env's key is printed:\n%s", r.stdout)
	}
}

// A balance read that is tried again before it is answered passes, with
// the retry's warning.
func TestDoctorKeepsTheReadsWarnings(t *testing.T) {
	var a *api
	tries := 0
	a = newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/oauth-authorization-server":
			io.WriteString(w, `{"issuer":"`+a.srv.URL+`","token_endpoint":"`+a.srv.URL+`/openapi/oauth/token","device_authorization_endpoint":"`+a.srv.URL+`/openapi/oauth/device_authorization"}`)
		case "/openapi/v2/balance":
			if tries++; tries == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			io.WriteString(w, `{"balance":7}`)
		default:
			t.Errorf("request %s %s", r.Method, r.URL)
		}
	})
	r, env := doctor(t, a.env(t), "--check-api")
	if r.code != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
	expect(t, checks(t, env), "api", "ok", "7 credits")
	if !strings.Contains(r.stdout, `"request_retried"`) {
		t.Errorf("no request_retried warning\n%s", r.stdout)
	}
}

// base_url says what chose the API base.
func TestDoctorNamesWhatChoseTheAPIBase(t *testing.T) {
	cn := auth.RegionBaseURL(auth.RegionCN)
	for name, c := range map[string]struct {
		env     map[string]string
		profile string // a stored login's JSON
		want    string
	}{
		"nothing":           {nil, "", auth.RegionBaseURL(auth.RegionGlobal) + " (the default)"},
		"MESHY_REGION":      {map[string]string{"MESHY_REGION": "cn"}, "", cn + " (from MESHY_REGION)"},
		"a China login":     {nil, `{"kind":"oauth","region":"cn","needs_login_at":1}`, cn + " (the region of the stored login in use)"},
		"MESHY_BASE_URL_V2": {map[string]string{"MESHY_BASE_URL_V2": "http://127.0.0.1:9/openapi/v2"}, "", "http://127.0.0.1:9/openapi/v2 (from MESHY_BASE_URL_V2)"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newAuthEnv(t)
			for k, v := range c.env {
				e[k] = v
			}
			if c.profile != "" {
				os.MkdirAll(e["MESHY_CONFIG_DIR"], 0o700)
				body := `{"active_profile":"default","profiles":{"default":` + c.profile + `}}`
				if err := os.WriteFile(filepath.Join(e["MESHY_CONFIG_DIR"], "credentials.v2.json"), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			r, env := doctor(t, e)
			if r.code != 0 {
				t.Fatalf("exit %d\n%s", r.code, r.stdout)
			}
			expect(t, checks(t, env), "base_url", "ok", c.want)
		})
	}
}

// --save-json saves the report the run returns, also when --check-api
// fails, never over an existing file and never outside --workspace.
func TestDoctorSavesTheReport(t *testing.T) {
	e, _ := oauthEnv(t)
	ws, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	saved := filepath.Join(ws, "runs", "doctor.json") // runs/ does not exist yet
	r, env := doctor(t, e, "--save-json", saved, "--workspace", ws)
	if r.code != 0 || field(env, "result.saved_json.path") != saved {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
	b, err := os.ReadFile(saved)
	if err != nil {
		t.Fatal(err)
	}
	var file map[string]any
	if err := json.Unmarshal(b, &file); err != nil || !strings.HasPrefix(string(b), "{\n  \"cli\": ") {
		t.Fatalf("saved %q: %v", b, err)
	}
	if !reflect.DeepEqual(file["checks"], result(env)["checks"]) || field(env, "result.saved_json.bytes") != float64(len(b)) {
		t.Errorf("saved %s\nreport %s", b, r.stdout)
	}

	// Never over an existing file: the save is the error, the report its result.
	r, env = doctor(t, e, "--save-json", saved)
	if r.code != 11 || field(env, "error.code") != "local_io" || field(env, "error.recovery.action") != "choose_path" {
		t.Errorf("existing file: exit %d\n%s", r.code, r.stdout)
	}
	checks(t, env)
	if again, _ := os.ReadFile(saved); string(again) != string(b) {
		t.Errorf("the existing file changed:\n%s", again)
	}

	// Never outside --workspace.
	outside := filepath.Join(t.TempDir(), "doctor.json")
	if r, _ := doctor(t, e, "--save-json", outside, "--workspace", ws); r.code != 11 {
		t.Errorf("outside the workspace: exit %d\n%s", r.code, r.stdout)
	}
	if _, err := os.Stat(outside); !os.IsNotExist(err) {
		t.Errorf("a file was written outside the workspace: %v", err)
	}

	// A --check-api run that fails is saved too, and keeps its own code.
	failed := filepath.Join(ws, "failed.json")
	r, env = doctor(t, e, "--check-api", "--api-key-file", filepath.Join(t.TempDir(), "gone.env"), "--save-json", failed)
	if r.code != 2 || field(env, "error.code") != "usage" || field(env, "result.saved_json.path") != failed {
		t.Errorf("failed --check-api: exit %d\n%s", r.code, r.stdout)
	}
	if b, err := os.ReadFile(failed); err != nil || !strings.Contains(string(b), `"api_ready": false`) {
		t.Errorf("saved %q: %v", b, err)
	}
}

// Without --debug, a command that names no agent reads none of the agents'
// variables: the debug line's detection runs only with --debug.
func TestNoDebugReadsNoAgentVariable(t *testing.T) {
	e := newAuthEnv(t)
	e["MESHY_CATALOG"] = "embedded"
	var mu sync.Mutex
	read := map[string]bool{}
	var out, errOut bytes.Buffer
	code := Execute(t.Context(), Options{
		Args:   []string{"catalog", "status", "--format", "json"},
		Stdout: &out,
		Stderr: &errOut,
		Getenv: func(k string) string {
			mu.Lock()
			read[k] = true
			mu.Unlock()
			return e[k]
		},
	})
	if code != 0 {
		t.Fatalf("exit %d: %s %s", code, out.String(), errOut.String())
	}
	for _, k := range []string{"CURSOR_AGENT", "MESHY_CLI_AGENT", "AI_AGENT"} {
		if read[k] {
			t.Errorf("read %s without --debug", k)
		}
	}
}
