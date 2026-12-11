package cmd

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/version"
)

const noticeLine = "meshy-cli 1.2.0 available (current 1.0.0), run: npm install -g meshy-cli@latest"

// noticeEnv is a run launched by the npm launcher of meshy-cli 1.0.0, whose
// update cache already knows of 1.2.0; checked is how long ago it asked.
func noticeEnv(t *testing.T, checked time.Duration) map[string]string {
	t.Helper()
	saved := version.Version
	version.Version = "1.0.0"
	t.Cleanup(func() { version.Version = saved })
	dir := t.TempDir()
	body := fmt.Sprintf(`{"latest_version":"1.2.0","checked_at":%d}`, time.Now().Add(-checked).UnixMilli())
	if err := os.WriteFile(filepath.Join(dir, "update-state-meshy-cli.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		"MESHY_CONFIG_DIR":      dir,
		"MESHY_KEYRING":         "file",
		"MESHY_KEYRING_SERVICE": "meshy-cli-test-cmd",
		"MESHY_CLI_NPM_PACKAGE": "meshy-cli",
	}
}

// noticeRun runs the CLI at a terminal, but for the stream named by piped
// ("stdin", "stdout" or "stderr"), and returns the packages it started a
// refresh for.
func noticeRun(t *testing.T, env map[string]string, piped string, args ...string) (run, []string) {
	t.Helper()
	var started []string
	saved := startRefresh
	startRefresh = func(pkg string) error { started = append(started, pkg); return nil }
	defer func() { startRefresh = saved }()
	var out, errOut bytes.Buffer
	code := Execute(t.Context(), Options{
		Args: args, Stdout: &out, Stderr: &errOut, Getenv: func(k string) string { return env[k] },
		StdinIsTerminal: piped != "stdin", StdoutIsTerminal: piped != "stdout", StderrIsTerminal: piped != "stderr",
	})
	return run{code, out.String(), errOut.String()}, started
}

func TestUpdateNotice(t *testing.T) {
	fresh, stale := time.Hour, 25*time.Hour
	for name, c := range map[string]struct {
		checked time.Duration
		env     map[string]string // added to noticeEnv's
		piped   string            // the stream that is not a terminal
		args    []string
		notice  bool // the line is printed
		refresh bool // a refresh starts
	}{
		// balance get fails here (no credential); it still ran.
		"a command, the cache fresh":         {checked: fresh, args: []string{"balance", "get"}, notice: true},
		"a command, the cache stale":         {checked: stale, args: []string{"balance", "get"}, notice: true, refresh: true},
		"stdin piped":                        {checked: stale, piped: "stdin", args: []string{"balance", "get"}},
		"stdout piped":                       {checked: stale, piped: "stdout", args: []string{"balance", "get"}},
		"stderr piped":                       {checked: stale, piped: "stderr", args: []string{"balance", "get"}},
		"schema":                             {checked: stale, args: []string{"schema"}, notice: true},
		"operations resolve":                 {checked: stale, args: []string{"operations", "resolve", "op_x", "--not-created"}, notice: true},
		"auth login --with-key":              {checked: stale, args: []string{"auth", "login", "--with-key", "msy_test_key"}, notice: true},
		"auth status":                        {checked: stale, args: []string{"auth", "status"}, notice: true},
		"view":                               {checked: stale, args: []string{"view", "missing.glb"}, notice: true},
		"skills list":                        {checked: stale, args: []string{"skills", "list"}, notice: true},
		"skills read":                        {checked: stale, args: []string{"skills", "read", "meshy-cli"}, notice: true},
		"--dry-run":                          {checked: stale, args: []string{"balance", "get", "--dry-run"}, notice: true},
		"--dry-run=false":                    {checked: stale, args: []string{"balance", "get", "--dry-run=false"}, notice: true, refresh: true},
		"an unknown flag":                    {checked: stale, args: []string{"balance", "get", "--nope"}, notice: true},
		"--no-update-check":                  {checked: stale, args: []string{"balance", "get", "--no-update-check"}},
		"--no-update-check=true":             {checked: stale, args: []string{"balance", "get", "--no-update-check=true"}},
		"--no-update-check after a bad flag": {checked: stale, args: []string{"balance", "get", "--nope", "--no-update-check"}},
		"=true after a bad flag":             {checked: stale, args: []string{"balance", "get", "--nope", "--no-update-check=true"}},
		"=false after a bad flag":            {checked: stale, args: []string{"balance", "get", "--nope", "--no-update-check=false"}, notice: true},
		"=true, then =false":                 {checked: stale, args: []string{"balance", "get", "--no-update-check=true", "--no-update-check=false"}, notice: true, refresh: true},
		"after --":                           {checked: stale, args: []string{"balance", "get", "--nope", "--", "--no-update-check"}, notice: true},
		"MESHY_CLI_NO_UPDATE_NOTIFIER":       {checked: stale, env: map[string]string{"MESHY_CLI_NO_UPDATE_NOTIFIER": "1"}, args: []string{"balance", "get"}},
		"CI":                                 {checked: stale, env: map[string]string{"CI": "true"}, args: []string{"balance", "get"}},
		"not run by the npm launcher":        {checked: stale, env: map[string]string{"MESHY_CLI_NPM_PACKAGE": ""}, args: []string{"balance", "get"}},
		"--help":                             {checked: stale, args: []string{"balance", "get", "--help"}},
		"--version":                          {checked: stale, args: []string{"--version"}},
		"no command":                         {checked: stale, args: nil},
	} {
		t.Run(name, func(t *testing.T) {
			env := noticeEnv(t, c.checked)
			for k, v := range c.env {
				env[k] = v
			}
			r, started := noticeRun(t, env, c.piped, c.args...)
			if got := strings.Contains(r.stderr, noticeLine+"\n"); got != c.notice {
				t.Errorf("notice printed %v, want %v; stderr:\n%s", got, c.notice, r.stderr)
			}
			if strings.Contains(r.stdout, "available") {
				t.Errorf("the notice is on stdout:\n%s", r.stdout)
			}
			var want []string
			if c.refresh {
				want = []string{"meshy-cli"}
			}
			if !slices.Equal(started, want) {
				t.Errorf("refresh started for %v, want %v", started, want)
			}
		})
	}
}

// The refresh child asks the registry, caches the answer, and prints
// nothing.
func TestUpdateRefreshCommand(t *testing.T) {
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Path)
		io.WriteString(w, `{"version":"1.3.0"}`)
	}))
	defer srv.Close()
	env := noticeEnv(t, 25*time.Hour)
	env["MESHY_CLI_UPDATE_REGISTRY_URL"] = srv.URL
	r, started := noticeRun(t, env, "", "__refresh-update-cache", "meshy-cli")
	if r.code != 0 || r.stdout != "" || r.stderr != "" || len(started) != 0 {
		t.Fatalf("exit %d, stdout %q, stderr %q, started %v", r.code, r.stdout, r.stderr, started)
	}
	if len(asked) != 1 || asked[0] != "/meshy-cli/latest" {
		t.Errorf("asked %v", asked)
	}
	b, _ := os.ReadFile(filepath.Join(env["MESHY_CONFIG_DIR"], "update-state-meshy-cli.json"))
	if !strings.Contains(string(b), `"latest_version":"1.3.0"`) {
		t.Errorf("cache %s", b)
	}
	// The next run at a terminal says so, and starts no refresh.
	r, started = noticeRun(t, env, "", "schema")
	if !strings.Contains(r.stderr, "meshy-cli 1.3.0 available (current 1.0.0)") || len(started) != 0 {
		t.Errorf("stderr %q, started %v", r.stderr, started)
	}
}
