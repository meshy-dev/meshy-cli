package cmd

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	osexec "os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/meshy-dev/meshy-cli/internal/output"
	"github.com/meshy-dev/meshy-cli/internal/viewer"
)

// viewChildEnv is set on the background process view --detach starts; it
// serves and prints only its URL, one line, on stdout.
const viewChildEnv = "MESHY_VIEW_CHILD"

// How long view --detach waits for the background process's URL.
var detachStartTimeout = 10 * time.Second

// viewExecutable is the program view --detach runs; tests replace it.
var viewExecutable = os.Executable

// viewIdleTimeout is how long a viewer serves without a request; tests
// shorten it.
var viewIdleTimeout = viewer.IdleTimeout

// viewResult is the result of view, in 0.8.8's key order.
type viewResult struct {
	URL          string `json:"url"`
	File         string `json:"file"`
	Bytes        int64  `json:"bytes"`
	IdleTimeoutS int    `json:"idle_timeout_s"`
	Opened       bool   `json:"opened"`
	Detached     bool   `json:"detached"`
	// PID is the background process's, with --detach.
	PID *int `json:"pid,omitempty"`
}

func newViewCommand() *cobra.Command {
	var noOpen, detach bool
	cmd := &cobra.Command{
		Use:   "view <model>",
		Short: "Show a local .glb or .gltf in an interactive 3D viewer in the browser",
		Long: "Show a local .glb or .gltf in an interactive 3D viewer in the browser. Serves the model read-only\n" +
			"on 127.0.0.1 (nothing is uploaded) and stops after 30 min without a request or on Ctrl-C. The\n" +
			"envelope, with the page's url, is printed as soon as the server listens.\n\n" +
			"--detach serves from a background process and returns the URL at once; it stops the same way\n" +
			"(after 30 min without a request).",
		Example: "  meshy view car.glb\n  meshy view car.glb --detach --no-open --format json",
		Args:    cobra.ExactArgs(1),
	}
	cmd.Flags().BoolVar(&noOpen, "no-open", false, "print the URL without opening a browser")
	cmd.Flags().BoolVar(&detach, "detach", false, "serve from a background process and return immediately")
	cmd.RunE = RunE(func(ctx context.Context, inv *Invocation, args []string) (any, []output.Warning, error) {
		m, err := viewer.Resolve(args[0])
		if err != nil {
			return nil, nil, err
		}
		describe := func(url string, opened, detached bool) viewResult {
			return viewResult{URL: url, File: m.Path, Bytes: m.Bytes, IdleTimeoutS: int(viewer.IdleTimeout / time.Second), Opened: opened, Detached: detached}
		}
		if detach {
			url, pid, err := startDetachedViewer(ctx, m.Path)
			if err != nil {
				return nil, nil, err
			}
			r := describe(url, !noOpen && openPage(inv, url), true)
			r.PID = &pid
			return r, nil, nil
		}

		srv, err := viewer.Start(m, viewIdleTimeout)
		if err != nil {
			return nil, nil, err
		}
		defer srv.Close()
		if inv.Getenv(viewChildEnv) != "" {
			// The parent reads this one line; nothing else may follow it.
			if _, err := fmt.Fprintln(inv.Stdout, srv.URL); err != nil {
				return nil, nil, err
			}
			inv.Stdout = io.Discard
			inv.emitted = true
		} else if err := inv.emit(describe(srv.URL, !noOpen && openPage(inv, srv.URL), false), nil); err != nil {
			return nil, nil, err
		}
		select {
		case <-srv.Done():
		case <-ctx.Done():
			// Ctrl-C ends the serving, which is how the command is meant to
			// end: the envelope is already out, and the exit code is 0.
		}
		return nil, nil, nil
	})
	return cmd
}

// openPage opens url in the browser unless MESHY_CLI_NO_BROWSER is set,
// and reports whether a browser was started.
func openPage(inv *Invocation, url string) bool {
	if inv.Getenv(NoBrowserEnv) != "" {
		return false
	}
	return openBrowser(url) == nil
}

var viewerURL = regexp.MustCompile(`^http://127\.0\.0\.1:\d+/$`)

// startDetachedViewer runs view in a background process that outlives this
// one and returns the URL it serves and its pid.
func startDetachedViewer(ctx context.Context, path string) (string, int, error) {
	fail := func(why string) error {
		return output.Errorf(output.CodeUsage, "the background viewer did not start: %s", why)
	}
	exe, err := viewExecutable()
	if err != nil {
		return "", 0, fail(err.Error())
	}
	c := osexec.Command(exe, "view", path, "--no-open")
	c.Env = append(os.Environ(), viewChildEnv+"=1")
	c.SysProcAttr = detachedProcess()
	stdout, err := c.StdoutPipe()
	if err != nil {
		return "", 0, fail(err.Error())
	}
	if err := c.Start(); err != nil {
		return "", 0, fail(err.Error())
	}
	type read struct {
		line string
		err  error
	}
	lines := make(chan read, 1)
	go func() {
		line, err := bufio.NewReader(stdout).ReadString('\n')
		lines <- read{line, err}
	}()
	stop := func(why string) (string, int, error) {
		_ = c.Process.Kill()
		_ = c.Wait()
		return "", 0, fail(why)
	}
	timer := time.NewTimer(detachStartTimeout)
	defer timer.Stop()
	select {
	case r := <-lines:
		if r.err != nil {
			// The process closed its stdout without a line: it ended.
			err := c.Wait()
			return "", 0, fail("it exited with " + exitStatus(err))
		}
		line := strings.TrimSuffix(r.line, "\n")
		if !viewerURL.MatchString(line) {
			return stop(fmt.Sprintf("unexpected output '%s'", line))
		}
		pid := c.Process.Pid
		_ = stdout.Close()
		_ = c.Process.Release()
		return line, pid, nil
	case <-timer.C:
		return stop(fmt.Sprintf("no URL within %d s", int(detachStartTimeout/time.Second)))
	case <-ctx.Done():
		_, _, _ = stop("interrupted")
		return "", 0, ctx.Err()
	}
}

// exitStatus describes how a process ended, as Node's exit event reports
// it: its exit code, or "null" when a signal ended it.
func exitStatus(err error) string {
	if err == nil {
		return "0"
	}
	if exit, ok := err.(*osexec.ExitError); ok && exit.ExitCode() >= 0 {
		return fmt.Sprint(exit.ExitCode())
	}
	return "null"
}
