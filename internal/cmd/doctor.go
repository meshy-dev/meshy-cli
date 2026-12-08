package cmd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/spf13/cobra"

	"github.com/meshy-dev/meshy-cli/internal/agent"
	"github.com/meshy-dev/meshy-cli/internal/auth"
	"github.com/meshy-dev/meshy-cli/internal/catalog"
	"github.com/meshy-dev/meshy-cli/internal/exec"
	"github.com/meshy-dev/meshy-cli/internal/files"
	"github.com/meshy-dev/meshy-cli/internal/output"
	"github.com/meshy-dev/meshy-cli/internal/version"
)

// Check statuses.
const (
	checkOK      = "ok"
	checkWarn    = "warn"
	checkFail    = "fail"
	checkSkipped = "skipped"
)

// doctorCheck is one finding of meshy doctor.
type doctorCheck struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Detail string `json:"detail"`
	// Fix is a command that fixes a warn or fail, when one does.
	Fix string `json:"fix,omitempty"`
	// unwritable, when set, replaces Detail, and Fix is dropped, once a
	// refresh of the stored login could not be written back
	// (auth.ErrRefreshNotStored): Detail and Fix say to sign in, and a
	// login writes the same file.
	unwritable string
	// moved, when set, replaces Detail, and Fix is dropped, once a refresh
	// moved the stored login to the v2 file but the pre-0.8 file it came
	// from could not be deleted (auth.ErrLegacyNotRemoved): a login would
	// not delete it either.
	moved string
}

type doctorCLI struct {
	Version string `json:"version"`
	OS      string `json:"os"`
	Arch    string `json:"arch"`
}

// doctorReport is the result of meshy doctor.
type doctorReport struct {
	CLI doctorCLI `json:"cli"`
	// Agent is the AI agent API requests to Meshy name in the User-Agent,
	// and the variable that decided it (a name, never a value); null when
	// none.
	Agent *agent.Agent `json:"agent"`
	// LoginReady and APIReady are null unless --check-api: whether the API
	// base's OAuth metadata is valid and names the endpoints meshy auth
	// login uses (they are not called), and whether a request with the
	// credential in effect is answered.
	LoginReady *bool         `json:"login_ready"`
	APIReady   *bool         `json:"api_ready"`
	Checks     []doctorCheck `json:"checks"`
	// SavedJSON is the file --save-json wrote; the file holds the report
	// as it was before this was set.
	SavedJSON *savedJSON `json:"saved_json"`
}

func newDoctorCommand() *cobra.Command {
	var checkAPI bool
	var saveJSON string
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Check this machine's setup: configuration directory, credential, key store and API base",
		Long: "Check what API commands depend on and say what to fix. Each check is ok, warn, fail or\n" +
			"skipped, with a fix command where one helps. No check prints a credential.\n\n" +
			"When a check fails on a credential or API error, its detail, and the error of a --check-api\n" +
			"run, are that error's message and hint as other commands print them, and its fix is the exact\n" +
			"login command the error names, when it names one.\n\n" +
			"Without --check-api, doctor sends no request and exits 0 whatever it finds; it opens the\n" +
			"stored login (as auth status does) to check its key, and creates and removes a temporary\n" +
			"file to check that the configuration directory, or the directory a login would create it in,\n" +
			"is writable.\n\n" +
			"--check-api also reads the API's OAuth metadata (login_ready: it is valid and names the device\n" +
			"and token endpoints meshy auth login uses; this check does not call them, as a device request\n" +
			"would start a login) and reads the balance with the credential in effect, as meshy balance\n" +
			"get does, which is free (api_ready): that read refreshes an expired login, which calls the\n" +
			"token endpoint, and retries a failed GET as any command does. It then exits as meshy balance\n" +
			"get would: 3 when the credential is refused or there is none, 7 on a network error, and any\n" +
			"other failure's own code.\n\n" +
			"--save-json <file> also saves the report, never over an existing file and inside --workspace\n" +
			"when it is set, also when --check-api fails; a failed save is the run's error. Installed\n" +
			"slicers are checked by meshy slicer detect (0.8's --check-slicers).",
		Example: "  meshy doctor\n  meshy doctor --check-api --format json\n  meshy doctor --save-json doctor.json",
		Args:    cobra.NoArgs,
	}
	cmd.Flags().BoolVar(&checkAPI, "check-api", false, "also read the OAuth metadata and the balance, as meshy balance get does (free)")
	cmd.Flags().StringVar(&saveJSON, "save-json", "", "also save the report as JSON to this file (never overwrites)")
	cmd.RunE = RunE(func(ctx context.Context, inv *Invocation, _ []string) (any, []output.Warning, error) {
		res, warnings, err := runDoctor(ctx, inv, checkAPI)
		if saveJSON == "" {
			return res, warnings, err
		}
		return saveReport(saveJSON, inv.Globals.Workspace, res, warnings, err)
	})
	return cmd
}

