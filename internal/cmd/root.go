// Package cmd builds the command tree and runs one invocation: it parses the
// global flags, runs the command, and turns its result or error into exactly
// one envelope and an exit code.
package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/meshy-dev/meshy-cli/internal/agent"
	"github.com/meshy-dev/meshy-cli/internal/auth"
	"github.com/meshy-dev/meshy-cli/internal/catalog"
	"github.com/meshy-dev/meshy-cli/internal/catalog/live"
	"github.com/meshy-dev/meshy-cli/internal/notifier"
	"github.com/meshy-dev/meshy-cli/internal/output"
	"github.com/meshy-dev/meshy-cli/internal/version"
)

// rootName is the command's name in help and the envelope of a run that
// found no command.
const rootName = "meshy"

// flagBaseURL is the global flag of the v2 API base (auth.BaseURLFlag).
const flagBaseURL = "base-url-v2"

// emptyBaseURL is the error of a --base-url-v2 with an empty value.
func emptyBaseURL() error {
	return output.Errorf(output.CodeUsage, "--%s is empty; give the v2 API base, such as https://api.meshy.ai/openapi/v2, or leave it out", flagBaseURL)
}

// Globals are the flags every command accepts, at any position.
type Globals struct {
	// Profile names the stored credential profile to use; empty means the
	// active one.
	Profile string
	// APIKeyFile is a dotenv-style file to read MESHY_API_KEY from.
	APIKeyFile string
	// BaseURL is --base-url-v2: the v2 API base, in place of
	// MESHY_BASE_URL_V2.
	BaseURL string
	// Format is --format as typed; empty when it was not given.
	Format string
	// Workspace, when set, is the directory the output files commands write
	// must stay inside; the commands that write them enforce it. Files in
	// the configuration directory (credentials, the journal) are not output.
	Workspace string
	// Debug logs request and decision details to stderr.
	Debug bool
	// NoUpdateCheck turns off the notice of a newer release and its check.
	NoUpdateCheck bool
}

// Options are the process-level inputs of one run.
type Options struct {
	Args             []string
	Stdout           io.Writer
	Stderr           io.Writer
	Getenv           func(string) string
	StdoutIsTerminal bool
	// StderrIsTerminal is whether a person is likely watching: auth login
	// then opens its link in a browser.
	StderrIsTerminal bool
	// StdinIsTerminal, with the other two, is a person at a terminal: the
	// notice of a newer release is for them alone.
	StdinIsTerminal bool
}

// Invocation is what a running command can read about its run.
type Invocation struct {
	Globals Globals
	// Format is the resolved output format.
	Format output.Format
	// Command is the dotted command path, the envelope's "command".
	Command string
	Log     *slog.Logger
	Stdout  io.Writer
	Stderr  io.Writer
	Getenv  func(string) string

	stdoutIsTerminal bool
	stderrIsTerminal bool
	stdinIsTerminal  bool
	args             []string
	auth             *auth.Resolver
	// runSite is the API base of the run and the read of the credentials
	// file that chose it, made once (site).
	runSite func() (*auth.Site, error)
	// started is set once a command's action runs; an untyped error before
	// that came from parsing the command line.
	started bool
	// streaming is set by a command that follows a stream; events counts
	// the ndjson event lines it printed. Its envelope is then the stream's
	// last line.
	streaming bool
	events    int
	// emitted is set once a command printed its own success envelope
	// (emit); RunE then prints nothing more.
	emitted bool
	// catalog is the run's command catalog; nil in tests that register
	// their own commands.
	catalog *runCatalog
	// retried is set on the second run of an invocation, after a fetch of
	// the spec for a command or flag the first did not know.
	retried bool
	// unknownHelp is set when a group's help was asked with a subcommand it
	// does not have, and nothing was printed so the run can try again.
	unknownHelp bool
	// calledAPI is set once a request of the run went to the API, and
	// lookedUp once meshy schema listed or found commands: either one makes
	// a due refresh of the spec cache start after the run.
	calledAPI atomic.Bool
	lookedUp  bool
}

