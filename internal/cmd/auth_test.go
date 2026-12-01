package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// authEnv is the environment of the auth commands in one test: a
// configuration directory of its own and the file key, never this machine's
// key store or its real credentials.
type authEnv map[string]string

func newAuthEnv(t *testing.T) authEnv {
	t.Helper()
	return authEnv{
		"MESHY_CONFIG_DIR":      filepath.Join(t.TempDir(), "meshy"),
		"MESHY_KEYRING":         "file",
		"MESHY_KEYRING_SERVICE": "meshy-cli-test-cmd",
	}
}

func (e authEnv) run(t *testing.T, args ...string) (run, map[string]any) {
	t.Helper()
	var out, errOut bytes.Buffer
	// Execute, the entry point main calls, so the commands are the ones it
	// registers.
	code := Execute(t.Context(), Options{
		Args:   append(args, "--format", "json"),
		Stdout: &out,
		Stderr: &errOut,
		Getenv: func(k string) string { return e[k] },
	})
	r := run{code, out.String(), errOut.String()}
	return r, r.envelope(t)
}

func result(env map[string]any) map[string]any {
	m, _ := env["result"].(map[string]any)
	return m
}

func errorCode(env map[string]any) string {
	m, _ := env["error"].(map[string]any)
	code, _ := m["code"].(string)
	return code
}

func TestAuthStatusWithoutCredentials(t *testing.T) {
	e := newAuthEnv(t)
	r, env := e.run(t, "auth", "status")
	if r.code != output.ExitAuth || errorCode(env) != "auth" || env["command"] != "auth.status" {
		t.Fatalf("exit %d, envelope %v", r.code, env)
	}
	res := result(env)
	if res["authenticated"] != false || res["credentials_file"] != filepath.Join(e["MESHY_CONFIG_DIR"], "credentials.v2.json") || res["active_profile"] != nil {
		t.Errorf("result = %v", res)
	}
}

func TestAuthLoginStatusLogout(t *testing.T) {
	e := newAuthEnv(t)
	file := filepath.Join(e["MESHY_CONFIG_DIR"], "credentials.v2.json")

	r, env := e.run(t, "auth", "login", "--with-key", " msy_cmd_test_key_00000000 ")
	if r.code != 0 {
		t.Fatalf("login: exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	if res := result(env); res["status"] != "logged_in" || res["profile"] != "default" || res["credential"] != "msy_cmd_…0000" || res["credentials_file"] != file {
		t.Errorf("login result = %v", res)
	}
	if raw, _ := os.ReadFile(file); strings.Contains(string(raw), "msy_cmd_test_key") {
		t.Errorf("the key is stored in the clear:\n%s", raw)
	}

	_, env = e.run(t, "auth", "login", "--with-key", "msy_cmd_other_key_0000000", "--profile", "other")
	if res := result(env); res["profile"] != "other" || res["active_profile"] != "other" {
		t.Errorf("login --profile other = %v", res)
	}

	// Without --show-token the credential itself is never printed.
	r, env = e.run(t, "auth", "status", "--profile", "default")
	if _, ok := result(env)["token"]; r.code != 0 || ok || strings.Contains(r.stdout, "msy_cmd_test_key_00000000") {
		t.Errorf("status without --show-token printed the credential: exit %d\n%s", r.code, r.stdout)
	}

	r, env = e.run(t, "auth", "status", "--profile", "default", "--show-token")
	res := result(env)
	if r.code != 0 || res["source"] != "file" || res["kind"] != "api_key" || res["profile"] != "default" ||
		res["token"] != "msy_cmd_test_key_00000000" || res["active_profile"] != "other" || res["base_url"] != "https://api.meshy.ai/openapi/v2" {
		t.Errorf("status --profile default: exit %d, result %v", r.code, res)
	}
	if res["subject"] != nil {
		t.Errorf("an API key's subject = %v, want null", res["subject"])
	}

	r, env = e.run(t, "auth", "logout")
	if res := result(env); r.code != 0 || res["status"] != "removed" || res["profile"] != "other" || res["active_profile"] != "default" {
		t.Errorf("logout: exit %d, result %v", r.code, res)
	}
	_, env = e.run(t, "auth", "logout", "--profile", "other")
	if res := result(env); res["status"] != "nothing_to_remove" {
		t.Errorf("second logout of other = %v", res)
	}
	_, env = e.run(t, "auth", "logout", "--all")
	if res := result(env); res["status"] != "deleted" {
		t.Errorf("logout --all = %v", res)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Errorf("%s survived logout --all", file)
	}
}

func TestAuthStatusSources(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "keys.env")
	if err := os.WriteFile(keyFile, []byte("MESHY_API_KEY=msy_from_key_file_000000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := map[string]struct {
		env    map[string]string
		args   []string
		source string
	}{
		"MESHY_API_KEY":  {env: map[string]string{"MESHY_API_KEY": "msy_from_env_0000000000"}, source: "env"},
		"--api-key-file": {args: []string{"--api-key-file", keyFile}, source: "env-file"},
		"a host app":     {env: map[string]string{"DSH_MESHY_CREDENTIAL": "msy_from_host_000000000"}, source: "host"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e := newAuthEnv(t)
			for k, v := range c.env {
				e[k] = v
			}
			r, env := e.run(t, append([]string{"auth", "status"}, c.args...)...)
			if res := result(env); r.code != 0 || res["source"] != c.source || res["profile"] != nil {
				t.Errorf("exit %d, result %v; want source %s", r.code, res, c.source)
			}
		})
	}
}

