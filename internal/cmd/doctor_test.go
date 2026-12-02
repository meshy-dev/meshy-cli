package cmd

import (
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/auth"
	"github.com/meshy-dev/meshy-cli/internal/auth/oauthtest"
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
	if len(out) != 9 {
		t.Fatalf("checks %v, want the nine", list)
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
	expect(t, cs, "config_dir", "ok", "does not exist yet")
	expect(t, cs, "base_url", "ok", a.srv.URL+"/openapi/v2 (from MESHY_BASE_URL_V2)")
	expect(t, cs, "credential", "warn", "no credential")
	expect(t, cs, "key_store", "skipped", "no stored login")
	expect(t, cs, "workspace", "skipped", "--workspace not given")
	expect(t, cs, "oauth", "skipped", "--check-api")
	expect(t, cs, "api", "skipped", "--check-api")
	if cs["credential"]["fix"] != "meshy auth login" {
		t.Errorf("credential fix %v", cs["credential"]["fix"])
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
	expect(t, cs, "oauth", "ok", "meshy auth login can sign in at "+srv.URL)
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
			apiKey: true, code: 3, errCode: "auth", login_ready: true, oauth: "ok", api: "fail", part: "can sign in",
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
			r, env := doctor(t, e, "--check-api")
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
			if c.api == "fail" && c.errCode == "auth" && cs["api"]["fix"] != "meshy auth login" {
				t.Errorf("api fix %v", cs["api"]["fix"])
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
		if cs["key_store"]["fix"] != "meshy auth login" {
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
		expect(t, cs, "key_store", "warn", "in plain text, in the credentials.json a release before 0.8 wrote")
		if cs["key_store"]["fix"] != "meshy auth login --profile default" {
			t.Errorf("key_store fix %v", cs["key_store"]["fix"])
		}
		if strings.Contains(r.stdout+r.stderr, "msy_legacy_key") {
			t.Errorf("the API key is printed:\n%s%s", r.stdout, r.stderr)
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

// .env files in the working directory are named, never read.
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
