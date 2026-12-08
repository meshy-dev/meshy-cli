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
	"sync/atomic"
	"syscall"
	"testing"
)

// A command printed with the base of an IPv6 host, which MESHY_BASE_URL_V2
// chose, runs as printed in cmd and in PowerShell without that variable:
// both hand the brackets to the CLI as they are, and no quote.
func TestAPrintedIPv6BaseRunsInCmdAndPowerShell(t *testing.T) {
	l, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatalf("no IPv6 loopback on the CI runner, so this would pass unseen: %v", err)
		}
		t.Skipf("no IPv6 loopback: %v", err)
	}
	var reads atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if reads.Add(1) == 1 {
			io.WriteString(w, task("IN_PROGRESS", 40, ""))
			return
		}
		io.WriteString(w, task("SUCCEEDED", 100, ""))
	}))
	srv.Listener = l
	srv.Start()
	t.Cleanup(srv.Close)
	base := srv.URL + "/openapi/v2"

	e := newAuthEnv(t)
	e["MESHY_API_KEY"] = "msy_test_key"
	e["MESHY_BASE_URL_V2"] = base
	_, env := e.run(t, "tasks", "wait", taskID, "--timeout", "0")
	printed, _ := field(env, "result.next.wait").(string)
	if want := "meshy tasks wait " + taskID + " --base-url-v2 " + base; printed != want {
		t.Fatalf("result.next.wait = %q, want %q", printed, want)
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
	for name, c := range map[string]*osexec.Cmd{"cmd": inCmd, "PowerShell": inPowerShell} {
		before := reads.Load()
		c.Env = childEnv
		out, err := c.CombinedOutput()
		if err != nil || !strings.Contains(string(out), `"SUCCEEDED"`) || reads.Load() != before+1 {
			t.Errorf("%s: %v, %d reads\n%s", name, err, reads.Load()-before, out)
		}
	}
}
