package cmd

import (
	"cmp"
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
)

// A command printed with a base MESHY_BASE_URL_V2 chose runs as printed in
// cmd and in PowerShell without that variable, and reads the task at the
// same path: the brackets of an IPv6 host and a % go bare, a path with & '
// and , in double quotes, and no quote reaches the CLI.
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

	for name, c := range map[string]struct{ path, open, close string }{
		"an IPv6 host":            {"/openapi/v2", "", ""},
		"an encoded path":         {"/proxy/QA%20team/openapi/v2", "", ""},
		"a path cmd would divide": {"/proxy/R&D's,1/openapi/v2", `"`, `"`},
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
			if len(first) != 1 || !strings.HasPrefix(first[0], c.path+"/") {
				t.Fatalf("the run read %q, want one read under %s", first, c.path)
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
				if err != nil || !strings.Contains(string(out), `"SUCCEEDED"`) || len(got) != 1 || got[0] != first[0] {
					t.Errorf("%s: %v, read %q, want %q\n%s", shell, err, got, first[0], out)
				}
			}
		})
	}
}
