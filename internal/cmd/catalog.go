package cmd

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/meshy-dev/meshy-cli/internal/auth"
	"github.com/meshy-dev/meshy-cli/internal/catalog"
	"github.com/meshy-dev/meshy-cli/internal/catalog/build"
	"github.com/meshy-dev/meshy-cli/internal/catalog/live"
	"github.com/meshy-dev/meshy-cli/internal/notifier"
	"github.com/meshy-dev/meshy-cli/internal/output"
	"github.com/meshy-dev/meshy-cli/overlay"
)

// requiredCommands are commands a spec must have to be used: those the
// tasks commands build on (tasks wait reads tasks get; -o and tasks stream
// are their own code), and the ones make and doctor send. A spec without
// one is taken for a publish gone wrong, and the runs keep the catalog they
// have.
var requiredCommands = []string{"tasks.get", "tasks.list", "tasks.stream", "balance.get", "text-to-3d.create", "image-to-3d.create"}

// streamCommands are the commands whose events the CLI follows (tasks
// stream); another stream operation of a spec is left out.
var streamCommands = []string{"tasks.stream"}

// catalogDir is the directory the spec cache lives under; tests replace it.
var catalogDir = auth.ConfigDir

// startCatalogRefresh starts the background refresh of the spec cache;
// tests replace it.
var startCatalogRefresh = func(url string) error { return notifier.StartChild(live.RefreshCommand, url) }

// errUnknownCommand marks a usage error for a command the catalog does not
// have: a run that meets it fetches the spec once and tries again.
var errUnknownCommand = errors.New("unknown command")

// runCatalog is the command catalog of one run and what chose it.
type runCatalog struct {
	opts live.Options
	res  *live.Result
	// envErr is set when MESHY_CATALOG holds something it cannot; the run
	// then fails with a usage error.
	envErr error
	// runSite is the run's site, read once: the resolver of the --profile
	// and --base-url-v2 it was read for, and the API base with the read of the credentials
	// file that chose it (auth.Site). The catalog is that site's, and the
	// run sends with it (Invocation.adoptSite), so a login another process
	// makes meanwhile cannot give the commands one site and the requests
	// another.
	runSite
}

type runSite struct {
	resolver *auth.Resolver
	site     *auth.Site
	siteErr  error
	// siteFlags are the flags the site was read for; reread is set when
	// they came from the parsed flags rather than the raw arguments.
	siteFlags
	reread bool
}

// siteFlags are the global flags that choose a run's site: --profile,
// through the region of its login, and --base-url-v2. baseURLSet is set
// when the arguments give --base-url-v2, with or without a value.
type siteFlags struct {
	profile, baseURL string
	baseURLSet       bool
}

// loadRunCatalog chooses the run's catalog from the spec cache of the
// run's site, without the network. The site is read for --profile and
// --base-url-v2 as the raw arguments give them; a run whose parsed flags
// differ is run again on a catalog loaded for those (loadRunCatalogFor).
func loadRunCatalog(o Options) *runCatalog {
	f := siteFlags{}
	f.profile, _ = rawFlag(o.Args, "profile")
	f.baseURL, f.baseURLSet = rawFlag(o.Args, flagBaseURL)
	return loadRunCatalogFor(o, f, false)
}

