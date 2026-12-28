package cmd

import (
	"bytes"
	"cmp"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	osexec "os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/auth"
)

// A command printed with a base MESHY_BASE_URL_V2 chose runs as printed in
// cmd and in PowerShell without that variable, and reads the task at the
// same path: the brackets of an IPv6 host and escapes go bare, a path with
// & ' and , in double quotes, and no quote reaches the CLI. A base cmd
// cannot be given as it is (%CD%, “ ”) runs in PowerShell, and in cmd fails
// before it reads anything.
func TestAPrintedBaseRunsInCmdAndPowerShell(t *testing.T) {
	l, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatalf("no IPv6 loopback on the CI runner, so this would pass unseen: %v", err)
		}
		t.Skipf("no IPv6 loopback: %v", err)
	}
	var mu sync.Mutex
	var reads []string
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reads = append(reads, r.RequestURI)
		n := len(reads)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			io.WriteString(w, task("IN_PROGRESS", 40, ""))
			return
		}
		io.WriteString(w, task("SUCCEEDED", 100, ""))
	}))
	srv.Listener = l
	srv.Start()
	t.Cleanup(srv.Close)
	readsSince := func(n int) []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), reads[n:]...)
	}

	for name, c := range map[string]struct {
		path, open, close string
		powerShellOnly    bool
	}{
		"an IPv6 host":                {"/openapi/v2", "", "", false},
		"escapes":                     {"/proxy/QA%20team%2C1/openapi/v2", "", "", false},
		"a path cmd would divide":     {"/proxy/R&D's,1/openapi/v2", `"`, `"`, false},
		"an escape cmd reads as %CD%": {"/proxy/%CD%81/openapi/v2", "'", "'", true},
		"typographic quotes":          {"/proxy/\u201cteam\u201d/openapi/v2", "'", "'", true},
	} {
		t.Run(name, func(t *testing.T) {
			mu.Lock()
			reads = nil
			mu.Unlock()
			base := srv.URL + c.path
			e := newAuthEnv(t)
			e["MESHY_API_KEY"] = "msy_test_key"
			e["MESHY_BASE_URL_V2"] = base
			_, env := e.run(t, "tasks", "wait", taskID, "--timeout", "0")
			printed, _ := field(env, "result.next.wait").(string)
			if want := "meshy tasks wait " + taskID + " --base-url-v2 " + c.open + base + c.close; printed != want {
				t.Fatalf("result.next.wait = %q, want %q", printed, want)
			}
			first := readsSince(0)
			if len(first) != 1 {
				t.Fatalf("the run read %q, want one read", first)
			}

			// The test binary stands in for meshy (TestMain runs the CLI).
			bin, args := os.Args[0], strings.TrimPrefix(printed, "meshy ")+" --format json"
			var childEnv []string
			for _, kv := range os.Environ() {
				if k := strings.ToUpper(kv); !strings.HasPrefix(k, "MESHY_") && !strings.HasPrefix(k, "DSH_") {
					childEnv = append(childEnv, kv)
				}
			}
			for k, v := range e {
				if k != "MESHY_BASE_URL_V2" {
					childEnv = append(childEnv, k+"="+v)
				}
			}
			childEnv = append(childEnv, testAsCLI+"=cli")

			comspec := cmp.Or(os.Getenv("ComSpec"), "cmd.exe")
			inCmd := osexec.Command(comspec)
			// As typed at a cmd prompt: /s takes the outer quotes off the rest.
			inCmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `"` + comspec + `" /d /s /c ""` + bin + `" ` + args + `"`}
			inPowerShell := osexec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", "& '"+bin+"' "+args)
			for shell, cmd := range map[string]*osexec.Cmd{"cmd": inCmd, "PowerShell": inPowerShell} {
				before := len(readsSince(0))
				cmd.Env = childEnv
				out, err := cmd.CombinedOutput()
				got := readsSince(before)
				if shell == "cmd" && c.powerShellOnly {
					if err == nil || len(got) != 0 {
						t.Errorf("cmd: %v, read %q, want a failure and no read\n%s", err, got, out)
					}
				} else if err != nil || !strings.Contains(string(out), `"SUCCEEDED"`) || len(got) != 1 || got[0] != first[0] {
					t.Errorf("%s: %v, read %q, want %q\n%s", shell, err, got, first[0], out)
				}
			}
		})
	}
}

