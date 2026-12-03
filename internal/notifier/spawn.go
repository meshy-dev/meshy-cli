package notifier

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Start runs the refresh for pkg in a child process of this binary and
// returns without waiting for it. The child has no streams and runs in a
// session (on Windows, a process group) of its own, so it outlives this
// process and a Ctrl-C at the terminal does not reach it.
//
// Only the meshy binary starts it. Any other executable (a test binary
// above all) would not run the refresh but itself again, in a child that
// nothing waits for, and every such child would do the same.
func Start(pkg string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if name := strings.TrimSuffix(filepath.Base(exe), ".exe"); name != "meshy" {
		return fmt.Errorf("%s is not the meshy binary", exe)
	}
	cmd := exec.Command(exe, RefreshCommand, pkg)
	cmd.SysProcAttr = detached()
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