func loadRunCatalogFor(o Options, flags siteFlags, reread bool) *runCatalog {
	base, err := catalog.Load()
	if err != nil {
		// The catalog is embedded at build time and a test loads it, so
		// this is a broken build, like a bad regexp.MustCompile.
		panic(err)
	}
	opts := live.Options{Getenv: o.Getenv, Overlay: overlay.CLI, Base: base, Require: requiredCommands, Streams: streamCommands}
	rc := &runCatalog{opts: opts, runSite: readRunSite(o.Getenv, flags, reread)}
	opts.Pinned, rc.envErr = live.PinnedTo(o.Getenv)
	if dir, err := catalogDir(o.Getenv); err == nil {
		opts.Dir = dir
	}
	opts.URL, opts.URLErr = live.URL(o.Getenv, rc.siteErr == nil && auth.RegionOf(rc.site.BaseURL) == auth.RegionCN)
	if flags.baseURLSet {
		// A --base-url-v2 the run refuses names no site: no site's spec is
		// fetched or cached for it, and the command fails on it (RunE). An
		// empty or missing value reads as unset to the resolver, so it is
		// refused here.
		err := rc.siteErr
		if strings.TrimSpace(flags.baseURL) == "" {
			err = emptyBaseURL()
		}
		if err != nil {
			opts.URL, opts.URLErr = "", err
		}
	}
	rc.opts = opts
	rc.res = live.Load(opts)
	return rc
}

// parsedSiteFlags are --profile and --base-url-v2 as the flags parse them:
// the flags of the command the arguments name in the command tree of cat,
// with flags that tree does not know skipped. Unlike rawFlag it knows which
// flags take a value, so a value that reads "--profile" is not taken for
// the flag. It parses into a tree of its own, so nothing of the run is set.
func parsedSiteFlags(cat *catalog.Catalog, args []string) siteFlags {
	root := newRoot(&Invocation{}, append(builtins(), apiCommands(cat)...)...)
	c, _, _ := root.Find(args)
	if c == nil {
		c = root
	}
	// cobra adds --help (-h) when it runs a command; without it here, the
	// parse would stop at --help before a --profile after it.
	c.InitDefaultHelpFlag()
	fs := pflag.NewFlagSet("", pflag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.ParseErrorsAllowlist.UnknownFlags = true
	var flags siteFlags
	fs.StringVar(&flags.profile, "profile", "", "")
	fs.StringVar(&flags.baseURL, flagBaseURL, "", "")
	add := func(f *pflag.Flag) {
		if fs.Lookup(f.Name) == nil {
			fs.AddFlag(&pflag.Flag{Name: f.Name, Shorthand: f.Shorthand, NoOptDefVal: f.NoOptDefVal, Value: anyValue(f.Value.Type())})
		}
	}
	c.LocalFlags().VisitAll(add)
	c.InheritedFlags().VisitAll(add)
	var missing *pflag.ValueRequiredError
	err := fs.Parse(args)
	flags.baseURLSet = fs.Changed(flagBaseURL) || errors.As(err, &missing) && missing.GetFlag().Name == flagBaseURL
	return flags
}

// anyValue is a flag value that takes any text: parsedSiteFlags reads only
// --profile and --base-url-v2.
type anyValue string

func (v anyValue) String() string   { return "" }
func (v anyValue) Set(string) error { return nil }
func (v anyValue) Type() string     { return string(v) }

// readRunSite reads the run's site for flags, as Invocation.Auth would:
// --base-url-v2, MESHY_REGION and the rest, else the region of the profile
// --profile names or of the active one, as auth.Resolver.Site decides. It
// reads the credentials file, never a secret.
func readRunSite(getenv func(string) string, flags siteFlags, reread bool) runSite {
	r := auth.NewResolver(getenv, flags.profile, "")
	r.BaseURLArg = flags.baseURL
	configureResolver(r)
	site, err := r.Site()
	return runSite{resolver: r, site: site, siteErr: err, siteFlags: flags, reread: reread}
}

// rawFlag is the last value of a global string flag in the raw arguments,
// up to "--": --name value or --name=value. set reports whether one is
// there; a --name that ends the arguments, without a value, is left to the
// parsed flags (parsedSiteFlags).
func rawFlag(args []string, name string) (v string, set bool) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		if rest, ok := strings.CutPrefix(a, "--"+name); ok {
			switch {
			case strings.HasPrefix(rest, "="):
				v, set = rest[1:], true
			case rest == "" && i+1 < len(args):
				v, set = args[i+1], true
				i++
			}
		}
	}
	return v, set
}

func (rc *runCatalog) catalog() *catalog.Catalog { return rc.res.Catalog }

