package cmd

import (
	"fmt"
	"slices"
	"strconv"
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

// localCommands start no update check: they call no API command. A group
// name covers every command in it. schema and operations work on this
// machine alone; auth stores, shows and removes logins (signing in and a
// revocation reach the sign-in server, never the API); doctor, even with
// --check-api, only reads what a diagnosis needs; and view, inspect, mesh
// and slicer work on model files (inspect --task-id reads that one task
// first). 0.8 skipped those five too. catalog reaches the docs site, never
// the API, and refreshes the spec itself. skills reads the skills the binary
// carries, or installs them with npx.
var localCommands = map[string]bool{
	"schema":     true,
	"operations": true,
	"auth":       true,
	"doctor":     true,
	"view":       true,
	"inspect":    true,
	"mesh":       true,
	"slicer":     true,
	"catalog":    true,
	"skills":     true,
}

// noticeUpdate follows a run's envelope, for a person at a terminal (stdin,
// stdout and stderr): it prints one stderr line when npm has a newer
// release of the package this binary was run from, as the cache knows it;
// then, when the cache is a day old, it starts the refresh in the
// background. Nothing happens when any stream is not a terminal (an agent
// or a script), for a binary npm did not launch, with --no-update-check or
// its environment variable, in CI, or after help and --version, which
// print no envelope; and a refresh only follows a command that calls the
// API.
func (inv *Invocation) noticeUpdate(found *cobra.Command, failed bool) {
	pkg := notifier.Package(inv.Getenv)
	if pkg == "" || !(inv.stdinIsTerminal && inv.stdoutIsTerminal && inv.stderrIsTerminal) ||
		inv.Globals.NoUpdateCheck || (!inv.started && optedOut(inv.args)) ||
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
	if inv.started && !sendsNothing(found) && notifier.Stale(dir, pkg, time.Now()) {
		if err := startRefresh(pkg); err != nil {
			inv.Log.Debug("update check not started", "error", err)
		}
	}
}

// optedOut reads the opt-out flag from the raw arguments, up to "--", for a
// run whose flags cobra could not parse: flag parsing stops at a bad flag,
// and the run then fails before the flags after it are read; one of them
// may still be --no-update-check (or =true). Once the command runs, the
// parsed value decides (the last one given wins). A run whose flags parsed
// but whose arguments were refused never ran, so it is read here too: one
// that ends in --no-update-check=false after =true then shows no notice,
// which its next run does.
func optedOut(args []string) bool {
	if i := slices.Index(args, "--"); i >= 0 {
		args = args[:i]
	}
	return slices.ContainsFunc(args, optsOut)
}

// optsOut reports whether an argument turns the notice off.
func optsOut(arg string) bool {
	v, ok := strings.CutPrefix(arg, "--no-update-check")
	if !ok {
		return false
	}
	if v == "" {
		return true
	}
	on, err := strconv.ParseBool(strings.TrimPrefix(v, "="))
	return strings.HasPrefix(v, "=") && err == nil && on
}

// sendsNothing reports whether c is a local command or runs as a dry run
// (--dry-run, not --dry-run=false).
func sendsNothing(c *cobra.Command) bool {
	path := strings.Fields(strings.TrimPrefix(c.CommandPath(), rootName))
	if len(path) > 0 && localCommands[path[0]] {
		return true
	}
	f := c.Flags().Lookup(flagDryRun)
	return f != nil && f.Value.String() == "true"
}