// Catalog is the run's command catalog: built from the spec the docs site
// publishes, or the one the CLI embeds.
func (inv *Invocation) Catalog() (*catalog.Catalog, error) {
	if inv.catalog != nil {
		return inv.catalog.catalog(), nil
	}
	return catalog.Load()
}

type invocationKey struct{}

// FromContext returns the invocation of a command's context.
func FromContext(ctx context.Context) *Invocation {
	inv, _ := ctx.Value(invocationKey{}).(*Invocation)
	return inv
}

// Action is a command body. Its result and warnings become the success
// envelope; an error becomes the failure envelope (return an *output.Error to
// choose the code, keep partial state in Result, or add warnings).
type Action func(ctx context.Context, inv *Invocation, args []string) (result any, warnings []output.Warning, err error)

// RunE adapts an Action to a cobra command.
func RunE(action Action) func(*cobra.Command, []string) error {
	return func(c *cobra.Command, args []string) error {
		inv := FromContext(c.Context())
		inv.started = true
		inv.Command = commandName(c)
		format, err := inv.resolveFormat()
		if err != nil {
			return err
		}
		inv.Format = format
		if inv.Globals.Debug {
			inv.Log = newLogger(inv.Stderr, slog.LevelDebug)
		}
		if c.Flags().Changed(flagBaseURL) && strings.TrimSpace(inv.Globals.BaseURL) == "" {
			// Read as unset, it would send to production instead.
			return emptyBaseURL()
		}
		if err := inv.adoptSite(); err != nil {
			return err
		}
		if c.Flags().Changed(flagBaseURL) {
			// Like any flag value it cannot take: a command that does not send
			// to the API, such as catalog status, fails on it too.
			if _, err := inv.site()(); err != nil {
				return err
			}
		}
		if inv.Log.Enabled(c.Context(), slog.LevelDebug) {
			// user_agent_base has no agent segment; API requests to Meshy add
			// "; agent <api_agent>" inside its parentheses (D-107). Only
			// with --debug: the detection reads the agents' variables.
			inv.Log.Debug("run", "command", inv.Command, "version", version.Version, "user_agent_base", version.UserAgent(inv.Getenv),
				"api_agent", agent.Detect(inv.Getenv).Token(), "format", string(format))
		}
		if inv.catalog != nil {
			if err := inv.catalog.envErr; err != nil {
				return output.Errorf(output.CodeUsage, "%v", err)
			}
			inv.catalog.logReport(inv.Log)
		}
		result, warnings, err := action(c.Context(), inv, args)
		if err != nil {
			return err
		}
		if inv.emitted {
			return nil
		}
		return inv.printer().Success(inv.Command, result, warnings)
	}
}

// Execute runs one invocation and returns its exit code. Its API commands
// come from the run's catalog (loadRunCatalog); a run that fails on a
// command or flag that catalog lacks fetches the spec once and, when it is
// a new one, runs again on its catalog.
func Execute(ctx context.Context, o Options) int {
	o.Stderr = guardStderr(o.Stderr)
	if child(ctx, o) {
		return output.ExitOK
	}
	return executeCatalog(ctx, o, loadRunCatalog(o), false)
}