// catalogAt is the catalog of the site of baseURL, for a command whose
// site is not the one the run's catalog was chosen for (auth login
// --region, or a login on the active profile's site under --profile): the
// cached spec of that site's docs site, else the embedded catalog. The
// run's meta.catalog and --debug then name that one.
func (inv *Invocation) catalogAt(baseURL string) (*catalog.Catalog, error) {
	rc := inv.catalog
	if rc == nil {
		return catalog.Load()
	}
	url, err := live.URL(inv.Getenv, auth.RegionOf(baseURL) == auth.RegionCN)
	if url != rc.opts.URL || (err == nil) != (rc.opts.URLErr == nil) {
		opts := rc.opts
		opts.URL, opts.URLErr = url, err
		inv.catalog = &runCatalog{opts: opts, res: live.Load(opts), envErr: rc.envErr, runSite: rc.runSite}
		inv.Log.Debug("catalog: this command's site has a catalog of its own", "url", url)
		inv.catalog.logReport(inv.Log)
	}
	return inv.catalog.catalog(), nil
}

// meta is the envelope's meta.catalog: which spec the run's commands came
// from.
func (rc *runCatalog) meta() *catalogMeta {
	m := &catalogMeta{Source: rc.res.Info.Source, Version: rc.res.Info.Version, SHA256: rc.res.Info.SHA256}
	if m.Source == live.SourceRemote {
		m.URL = rc.res.Info.URL
	}
	return m
}

// envelopeMeta is the envelope's "meta".
type envelopeMeta struct {
	Catalog *catalogMeta `json:"catalog"`
}

type catalogMeta struct {
	// Source is "remote" (a spec fetched from URL) or "embedded".
	Source  string `json:"source"`
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
	URL     string `json:"url,omitempty"`
}

// logReport writes what chose the run's catalog to the debug log, with
// each thing its build left out or assumed.
func (rc *runCatalog) logReport(log *slog.Logger) {
	i := rc.res.Info
	log.Debug("catalog", "source", i.Source, "reason", i.Reason, "detail", i.Detail, "url", i.URL, "version", i.Version, "sha256", i.SHA256)
	if r := rc.res.Report; r != nil {
		if !r.Extensions {
			log.Debug("catalog: the spec carries no x-meshy-* extensions; commands the built-in catalog has take scopes, paging and streaming from it")
		}
		for _, n := range r.Notes {
			log.Debug("catalog: "+n.Message, "kind", n.Kind, "command", n.Command, "operation", n.Operation)
		}
	}
}

// unknownMet reports whether a run failed on a command or flag the catalog
// may not have yet: an unknown command, a group's help asked with one, or
// an unknown flag before the command ran, of a generated command or of a
// group (whose subcommand, unknown too, cobra did not get to). A
// hand-written command's flags do not come from the spec.
func (inv *Invocation) unknownMet(found *cobra.Command, err error) bool {
	if inv.unknownHelp {
		return true
	}
	if err == nil {
		return false
	}
	if errors.Is(err, errUnknownCommand) {
		return true
	}
	_, flag := errors.AsType[*pflag.NotExistError](err)
	return flag && !inv.started && found != nil && (found.Annotations[generatedAnnotation] != "" || isGroup(found))
}

// debugAsked reads --debug from the raw arguments, up to "--", for what
// happens before the flags are parsed.
func debugAsked(args []string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		if a == "--debug" {
			return true
		}
		if v, ok := strings.CutPrefix(a, "--debug="); ok {
			on, err := strconv.ParseBool(v)
			return err == nil && on
		}
	}
	return false
}