func runDoctor(ctx context.Context, inv *Invocation, checkAPI bool) (any, []output.Warning, error) {
	rep := &doctorReport{CLI: doctorCLI{Version: version.Version, OS: runtime.GOOS, Arch: runtime.GOARCH}}
	add := func(c doctorCheck) { rep.Checks = append(rep.Checks, c) }
	add(doctorCheck{ID: "cli", Status: checkOK, Detail: fmt.Sprintf("meshy-cli %s on %s/%s (%s)", version.Version, runtime.GOOS, runtime.GOARCH, runtime.Version())})
	detected := agent.Detect(inv.Getenv)
	rep.Agent = detected.Agent
	add(agentCheck(detected))
	add(configDirCheck(inv))

	// The run's site: the API base and credentials file read its catalog
	// was chosen for, which --check-api's request goes to as well.
	site, siteErr := inv.site()()
	if siteErr != nil {
		add(doctorCheck{ID: "base_url", Status: checkFail, Detail: errorText(siteErr)})
		for _, id := range []string{"credential", "key_store"} {
			add(doctorCheck{ID: id, Status: checkSkipped, Detail: "the API base is not set right (see base_url)"})
		}
	} else {
		add(doctorCheck{ID: "base_url", Status: checkOK, Detail: fmt.Sprintf("%s (%s)", site.BaseURL, siteSource(site.From))})
		add(credentialCheck(ctx, inv, site))
		add(keyStoreCheck(ctx, inv, site))
	}
	add(workspaceCheck(inv))
	add(envFilesCheck())

	if !checkAPI {
		for _, id := range []string{"oauth", "api"} {
			add(doctorCheck{ID: id, Status: checkSkipped, Detail: "not requested (pass --check-api)"})
		}
		return rep, nil, nil
	}
	login, api := false, false
	rep.LoginReady, rep.APIReady = &login, &api
	if siteErr != nil {
		for _, id := range []string{"oauth", "api"} {
			add(doctorCheck{ID: id, Status: checkFail, Detail: "the API base is not set right (see base_url)"})
		}
		return doctorFailed(siteErr, rep)
	}
	oauth := oauthCheck(ctx, inv.Auth(), site.BaseURL)
	login = oauth.Status == checkOK
	add(oauth)
	balance, warnings, err := balanceCheck(ctx, inv, site)
	api = err == nil
	add(balance)
	if err != nil {
		for i := range rep.Checks {
			c := &rep.Checks[i]
			switch {
			case errors.Is(err, auth.ErrRefreshNotStored) && c.unwritable != "":
				// Like the error, a check that says to sign in says to fix
				// what stopped that write first.
				c.Detail, c.Fix = c.unwritable, ""
			case errors.Is(err, auth.ErrLegacyNotRemoved) && c.moved != "":
				c.Detail, c.Fix = c.moved, ""
			}
		}
		// Run puts the read's warnings in its error.
		return doctorFailed(err, rep)
	}
	return rep, warnings, nil
}

// doctorFailed is the error of a --check-api run whose request failed: its
// own code and exit code, with the report as the result.
func doctorFailed(err error, rep *doctorReport) (any, []output.Warning, error) {
	e := *output.Classify(err)
	e.Result = rep
	return nil, nil, &e
}

// saveReport saves with --save-json the report of a run: its result, or
// the result of the error a --check-api run failed with. As inspect faces
// does, it never writes over an existing file, and only inside --workspace
// when it is set. A failed save is the run's error, with the report as its
// result.
func saveReport(target, workspace string, res any, warnings []output.Warning, runErr error) (any, []output.Warning, error) {
	rep, _ := res.(*doctorReport)
	if e, ok := errors.AsType[*output.Error](runErr); ok && rep == nil {
		rep, _ = e.Result.(*doctorReport)
	}
	if rep == nil {
		return res, warnings, runErr
	}
	body, err := json.Marshal(rep)
	if err != nil {
		return nil, warnings, err
	}
	path, n, err := files.SaveJSON(target, workspace, body, "--save-json target")
	if err != nil {
		e := *output.Classify(err)
		e.Result = rep
		return nil, warnings, &e
	}
	rep.SavedJSON = &savedJSON{Path: path, Bytes: n}
	return res, warnings, runErr
}