// A catalog refresh command printed for a 403 permission refusal on an IPv6
// API base runs as printed in both cmd and PowerShell without failing base
// URL parsing: cmd receives the IPv6 brackets bare, never wrapped in
// PowerShell single quotes.
func TestPrintedRefreshCommandRunsInCmdAndPowerShell(t *testing.T) {
	l, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatalf("no IPv6 loopback on the CI runner, so this would pass unseen: %v", err)
		}
		t.Skipf("no IPv6 loopback: %v", err)
	}
	const body = `{"type":"permission_denied","code":"scope_not_granted","message":"lacks","doc_url":null,"required_scopes":["task:task:read"]}`
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, body)
	}))
	srv.Listener = l
	srv.Start()
	t.Cleanup(srv.Close)

	base := srv.URL + "/openapi/v2"
	e := newAuthEnv(t)
	e["MESHY_BASE_URL_V2"] = base
	now := time.Now()
	if _, err := e.store(t).SaveProfile(t.Context(), "default", auth.Profile{
		Kind: auth.KindOAuth, AccessToken: "at_1", RefreshToken: "rt_1",
		LoginID: "login-1", UserID: "user-1", IssuedAt: now.UnixMilli(), ExpiresAt: now.Add(time.Hour).UnixMilli(),
	}); err != nil {
		t.Fatal(err)
	}
	r, env := e.run(t, "tasks", "list")
	if r.code == 0 {
		t.Fatalf("expected 403 error, got exit 0\n%s", r.stdout)
	}
	hint, _ := field(env, "error.hint").(string)
	_, afterRun, ok := strings.Cut(hint, "Run ")
	if !ok {
		t.Fatalf("error.hint = %q, want catalog refresh command", hint)
	}
	printed, _, ok := strings.Cut(afterRun, ", so that")
	if !ok {
		t.Fatalf("error.hint = %q, want catalog refresh command before ', so that'", hint)
	}
	if want := "meshy catalog refresh --base-url-v2 " + base; printed != want {
		t.Fatalf("printed refresh command = %q, want %q", printed, want)
	}

	bin, args := os.Args[0], strings.TrimPrefix(printed, "meshy ")+" --format json"
	var childEnv []string
	for _, kv := range os.Environ() {
		if k := strings.ToUpper(kv); !strings.HasPrefix(k, "MESHY_") && !strings.HasPrefix(k, "DSH_") {
			childEnv = append(childEnv, kv)
		}
	}
	for k, v := range e {
		if k != "MESHY_BASE_URL_V2" {
			childEnv = append(childEnv, k+"="+v)
		}
	}
	childEnv = append(childEnv, testAsCLI+"=cli")

	comspec := cmp.Or(os.Getenv("ComSpec"), "cmd.exe")
	inCmd := osexec.Command(comspec)
	inCmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `"` + comspec + `" /d /s /c ""` + bin + `" ` + args + `"`}
	inPowerShell := osexec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", "& '"+bin+"' "+args)
	for shell, cmd := range map[string]*osexec.Cmd{"cmd": inCmd, "PowerShell": inPowerShell} {
		var stdout, stderr bytes.Buffer
		cmd.Env = childEnv
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		runErr := cmd.Run()
		if runErr == nil {
			t.Fatalf("%s unexpectedly exited 0 under no-network test guard:\nstdout=%s\nstderr=%s", shell, stdout.String(), stderr.String())
		}
		var gotEnv map[string]any
		if err := json.Unmarshal(stdout.Bytes(), &gotEnv); err != nil {
			t.Fatalf("%s did not print a JSON envelope (%v):\nstdout=%s\nstderr=%s", shell, err, stdout.String(), stderr.String())
		}
		if gotCmd := field(gotEnv, "command"); gotCmd != "catalog.refresh" {
			t.Errorf("%s command = %v, want catalog.refresh\nstdout=%s\nstderr=%s", shell, gotCmd, stdout.String(), stderr.String())
		}
		if okField := field(gotEnv, "ok"); okField != false {
			t.Errorf("%s ok = %v, want false\nstdout=%s", shell, okField, stdout.String())
		}
		if code := field(gotEnv, "error.code"); code != "network" {
			t.Errorf("%s error.code = %v, want network (not a base URL usage error)\nstdout=%s\nstderr=%s", shell, code, stdout.String(), stderr.String())
		}
		msg, _ := field(gotEnv, "error.message").(string)
		const wantBlocked = "fetching the spec failed: https://docs.meshy.ai/api/v2/openapi.json: docs.meshy.ai: no network in tests"
		if !strings.Contains(msg, wantBlocked) {
			t.Errorf("%s error.message = %q, want expected no-network spec fetch guard %q\nstdout=%s\nstderr=%s", shell, msg, wantBlocked, stdout.String(), stderr.String())
		}
	}
}