// fetchNow fetches the spec once, for a run that met a command or flag its
// catalog lacks, and returns the catalog of the new spec. When it may not
// fetch yet, or the fetch failed, another run may have cached a new spec
// since this one loaded its catalog: then that one. Nil when there is no
// spec other than the one in use.
func (rc *runCatalog) fetchNow(ctx context.Context, log *slog.Logger) *runCatalog {
	if rc.envErr != nil {
		return nil
	}
	if live.MayFetchNow(rc.opts) {
		out, err := live.Refresh(ctx, rc.opts, live.SyncTimeout)
		switch {
		case err != nil:
			log.Debug("catalog: fetching the spec for an unknown command or flag failed", "url", rc.opts.URL, "error", err)
		case out.After.SHA256 == rc.res.Info.SHA256:
			log.Debug("catalog: the spec is the one in use", "url", rc.opts.URL, "version", out.After.Version)
			return nil
		default:
			log.Debug("catalog: fetched a new spec; running again", "url", rc.opts.URL, "version", out.After.Version)
			return &runCatalog{opts: rc.opts, res: &live.Result{Catalog: out.Catalog, Info: out.After, Report: out.Report}, runSite: rc.runSite}
		}
	}
	if res := live.Load(rc.opts); res.Info.Source == live.SourceRemote && res.Info.SHA256 != rc.res.Info.SHA256 {
		log.Debug("catalog: another run cached a new spec; running again", "url", rc.opts.URL, "version", res.Info.Version)
		return &runCatalog{opts: rc.opts, res: res, runSite: rc.runSite}
	}
	return nil
}

// refreshLater starts the background refresh when the cache is due, after
// a run that sent a request to the API (calledAPI, which the executor
// sets) or in which meshy schema listed or found commands (lookedUp). A
// run that did neither, such as a local command, a dry run, doctor
// without --check-api, a refused login or a usage error, neither reaches
// the network nor writes to the configuration directory for it.
func (inv *Invocation) refreshLater() {
	rc := inv.catalog
	if rc == nil || rc.envErr != nil || !(inv.calledAPI.Load() || inv.lookedUp) || !live.Due(rc.opts) {
		return
	}
	// Marked before it starts, so the runs that follow do not start one
	// too. Runs that end at the same moment may each start one: the limit
	// is a best effort.
	_ = live.MarkStarted(rc.opts)
	if err := startCatalogRefresh(rc.opts.URL); err != nil {
		inv.Log.Debug("catalog refresh not started", "error", err)
		// catalog status shows it as the last refresh's error.
		_ = live.MarkNotStarted(rc.opts, err)
	}
}

// refreshChild is the run of meshy __refresh-catalog <url>: it refreshes
// the cache of url and prints nothing (it has no streams).
func refreshChild(ctx context.Context, o Options, url string) {
	rc := loadRunCatalog(o)
	if rc.opts.Dir == "" || url == "" {
		return
	}
	rc.opts.URL, rc.opts.URLErr = url, nil
	_, _ = live.Refresh(ctx, rc.opts, live.BackgroundTimeout)
}

func newCatalogCommand() *cobra.Command {
	c := &cobra.Command{
		Use:   "catalog",
		Short: "Show or refresh the spec the API commands are built from",
		Long: "The API commands and their flags are built, on every run, from the v2 API spec the\n" +
			"docs site publishes (" + live.GlobalURL + ", or docs.meshy.cn for the China site),\n" +
			"cached under the configuration directory. A cache older than 6 hours is refreshed in\n" +
			"the background after a run that calls the API, or of meshy schema; a command or flag the cached spec lacks\n" +
			"makes the run fetch it once and try again. Without a usable spec the CLI uses the catalog\n" +
			"it was built with. make, doctor and the other hand-written commands keep what they were\n" +
			"built with.\n\n" +
			"Environment:\n" +
			"  " + live.CatalogEnv + "=embedded  use only the catalog the CLI was built with (reproducible runs)\n" +
			"  " + live.URLEnv + "=<https URL>  fetch the spec from there instead\n\n" +
			"The spec decides commands and flags, never where requests go: the API base stays the CLI's.\n" +
			"Every envelope names the spec in use under meta.catalog.",
	}
	c.AddCommand(newCatalogStatusCommand(), newCatalogRefreshCommand())
	return c
}