func executeCatalog(ctx context.Context, o Options, rc *runCatalog, retried bool) int {
	if f := parsedSiteFlags(rc.catalog(), o.Args); f != rc.siteFlags && !rc.reread {
		// The flags read --profile or --base-url-v2 otherwise than the raw
		// arguments did (a value that reads "--profile"): the parsed ones'
		// site and catalog, before a fetch, the help or the command uses
		// either.
		rc = loadRunCatalogFor(o, f, true)
	}
	inv, found, err := start(ctx, o, rc, retried, append(builtins(), apiCommands(rc.catalog(), lookupSiteFlags(rc)...)...))
	if !retried && inv.unknownMet(found, err) {
		level := slog.LevelWarn
		if inv.Globals.Debug || debugAsked(o.Args) {
			level = slog.LevelDebug
		}
		next := rc.fetchNow(ctx, newLogger(o.Stderr, level))
		if err := ctx.Err(); err != nil {
			// Interrupted while fetching: that is the run's outcome, not
			// what the first run met.
			return inv.finish(found, output.Classify(err))
		}
		if next != nil {
			return executeCatalog(ctx, o, next, true)
		}
		if inv.unknownHelp {
			// Nothing new: show the help the first run held back.
			inv, found, err = start(ctx, o, rc, true, append(builtins(), apiCommands(rc.catalog(), lookupSiteFlags(rc)...)...))
		}
	}
	return inv.finish(found, err)
}

// execute runs one invocation with only the commands given (tests).
func execute(ctx context.Context, o Options, extra ...*cobra.Command) int {
	if child(ctx, o) {
		return output.ExitOK
	}
	inv, found, err := start(ctx, o, nil, false, extra)
	return inv.finish(found, err)
}

// child runs the invocation when it is a child a run started in the
// background to refresh a cache: no envelope, and nothing printed (it has
// no streams).
func child(ctx context.Context, o Options) bool {
	if len(o.Args) != 2 {
		return false
	}
	switch o.Args[0] {
	case notifier.RefreshCommand:
		if dir, err := auth.ConfigDir(o.Getenv); err == nil {
			_ = notifier.Refresh(ctx, o.Getenv, dir, o.Args[1])
		}
		return true
	case live.RefreshCommand:
		refreshChild(ctx, o, o.Args[1])
		return true
	}
	return false
}

// start parses and runs the command line, printing nothing on failure.
func start(ctx context.Context, o Options, rc *runCatalog, retried bool, cmds []*cobra.Command) (*Invocation, *cobra.Command, error) {
	inv := &Invocation{
		Log:              newLogger(o.Stderr, slog.LevelWarn),
		Stdout:           o.Stdout,
		Stderr:           o.Stderr,
		Getenv:           o.Getenv,
		stdoutIsTerminal: o.StdoutIsTerminal,
		stderrIsTerminal: o.StderrIsTerminal,
		stdinIsTerminal:  o.StdinIsTerminal,
		args:             o.Args,
		catalog:          rc,
		retried:          retried,
	}
	root := newRoot(inv, cmds...)
	root.SetArgs(o.Args)
	root.SetOut(o.Stdout)
	root.SetErr(o.Stderr)
	found, err := root.ExecuteContextC(context.WithValue(ctx, invocationKey{}, inv))
	return inv, found, err
}

// finish prints the failure envelope of a failed run, then what follows
// every run (the update notice, a due refresh of the spec cache), and
// returns the exit code.
func (inv *Invocation) finish(found *cobra.Command, err error) int {
	code := output.ExitOK
	if err != nil {
		code = inv.fail(found, err)
	}
	inv.noticeUpdate(found, err != nil)
	inv.refreshLater()
	return code
}