// errorText is an error's message and its hint.
func errorText(err error) string {
	e := output.Classify(err)
	if e.Hint != "" {
		return e.Message + " " + e.Hint
	}
	return e.Message
}

// loginFix is the fix of a check that failed with err: the login recovery
// command the error itself carries, which names the profile and the
// region. An error without one (a login replaced while doctor ran, whose
// way on is another run or a check of the account first; a login on a site
// the command cannot name) gets no fix: a login guessed from another read
// could overwrite the wrong one.
func loginFix(err error) string {
	if e := output.Classify(err); e.Recovery != nil && e.Recovery.Action == "login" {
		return e.Recovery.Command
	}
	return ""
}

func configDirCheck(inv *Invocation) doctorCheck {
	c := doctorCheck{ID: "config_dir"}
	dir, err := auth.ConfigDir(inv.Getenv)
	if err != nil {
		c.Status, c.Detail = checkFail, errorText(err)
		return c
	}
	st, err := os.Stat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		// doctor does not create it; a login does, inside the nearest path
		// that is there, which must take a new file. Lstat stops at a
		// broken symbolic link (dir itself or a parent): a login cannot
		// create a directory where it is.
		parent := dir
		for {
			if _, err := os.Lstat(parent); !errors.Is(err, fs.ErrNotExist) || filepath.Dir(parent) == parent {
				break
			}
			parent = filepath.Dir(parent)
		}
		if err := writable(parent); err != nil {
			c.Status, c.Detail = checkFail, fmt.Sprintf("%s does not exist yet, and meshy auth login cannot create it: %s is not writable: %v", dir, parent, err)
		} else {
			c.Status, c.Detail = checkOK, dir+" does not exist yet; meshy auth login creates it"
		}
	case err != nil:
		c.Status, c.Detail = checkFail, err.Error()
	case !st.IsDir():
		c.Status, c.Detail = checkFail, dir+" is not a directory"
	default:
		if err := writable(dir); err != nil {
			c.Status, c.Detail = checkFail, fmt.Sprintf("%s is not writable: %v", dir, err)
		} else {
			c.Status, c.Detail = checkOK, dir+" is a writable directory"
		}
	}
	return c
}

// writable creates and removes a file in dir: permission bits do not say
// it on every system (Windows ACLs, read-only mounts).
func writable(dir string) error {
	f, err := os.CreateTemp(dir, ".meshy-doctor-*")
	if err != nil {
		return err
	}
	name := f.Name()
	f.Close()
	return os.Remove(name)
}

func siteSource(from string) string {
	switch from {
	case auth.BaseURLFlag, auth.BaseURLEnv, auth.RegionEnv, auth.HostRegionEnv:
		return "from " + from
	case "profile":
		return "the region of the stored login in use"
	}
	return "the default"
}

// credentialCheck finds the credential a request would carry, without
// refreshing it: its first read pins the stored login in use to site, for
// the checks and the balance read that follow.
func credentialCheck(ctx context.Context, inv *Invocation, site *auth.Site) doctorCheck {
	c := doctorCheck{ID: "credential"}
	r := inv.Auth()
	cred, err := r.PeekAt(ctx, site)
	if err != nil {
		// AuthRequired is the error of no usable credential (no active
		// login, or a stored placeholder key), as opposed to one that is
		// there and cannot be used. The detail carries its hint, which
		// says where to sign in; there is no fix: a login guessed here
		// could replace a working one.
		if e := output.Classify(err); e.Code == output.CodeAuth && e.Message == auth.AuthRequired().Message {
			c.Status, c.Detail = checkWarn, "no credential: API commands need a login or an API key (MESHY_API_KEY, --api-key-file). "+e.Hint
			return c
		}
		c.Status, c.Detail, c.Fix = checkFail, errorText(err), loginFix(err)
		return c
	}
	c.Status = checkOK
	switch cred.Source {
	case auth.SourceEnv:
		c.Detail = auth.APIKeyEnv + " (an API key) is in effect"
	case auth.SourceEnvFile:
		c.Detail = fmt.Sprintf("%s from --api-key-file %s (an API key) is in effect", auth.APIKeyEnv, absPath(inv.Globals.APIKeyFile))
	case auth.SourceHost:
		c.Detail = auth.HostCredentialEnv + ", from the host app, is in effect"
	default:
		c.Detail = fmt.Sprintf("the stored login %q (%s) is in effect", cred.Profile, cred.Kind)
	}
	if store, err := r.Store(site.BaseURL); err == nil && cred.Source != auth.SourceFile {
		if f, _ := store.Read(); f != nil && len(f.Profiles) > 0 {
			c.Detail += fmt.Sprintf("; it takes priority over the stored login(s) %s", strings.Join(f.ProfileNames(), ", "))
		}
	}
	return c
}