// catalogSpec names a spec in status and refresh results.
type catalogSpec struct {
	Version   string     `json:"version"`
	SHA256    string     `json:"sha256"`
	FetchedAt *time.Time `json:"fetched_at,omitempty"`
}

type catalogStatusResult struct {
	// Source is the catalog this run uses: remote or embedded.
	Source string `json:"source"`
	// Reason says why it is the embedded one.
	Reason string      `json:"reason,omitempty"`
	Detail string      `json:"detail,omitempty"`
	Spec   catalogSpec `json:"spec"`
	// URL is where the spec is fetched from; CacheFile where it is kept.
	URL       string `json:"url,omitempty"`
	CacheFile string `json:"cache_file,omitempty"`
	// Cached is the cached spec, whether or not it is in use or builds.
	Cached *catalogSpec `json:"cached"`
	// LastTried is when a refresh last ended, and LastError why it
	// failed, or why the last background refresh did not start.
	LastTried  *time.Time `json:"last_tried"`
	LastError  string     `json:"last_error,omitempty"`
	RefreshDue bool       `json:"refresh_due"`
	// Builtin is the spec the CLI was built with.
	Builtin catalogSpec `json:"builtin"`
	// Extensions says whether the spec in use carries the x-meshy-*
	// extensions; null for the embedded catalog.
	Extensions *bool `json:"extensions"`
	// AddedCommands and RemovedCommands compare the catalog in use with the
	// built-in one.
	AddedCommands   []string     `json:"added_commands"`
	RemovedCommands []string     `json:"removed_commands"`
	Notes           []build.Note `json:"notes"`
}

func newCatalogStatusCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show which spec the API commands come from, and what its build left out",
		Long: "Show the catalog this run uses (remote: the cached spec from the docs site; embedded: the\n" +
			"one the CLI was built with, and why), the cached spec, when a refresh was last tried and\n" +
			"how it went, the commands that differ from the built-in catalog, and what the build of\n" +
			"the spec left out, kept from the built-in catalog or assumed (such as a new create taken\n" +
			"to spend credits). Reads no network.",
		Args: cobra.NoArgs,
		RunE: RunE(func(_ context.Context, inv *Invocation, _ []string) (any, []output.Warning, error) {
			rc := inv.catalog
			if rc == nil {
				return nil, nil, errors.New("catalog status: no catalog")
			}
			info := rc.res.Info
			out := catalogStatusResult{
				Source: info.Source, Reason: info.Reason, Detail: info.Detail,
				Spec:            specOf(info),
				URL:             rc.opts.URL,
				Builtin:         catalogSpec{Version: rc.opts.Base.Spec.Version, SHA256: rc.opts.Base.Spec.SHA256},
				RefreshDue:      live.Due(rc.opts),
				Notes:           []build.Note{},
				AddedCommands:   []string{},
				RemovedCommands: []string{},
			}
			if rc.opts.Dir != "" && rc.opts.URL != "" {
				out.CacheFile = live.CachePath(rc.opts.Dir, rc.opts.URL)
				if cached, ok := live.Cached(rc.opts); ok {
					s := specOf(cached)
					out.Cached = &s
				}
				st := live.ReadState(rc.opts)
				if !st.CheckedAt.IsZero() {
					out.LastTried = &st.CheckedAt
				}
				out.LastError = st.Error
			}
			if r := rc.res.Report; r != nil {
				ext := r.Extensions
				out.Extensions = &ext
				out.Notes = append(out.Notes, r.Notes...)
			}
			out.AddedCommands, out.RemovedCommands = commandDiff(rc.opts.Base, rc.catalog())
			return out, nil, nil
		}),
	}
}

func specOf(i live.Info) catalogSpec {
	s := catalogSpec{Version: i.Version, SHA256: i.SHA256}
	if !i.FetchedAt.IsZero() {
		at := i.FetchedAt
		s.FetchedAt = &at
	}
	return s
}