func newRoot(inv *Invocation, extra ...*cobra.Command) *cobra.Command {
	root := &cobra.Command{
		Use:   rootName,
		Short: "Meshy command-line interface",
		Long: "Meshy command-line interface for the Meshy API.\n\nOutput: pretty on a terminal, JSON otherwise (--format to choose).\nEnvironment:\n" +
			"  MESHY_CONFIG_DIR  the configuration directory (default ~/.config/meshy)\n" +
			"  MESHY_STATE_DIR   the directory whose operations/ holds the journal of creates (default the configuration\n" +
			"                    directory); DSH_MESHY_STATE_DIR, which a host app sets, is read when it is unset",
		Version: version.Version,
		// Errors and usage are printed once, by fail.
		SilenceErrors: true,
		SilenceUsage:  true,
		CompletionOptions: cobra.CompletionOptions{
			DisableDefaultCmd: true,
		},
	}
	root.SetVersionTemplate("{{.Version}}\n")
	// Defined here so cobra does not add its own -v shorthand.
	root.Flags().BoolP("version", "V", false, "print the version")

	g := root.PersistentFlags()
	g.StringVar(&inv.Globals.Profile, "profile", "", "stored credential profile to use (default: the active one); refused when MESHY_API_KEY, --api-key-file or DSH_MESHY_CREDENTIAL supplies the credential")
	g.StringVar(&inv.Globals.APIKeyFile, "api-key-file", "", "read MESHY_API_KEY from this dotenv-style file (only that key is read)")
	g.StringVar(&inv.Globals.BaseURL, flagBaseURL, "", "the v2 API base, such as https://api.meshy.cn/openapi/v2, in place of MESHY_BASE_URL_V2; a base other than production keeps its logins in credentials.v2.dev.json")
	g.StringVar(&inv.Globals.Format, "format", "", "output format: json, pretty or ndjson (default: pretty on a terminal, json otherwise)")
	g.StringVar(&inv.Globals.Workspace, "workspace", "", "confine the files commands write as output to this directory (the configuration directory, with credentials and the operations journal, is not affected)")
	g.BoolVar(&inv.Globals.Debug, "debug", false, "log debug details to stderr")
	g.BoolVar(&inv.Globals.NoUpdateCheck, "no-update-check", false, "do not check npm for a newer release, or say there is one (also "+notifier.OptOutEnv+"=1)")

	for _, c := range extra {
		root.AddCommand(c)
	}
	asGroups(root)
	help := root.HelpFunc()
	root.SetHelpFunc(func(c *cobra.Command, args []string) {
		// A group's help asked with a subcommand it does not have: a run
		// whose catalog may lack it prints nothing, so it can fetch the
		// spec and try again.
		if isGroup(c) && c.Flags().NArg() > 0 && inv.catalog != nil && !inv.retried {
			inv.unknownHelp = true
			return
		}
		help(c, args)
	})
	return root
}

// groupAnnotation marks a command that only groups subcommands.
const groupAnnotation = "meshy.group"

func isGroup(c *cobra.Command) bool { return c.Annotations[groupAnnotation] != "" }

// asGroups makes the root, and every other command that only groups
// subcommands, print its help when run alone and fail with a usage error on
// any argument (an unknown subcommand). Left alone, cobra rejects an unknown
// subcommand only at a root that has subcommands, and prints help with exit 0
// everywhere else.
func asGroups(root *cobra.Command) {
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		for _, sub := range c.Commands() {
			walk(sub)
		}
		if c == root || (!c.Runnable() && c.HasSubCommands()) {
			asGroup(c)
		}
	}
	walk(root)
}

func asGroup(c *cobra.Command) {
	if c.Annotations == nil {
		c.Annotations = map[string]string{}
	}
	c.Annotations[groupAnnotation] = "true"
	if c.SuggestionsMinimumDistance <= 0 {
		c.SuggestionsMinimumDistance = 2 // cobra's default for the root
	}
	c.Args = func(c *cobra.Command, args []string) error {
		if len(args) == 0 {
			return nil
		}
		msg := fmt.Sprintf("unknown command %q for %q", args[0], c.CommandPath())
		if s := c.SuggestionsFor(args[0]); len(s) > 0 {
			msg += fmt.Sprintf("; did you mean %q?", s[0])
		}
		return &output.Error{Code: output.CodeUsage, Message: msg, Err: errUnknownCommand}
	}
	c.RunE = func(c *cobra.Command, args []string) error { return c.Help() }
}