// keyStoreCheck checks that the stored login in use opens. Its fix signs
// that login in again, from the same read (auth.Resolver.Relogin: with its
// profile and region), when the command can be run as it is; otherwise the
// detail says what to set first. Once a refresh of a plain-text login
// cannot be written back, its detail says to fix that first, and it has no
// fix (unwritable).
func keyStoreCheck(ctx context.Context, inv *Invocation, site *auth.Site) doctorCheck {
	c := doctorCheck{ID: "key_store"}
	platform := auth.PlatformKeyStore(inv.Getenv, runtime.GOOS)
	r := inv.Auth()
	store, err := r.Store(site.BaseURL)
	if err != nil {
		c.Status, c.Detail = checkFail, errorText(err)
		return c
	}
	f, err := store.Read()
	if err != nil {
		// No fix: a login reads the file first, and stops at the same error.
		c.Status, c.Detail = checkFail, errorText(err)
		return c
	}
	var name string
	var p *auth.Profile
	if f != nil {
		name = cmp.Or(inv.Globals.Profile, f.ActiveProfile)
		p = f.Profiles[name]
	}
	if p == nil {
		c.Status, c.Detail = checkSkipped, fmt.Sprintf("no stored login in %s; the OS key store here is %s", store.Path, platform)
		return c
	}
	relogin, hint := r.Relogin(site.BaseURL, name, p)
	switch {
	case p.APIKey != "" || p.AccessToken != "" || p.RefreshToken != "":
		// Only the credentials file of a release before 0.8, read while
		// the v2 file does not exist, holds secrets in the clear.
		c.Status, c.Detail, c.Fix = checkWarn,
			fmt.Sprintf("the stored login %q is in plain text, in the credentials file a release before 0.8 wrote; sign in again to move it, encrypted, to %s", name, store.Path), relogin
		if relogin == "" {
			c.Detail += ". " + hint
		}
		c.unwritable = fmt.Sprintf("the stored login %q is in plain text, in the credentials file a release before 0.8 wrote; first fix what kept %s from being written (see api), then sign in again to move it there, encrypted. %s", name, store.Path, hint)
		c.moved = fmt.Sprintf("the stored login %q is now in %s, but the credentials file a release before 0.8 wrote could not be deleted (see api): delete it by hand, since it may still hold the login in plain text", name, store.Path)
	case p.NeedsLoginAt != 0 || p.Secret == "":
		c.Status, c.Detail = checkSkipped, fmt.Sprintf("the stored login %q holds no token: it needs a new login (see credential)", name)
	default:
		if _, err := r.OpenSecrets(ctx, site.BaseURL, store, name, p); err != nil {
			c.Status, c.Detail, c.Fix = checkFail, errorText(err), loginFix(err)
		} else {
			c.Status, c.Detail = checkOK, fmt.Sprintf("the stored login %q opens with its %s key", name, auth.SealedIn(p.Secret))
		}
	}
	return c
}

func workspaceCheck(inv *Invocation) doctorCheck {
	c := doctorCheck{ID: "workspace"}
	ws := inv.Globals.Workspace
	if ws == "" {
		c.Status, c.Detail = checkSkipped, "--workspace not given"
		return c
	}
	abs := absPath(ws)
	st, err := os.Stat(abs)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		c.Status, c.Detail = checkWarn, abs+" does not exist yet; the first command that saves files there creates it, if its nearest existing parent takes a new directory"
	case err != nil:
		c.Status, c.Detail = checkFail, err.Error()
	case !st.IsDir():
		c.Status, c.Detail = checkFail, abs+" is not a directory"
	default:
		if err := writable(abs); err != nil {
			c.Status, c.Detail = checkFail, fmt.Sprintf("%s is not writable: %v", abs, err)
		} else {
			c.Status, c.Detail = checkOK, abs+" is a writable directory"
		}
	}
	return c
}