// commandDiff lists, as typed ("tasks get"), the commands of now that from
// does not have, and those of from that now does not.
func commandDiff(from, now *catalog.Catalog) (added, removed []string) {
	added, removed = []string{}, []string{}
	for i := range now.Commands {
		if from.Find(now.Commands[i].Path) == nil {
			added = append(added, strings.Join(now.Commands[i].Path, " "))
		}
	}
	for i := range from.Commands {
		if now.Find(from.Commands[i].Path) == nil {
			removed = append(removed, strings.Join(from.Commands[i].Path, " "))
		}
	}
	slices.Sort(added)
	slices.Sort(removed)
	return added, removed
}

type catalogRefreshResult struct {
	// Changed says whether the cached spec is now another one.
	Changed bool         `json:"changed"`
	Before  *catalogSpec `json:"before"`
	After   catalogSpec  `json:"after"`
	URL     string       `json:"url"`
	// InUse is what runs use now: remote, or embedded when MESHY_CATALOG
	// pins it.
	InUse string `json:"in_use"`
	// AddedCommands and RemovedCommands compare the new catalog with the
	// built-in one.
	AddedCommands   []string     `json:"added_commands"`
	RemovedCommands []string     `json:"removed_commands"`
	Extensions      bool         `json:"extensions"`
	Notes           []build.Note `json:"notes"`
}

func newCatalogRefreshCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "refresh",
		Short: "Fetch the spec now and cache it",
		Long: "Fetch the v2 API spec from the docs site now, check that the CLI can build its commands\n" +
			"from it, and cache it for the runs that follow. A spec that cannot be fetched or built\n" +
			"leaves the cache as it was.",
		Args: cobra.NoArgs,
		RunE: RunE(func(ctx context.Context, inv *Invocation, _ []string) (any, []output.Warning, error) {
			rc := inv.catalog
			if rc == nil {
				return nil, nil, errors.New("catalog refresh: no catalog")
			}
			if rc.opts.URLErr != nil {
				return nil, nil, output.Errorf(output.CodeUsage, "%v", rc.opts.URLErr)
			}
			if rc.opts.Dir == "" {
				_, err := auth.ConfigDir(inv.Getenv)
				return nil, nil, err
			}
			out, err := live.Refresh(ctx, rc.opts, live.BackgroundTimeout)
			if err != nil {
				return nil, nil, refreshError(rc, err)
			}
			res := catalogRefreshResult{Changed: out.Changed, After: specOf(out.After), URL: rc.opts.URL, InUse: live.SourceRemote,
				Extensions: out.Report.Extensions, Notes: append([]build.Note{}, out.Report.Notes...)}
			if out.Before.SHA256 != "" {
				b := specOf(out.Before)
				res.Before = &b
			}
			if rc.opts.Pinned {
				res.InUse = live.SourceEmbedded
			}
			res.AddedCommands, res.RemovedCommands = commandDiff(rc.opts.Base, out.Catalog)
			return res, nil, nil
		}),
	}
}

// refreshError is a failed refresh: a spec the CLI will not use is a
// protocol error, anything else (no answer, a timeout, an HTTP error) a
// network one, which a later try may get past.
func refreshError(rc *runCatalog, err error) error {
	keep := "the CLI keeps using the " + rc.res.Info.Source + " catalog (meshy catalog status)"
	if errors.Is(err, context.Canceled) {
		return err
	}
	if _, unusable := errors.AsType[*live.UnusableError](err); unusable {
		return &output.Error{Code: output.CodeProtocol, Message: "the spec at " + rc.opts.URL + " is not usable: " + err.Error(), Hint: keep, Err: err}
	}
	if _, local := errors.AsType[*live.CacheError](err); local {
		return &output.Error{Code: output.CodeLocalIO, Message: "the spec was fetched but could not be cached: " + err.Error(), Hint: keep, Err: err}
	}
	return &output.Error{Code: output.CodeNetwork, Message: "fetching the spec failed: " + err.Error(), Retryable: true, Hint: keep, Err: err}
}