func TestAuthLoginRegion(t *testing.T) {
	e := newAuthEnv(t)
	if r, _ := e.run(t, "auth", "login", "--with-key", "msy_cn_key_0000000000000", "--region", "cn"); r.code != 0 {
		t.Fatalf("login --region cn: exit %d\n%s", r.code, r.stderr)
	}
	// Later commands default to the China site.
	_, env := e.run(t, "auth", "status")
	if res := result(env); res["base_url"] != "https://api.meshy.cn/openapi/v2" {
		t.Errorf("status after login --region cn: base_url %v", res["base_url"])
	}
	// A login to another profile without --region keeps the active
	// profile's site, as in 0.8.
	if r, _ := e.run(t, "auth", "login", "--with-key", "msy_cn_second_key_00000000", "--profile", "second"); r.code != 0 {
		t.Fatalf("login --profile second: exit %d\n%s", r.code, r.stderr)
	}
	_, env = e.run(t, "auth", "status", "--profile", "second")
	if res := result(env); res["base_url"] != "https://api.meshy.cn/openapi/v2" {
		t.Errorf("status --profile second: base_url %v, want the China site", res["base_url"])
	}
}

// --profile with MESHY_API_KEY set is refused rather than ignored.
func TestAuthStatusRefusesAnOverriddenProfile(t *testing.T) {
	e := newAuthEnv(t)
	if r, _ := e.run(t, "auth", "login", "--with-key", "msy_stored_key_0000000000", "--profile", "work"); r.code != 0 {
		t.Fatalf("login: exit %d\n%s", r.code, r.stderr)
	}
	e["MESHY_API_KEY"] = "msy_from_env_0000000000"
	r, env := e.run(t, "auth", "status", "--profile", "work")
	if r.code != output.ExitUsage || errorCode(env) != "usage" || !strings.Contains(r.stderr, "MESHY_API_KEY is set") {
		t.Errorf("exit %d, envelope %v\n%s", r.code, env, r.stderr)
	}
}

func TestAuthLoginUsageErrors(t *testing.T) {
	cases := map[string][]string{
		"no --with-key":     {"auth", "login"},
		"an empty key":      {"auth", "login", "--with-key", "  "},
		"an unknown region": {"auth", "login", "--with-key", "msy_x", "--region", "eu"},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			e := newAuthEnv(t)
			r, env := e.run(t, args...)
			if r.code != output.ExitUsage || errorCode(env) != "usage" {
				t.Errorf("exit %d, envelope %v; want usage", r.code, env)
			}
			if _, err := os.Stat(e["MESHY_CONFIG_DIR"]); !os.IsNotExist(err) {
				t.Error("a refused login wrote to the configuration directory")
			}
		})
	}
}

// An override that is not an http(s) URL is refused before any credentials
// file is chosen: falling back to the default base would act on the
// production login.
func TestAuthRefusesAnInvalidBaseURL(t *testing.T) {
	for _, bad := range []string{"/", "//api.meshy.ai/openapi/v2", "api.meshy.ai/openapi/v2", "ftp://api.meshy.ai",
		"https://user:fake-secret-pw@api.meshy.ai/openapi/v2", "https://api.meshy.ai/openapi/v2?token=fake-secret-token"} {
		t.Run(bad, func(t *testing.T) {
			e := newAuthEnv(t)
			if r, _ := e.run(t, "auth", "login", "--with-key", "msy_prod_key_00000000000"); r.code != 0 {
				t.Fatalf("login: exit %d\n%s", r.code, r.stderr)
			}
			prod := filepath.Join(e["MESHY_CONFIG_DIR"], "credentials.v2.json")
			e["MESHY_BASE_URL_V2"] = bad
			for _, args := range [][]string{{"auth", "logout", "--all"}, {"auth", "logout"}, {"auth", "status"}, {"auth", "login", "--with-key", "msy_other_key_0000000000"}} {
				r, env := e.run(t, args...)
				if r.code != output.ExitUsage || errorCode(env) != "usage" {
					t.Errorf("%v: exit %d, envelope %v; want usage", args, r.code, env)
				}
				// The refused value may hold a secret: it is never echoed.
				if strings.Contains(r.stdout+r.stderr, "fake-secret") {
					t.Errorf("%v echoed the refused value:\n%s%s", args, r.stdout, r.stderr)
				}
			}
			delete(e, "MESHY_BASE_URL_V2")
			if _, err := os.Stat(prod); err != nil {
				t.Fatalf("the production file is gone: %v", err)
			}
			if _, env := e.run(t, "auth", "status", "--show-token"); result(env)["token"] != "msy_prod_key_00000000000" {
				t.Errorf("the production login changed: %v", result(env))
			}
		})
	}
}

// A login on the China host keeps its region with the default port spelled
// out, as 0.8 compares origins.
func TestAuthLoginOnTheChinaHostWithItsDefaultPort(t *testing.T) {
	e := newAuthEnv(t)
	e["MESHY_BASE_URL_V2"] = "https://api.meshy.cn:443/openapi/v2"
	if r, _ := e.run(t, "auth", "login", "--with-key", "msy_cn_port_key_000000000"); r.code != 0 {
		t.Fatalf("login: exit %d\n%s", r.code, r.stderr)
	}
	delete(e, "MESHY_BASE_URL_V2")
	if _, env := e.run(t, "auth", "status"); result(env)["base_url"] != "https://api.meshy.cn/openapi/v2" {
		t.Errorf("status after the login: base_url %v, want the China site", result(env)["base_url"])
	}
}