// envFilesCheck names the .env files in the working directory: the CLI
// never reads one unless --api-key-file names it, and a key left in one is
// a common reason for "no credential".
// agentCheck names the agent the User-Agent of API requests to Meshy will
// carry, and the variable that decided it; values are never shown.
func agentCheck(d agent.Detection) doctorCheck {
	c := doctorCheck{ID: "agent", Status: checkOK}
	if d.Override == agent.OverrideNone {
		c.Detail = "agent detection is off (MESHY_CLI_AGENT=none)"
		return c
	}
	found := "no AI agent detected; requests name none"
	if d.Agent != nil {
		found = fmt.Sprintf("API requests to Meshy name the agent %q (from %s)", d.Token(), d.Agent.Via)
	}
	c.Detail = found
	if d.Override == agent.OverrideInvalid {
		c.Status = checkWarn
		c.Detail = "MESHY_CLI_AGENT is ignored: use lowercase letters, digits, '.' and '-', starting with a letter or digit (at most 32), optionally '/<surface>' of the same (at most 16), or 'none'; " + found
	}
	return c
}

func envFilesCheck() doctorCheck {
	c := doctorCheck{ID: "cwd_env_files", Status: checkOK}
	cwd, err := os.Getwd()
	if err != nil {
		c.Status, c.Detail = checkSkipped, err.Error()
		return c
	}
	var found []string
	for _, name := range []string{".env", ".env.local"} {
		if st, err := os.Stat(filepath.Join(cwd, name)); err == nil && st.Mode().IsRegular() {
			found = append(found, name)
		}
	}
	if len(found) == 0 {
		c.Detail = fmt.Sprintf("no .env or .env.local in %s (none is read automatically)", cwd)
	} else {
		c.Detail = fmt.Sprintf("%s in %s: not read; pass --api-key-file <file> to use one", strings.Join(found, ", "), cwd)
	}
	return c
}

// oauthCheck reads the OAuth metadata as auth login does, and sends
// nothing else: a device authorization request would start a login, so
// the endpoints it names are not called. A site without a device login is
// told to use an API key; once a refresh cannot be written back, saving one
// comes after fixing that (unwritable).
func oauthCheck(ctx context.Context, r *auth.Resolver, baseURL string) doctorCheck {
	c := doctorCheck{ID: "oauth"}
	ep, err := r.Discover(ctx, baseURL)
	switch {
	case err != nil:
		c.Status, c.Detail = checkFail, errorText(err)
	case ep.DeviceAuthorization == "":
		c.Status, c.Detail = checkFail, fmt.Sprintf("%s offers no device login, so meshy auth login cannot sign in there. %s", ep.Issuer, auth.UseAPIKeyHint)
		// auth login --with-key writes the credentials file too.
		c.unwritable = fmt.Sprintf("%s offers no device login, so meshy auth login cannot sign in there. Use an API key instead: export MESHY_API_KEY; saving one with meshy auth login --with-key comes after what kept the credentials file from being written is fixed (see api)", ep.Issuer)
	default:
		c.Status, c.Detail = checkOK, fmt.Sprintf("the OAuth metadata of %s names the device and token endpoints meshy auth login uses (not called by this check)", ep.Issuer)
		if ep.Revocation == "" {
			c.Detail += "; it names no revocation endpoint, so meshy auth logout cannot revoke a login made there"
		}
	}
	return c
}

// balanceCheck reads the balance as balance get does: through the
// executor, with the credential (refreshed when it has expired) and the
// retries any read gets. It reads at site with the login the checks above
// pinned to it, not a new read of the credentials file.
func balanceCheck(ctx context.Context, inv *Invocation, site *auth.Site) (doctorCheck, []output.Warning, error) {
	c := doctorCheck{ID: "api"}
	// Hand-written, like make: the catalog it was built with.
	cat, err := catalog.Load()
	if err != nil {
		return c, nil, err
	}
	bal := cat.Find([]string{"balance", "get"})
	if bal == nil {
		return c, nil, errors.New("doctor: no balance get command")
	}
	req := catalog.Request{Path: map[string]string{}, Query: map[string]any{}, Header: map[string]any{}, Body: map[string]any{}}
	x := newExecutor(inv)
	x.Base = func() (string, error) { return site.BaseURL, nil }
	x.Credentials = storedCredentials{inv.Auth(), func() (*auth.Site, error) { return site, nil }}
	res, warnings, err := x.Run(ctx, bal, req, exec.Options{})
	if err != nil {
		c.Status, c.Detail, c.Fix = checkFail, errorText(err), loginFix(err)
		return c, warnings, err
	}
	c.Status, c.Detail = checkOK, "GET /v2/balance answered"
	if raw, ok := res.(json.RawMessage); ok {
		var b struct {
			Balance *json.Number `json:"balance"`
		}
		if json.Unmarshal(raw, &b) == nil && b.Balance != nil {
			c.Detail += fmt.Sprintf(": %s credits", *b.Balance)
		}
	}
	return c, warnings, nil
}