// fail prints the failure envelope of err and returns its exit code.
func (inv *Invocation) fail(found *cobra.Command, err error) int {
	var e *output.Error
	if typed, ok := errors.AsType[*output.Error](err); ok {
		e = typed
	} else if !inv.started {
		// An untyped error before any action ran came from cobra's parsing:
		// an unknown command or flag, a missing argument.
		e = &output.Error{Code: output.CodeUsage, Message: err.Error(), Err: err}
	} else {
		e = output.Classify(err)
	}
	if !inv.started && e.Hint == "" {
		e.Hint = lookupHint(found, err, lookupSiteFlags(inv.catalog))
	}
	if inv.Command == "" {
		inv.Command = commandName(found)
	}
	if inv.Format == "" {
		// The command never reached its action: use --format if it parses,
		// json if it was typed but is invalid (a script typed it), and the
		// terminal rule otherwise.
		if f, perr := inv.resolveFormat(); perr == nil {
			inv.Format = f
		} else {
			inv.Format = output.JSON
		}
	}
	if perr := inv.printer().Failure(inv.Command, e); perr != nil {
		fmt.Fprintf(inv.Stderr, "error: writing the error envelope: %v\n", perr)
	}
	return e.ExitCode()
}

// lookupHint is where to look up what a command line got wrong, when err is
// an unknown command or flag met at c; "" otherwise. siteFlags preserves the
// site-selecting flags (--base-url-v2 / --profile) that chose the catalog.
func lookupHint(c *cobra.Command, err error, siteFlags []string) string {
	_, flag := errors.AsType[*pflag.NotExistError](err)
	if c == nil || !flag && !errors.Is(err, errUnknownCommand) {
		return ""
	}
	prefix := rootName
	if len(siteFlags) > 0 {
		prefix += " " + strings.Join(siteFlags, " ")
	}
	sub := strings.TrimPrefix(c.CommandPath(), rootName)
	help := prefix + sub + " --help"
	switch {
	case !c.HasParent():
		return "List the commands with: " + help + ", and the API commands with: " + prefix + " schema"
	case isGroup(c):
		return "List its commands with: " + help
	case c.Annotations[generatedAnnotation] != "":
		path := strings.TrimPrefix(c.CommandPath(), rootName+" ")
		return "Look its flags up with: " + prefix + " schema " + path + " (the API's, in full), or: " + help + " (every flag)"
	}
	return "List its flags with: " + help
}

func (inv *Invocation) resolveFormat() (output.Format, error) {
	if inv.Globals.Format == "" {
		return output.DefaultFormat(inv.stdoutIsTerminal), nil
	}
	return output.ParseFormat(inv.Globals.Format)
}

func (inv *Invocation) printer() output.Printer {
	p := output.Printer{Format: inv.Format, Stdout: inv.Stdout, Stderr: inv.Stderr}
	if inv.catalog != nil {
		p.Meta = envelopeMeta{Catalog: inv.catalog.meta()}
	}
	if inv.streaming {
		p.Outcome = inv.events + 1
	}
	return p
}

// emit prints the success envelope before the command ends, for a command
// that keeps running once its result is known (view serves until it is
// stopped). The command must then return no error.
func (inv *Invocation) emit(result any, warnings []output.Warning) error {
	inv.emitted = true
	return inv.printer().Success(inv.Command, result, warnings)
}

// startStream marks the running command as one that follows a stream: in
// ndjson, its envelope comes last, after the lines streamEvent prints.
func (inv *Invocation) startStream() { inv.streaming = true }

// streamEvent prints one event line of the stream when the format is
// ndjson; other formats print only the final envelope.
func (inv *Invocation) streamEvent(event string, result any) error {
	if inv.Format != output.NDJSON {
		return nil
	}
	inv.events++
	return inv.printer().Event(inv.Command, event, inv.events, result)
}

// commandName is the dotted path below the root ("tasks.get"), or the root's
// name when no command was found.
func commandName(c *cobra.Command) string {
	if c == nil || !c.HasParent() {
		return rootName
	}
	parts := strings.Fields(c.CommandPath())
	return strings.Join(parts[1:], ".")
}

func newLogger(w io.Writer, level slog.Level) *slog.Logger {
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: level}))
}
