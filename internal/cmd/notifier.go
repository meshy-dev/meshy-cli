package cmd

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/meshy-dev/meshy-cli/internal/auth"
	"github.com/meshy-dev/meshy-cli/internal/notifier"
	"github.com/meshy-dev/meshy-cli/internal/version"
)

// startRefresh starts the background refresh of the update cache; tests
// replace it.
var startRefresh = notifier.Start

// localCommands start no update check: they send no request, or, like
// doctor --check-api, only read what a diagnosis needs (0.8 skipped doctor
// too).
var localCommands = map[string]bool{
	"schema":          true,
	"operations list": true,
	"operations show": true,
	"auth status":     true,
	"doctor":          true,
}

// noticeUpdate follows a run's envelope, for a person at a terminal (stdin,
// stdout and stderr): it prints one stderr line when npm has a newer
// release of the package this binary was run from, as the cache knows it;
// then, when the cache is a day old, it starts the refresh in the
// background. Nothing happens when any stream is not a terminal (an agent
// or a script), for a binary npm did not launch, with --no-update-check or
// its environment variable, in CI, or after help and --version, which
// print no envelope; and no refresh starts from a command that sends no
// request.
func (inv *Invocation) noticeUpdate(found *cobra.Command, failed bool) {
	pkg := notifier.Package(inv.Getenv)
	if pkg == "" || !(inv.stdinIsTerminal && inv.stdoutIsTerminal && inv.stderrIsTerminal) ||
		inv.Globals.NoUpdateCheck || slices.Contains(inv.args, "--no-update-check") ||
		notifier.Off(inv.Getenv) || !(inv.started || failed) {
		return
	}
	dir, err := auth.ConfigDir(inv.Getenv)
	if err != nil {
		return
	}
	if line := notifier.Notice(dir, pkg, version.Version); line != "" {
		fmt.Fprintln(inv.Stderr, line)
	}
	if inv.started && !sendsNothing(found) && notifier.Stale(dir, time.Now()) {
		if err := startRefresh(pkg); err != nil {
			inv.Log.Debug("update check not started", "error", err)
		}
	}
}

// sendsNothing reports whether c is a local command or was given --dry-run.
func sendsNothing(c *cobra.Command) bool {
	if localCommands[strings.TrimPrefix(c.CommandPath(), rootName+" ")] {
		return true
	}
	f := c.Flags().Lookup(flagDryRun)
	return f != nil && f.Changed
}
