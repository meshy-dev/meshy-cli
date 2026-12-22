package cmd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	osexec "os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/meshy-dev/meshy-cli/internal/auth"
	"github.com/meshy-dev/meshy-cli/internal/catalog"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

// Auth is the credential resolution of this invocation: the environment,
// --profile and --api-key-file, with one keyring for the whole run.
func (inv *Invocation) Auth() *auth.Resolver {
	if inv.auth == nil {
		inv.auth = auth.NewResolver(inv.Getenv, inv.Globals.Profile, inv.Globals.APIKeyFile)
		inv.auth.Keyring.Log = inv.Log
		configureResolver(inv.auth)
	}
	return inv.auth
}

// site is the API base of this run and the read of the credentials file
// that chose it (auth.Site), made on the first call. The executors
// newExecutor builds for the run share it.
func (inv *Invocation) site() func() (*auth.Site, error) {
	if inv.runSite == nil {
		inv.runSite = sync.OnceValues(inv.Auth().Site)
	}
	return inv.runSite
}

// adoptSite makes the run's site the one its catalog was chosen for
// (runCatalog.runSite): the executors send to that API base with the
// credential of the same read of the credentials file, and Auth is the
// resolver that read it. A run without a run catalog (tests) reads its
// site on first use, as site does. executeCatalog chose the site for the
// --profile and --base-url-v2 the flags parse (parsedSiteFlags); a run
// whose flags parsed others fails rather than send to a site its catalog is
// not for.
func (inv *Invocation) adoptSite() error {
	rc := inv.catalog
	if rc == nil || rc.resolver == nil {
		return nil
	}
	if inv.Globals.Profile != rc.profile {
		return output.Errorf(output.CodeUsage, "--profile reads as %q, but the run's site was chosen for %q; give it as --profile=<name>", inv.Globals.Profile, rc.profile)
	}
	if inv.Globals.BaseURL != rc.baseURL {
		// Neither value is echoed: a base may carry a password or token.
		return output.Errorf(output.CodeUsage, "--%s reads otherwise than the run's site was chosen for; give it as --%s=<url>", flagBaseURL, flagBaseURL)
	}
	r := rc.resolver
	r.APIKeyFile = inv.Globals.APIKeyFile
	r.Keyring.Log = inv.Log
	inv.auth = r
	inv.runSite = func() (*auth.Site, error) { return rc.site, rc.siteErr }
	return nil
}

// storedProfile is the stored profile this run's credentials come from
// (auth.Site.Profile) and the kind of credential it held (auth.Site.Kind):
// "" before the run resolved a credential, or when it did not come from a
// stored profile.
func (inv *Invocation) storedProfile() (string, auth.Kind) {
	s, err := inv.runSiteOf()
	if err != nil {
		return "", ""
	}
	return s.Profile(), s.Kind()
}

// runSiteOf is the run's site once something of the run read it, else an
// error: what the run printed must describe the site it used, not one read
// now.
func (inv *Invocation) runSiteOf() (*auth.Site, error) {
	if inv.runSite == nil {
		return nil, errors.New("the run read no site")
	}
	return inv.runSite()
}

// configureResolver adjusts the resolver of a run; tests replace it.
var configureResolver = func(*auth.Resolver) {}

func newAuthCommand() *cobra.Command {
	c := &cobra.Command{
		Use:   "auth",
		Short: "Manage stored credentials (login, status, logout), and ask whose they are (whoami)",
		Long: "Manage the logins stored in the credentials file (~/.config/meshy/credentials.v2.json,\n" +
			"credentials.v2.dev.json for a non-production MESHY_BASE_URL_V2 or --base-url-v2). The 0.8 releases\n" +
			"read and write the same file, so a login made by either works for both. To use one\n" +
			"OAuth login from both at the same time, use 0.8.8 or later: earlier 0.8 releases refresh\n" +
			"it on every command, and 0.8.0 sends its refresh outside the lock both share, which can\n" +
			"end the login.",
	}
	c.AddCommand(newAuthLoginCommand(), newAuthStatusCommand(), newAuthLogoutCommand(), newAuthWhoamiCommand())
	return c
}

// authStore is the credentials file of this invocation's API base.
func authStore(inv *Invocation) (*auth.Store, string, error) {
	r := inv.Auth()
	baseURL, err := r.BaseURL()
	if err != nil {
		return nil, "", err
	}
	store, err := r.Store(baseURL)
	return store, baseURL, err
}

type loginResult struct {
	Status          string    `json:"status"`
	Profile         string    `json:"profile"`
	ActiveProfile   string    `json:"active_profile"`
	Kind            auth.Kind `json:"kind"`
	Credential      string    `json:"credential"`
	CredentialsFile string    `json:"credentials_file"`
	// Account and ExpiresAt are set for an OAuth login: whose it is, when
	// the server says, and when its access token expires (it is refreshed
	// as commands need it).
	Account   json.RawMessage `json:"account,omitempty"`
	ExpiresAt int64           `json:"expires_at,omitempty"`
}

// NoBrowserEnv set to any value keeps auth login from opening a browser.
const NoBrowserEnv = "MESHY_CLI_NO_BROWSER"

func newAuthLoginCommand() *cobra.Command {
	var withKey, region string
	c := &cobra.Command{
		Use:   "login",
		Short: "Sign in through the browser with a device code, or store an API key (--with-key)",
		Long: "Sign in to Meshy and store the login as the profile --profile names (default \"default\"),\n" +
			"making it the active profile.\n\n" +
			"Without --with-key the CLI signs in with a device code: it prints a link and a code on\n" +
			"stderr and waits until the code is approved in a browser, for as long as the code is valid\n" +
			"(about 10 minutes). In a terminal it also opens the link (" + NoBrowserEnv + "=1 to never);\n" +
			"without one (an agent, CI, SSH) it only prints them: approve them in any browser. The\n" +
			"login is refreshed as commands need it.\n\n" +
			"--with-key stores an API key instead, sealed under the OS key store. --region cn signs in\n" +
			"on the China site, and later commands default to it.",
		Args: cobra.NoArgs,
	}
	c.Flags().StringVar(&withKey, "with-key", "", "store this API key (msy_...) instead of signing in through the browser")
	c.Flags().StringVar(&region, "region", "", "global or cn (China site); remembered for later commands (default: MESHY_REGION, else the stored one)")
	c.RunE = RunE(func(ctx context.Context, inv *Invocation, _ []string) (any, []output.Warning, error) {
		key := strings.TrimSpace(withKey)
		if c.Flags().Changed("with-key") && key == "" {
			return nil, nil, output.Errorf(output.CodeUsage, "--with-key requires a non-empty API key (msy_...); omit it to sign in through the browser")
		}
		r := inv.Auth()
		var baseURL string
		if region != "" {
			parsed, err := auth.ParseRegion(region, "--region")
			if err != nil {
				return nil, nil, err
			}
			if baseURL, err = r.BaseURLIn(parsed); err != nil {
				return nil, nil, err
			}
		} else {
			// Like 0.x, the region a login is stored for defaults to the
			// active profile's, not to that of the profile being written.
			active := *r
			active.Profile = ""
			var err error
			if baseURL, err = active.BaseURL(); err != nil {
				return nil, nil, err
			}
		}
		store, err := r.Store(baseURL)
		if err != nil {
			return nil, nil, err
		}
		name := cmp.Or(inv.Globals.Profile, auth.DefaultProfile)
		if key != "" {
			f, err := store.SaveProfile(ctx, name, auth.Profile{Kind: auth.KindAPIKey, APIKey: key, Region: string(auth.RegionOf(baseURL))})
			if err != nil {
				return nil, nil, err
			}
			return loginResult{Status: "logged_in", Profile: name, ActiveProfile: f.ActiveProfile, Kind: auth.KindAPIKey,
				Credential: auth.MaskSecret(key), CredentialsFile: store.Path}, nil, nil
		}

		if err := store.CheckWritable(); err != nil {
			return nil, nil, err
		}
		cat, err := inv.catalogAt(baseURL)
		if err != nil {
			return nil, nil, err
		}
		scope, warnings, err := fitLoginScope(cat)
		if err != nil {
			return nil, nil, err
		}
		p, err := r.DeviceLogin(ctx, baseURL, scope, func(prompt auth.DevicePrompt) { showDevicePrompt(inv, prompt) })
		if err != nil {
			return nil, nil, err
		}
		// A new login replaces the whole profile, a mark that it needed one
		// included.
		f, err := store.SaveProfile(ctx, name, *p)
		if err != nil {
			return nil, nil, err
		}
		return loginResult{Status: "logged_in", Profile: name, ActiveProfile: f.ActiveProfile, Kind: auth.KindOAuth,
			Credential: auth.MaskSecret(p.AccessToken), CredentialsFile: store.Path, Account: p.Account, ExpiresAt: p.ExpiresAt}, warnings, nil
	})
	return c
}

// loginScope is what a login asks for: the identity scopes, so the account
// can be shown, every scope an operation of the catalog needs, and the
// scopes that only change what a response holds (catalog.ResponseScopes),
// such as the one that brings a task's file links.
func loginScope(cat *catalog.Catalog) string {
	return strings.Join(slices.Concat(strings.Fields(auth.IdentityScopes), cat.Scopes, cat.ResponseScopes), " ")
}

// maxLoginScope is the longest scope the authorization server keeps; a
// longer one fails every login.
const maxLoginScope = 512

// fitLoginScope is the login scope of cat, or, when that is longer than the
// authorization server keeps, the built-in catalog's, with a warning naming
// the scopes left out: a spec that lists too many scopes still leaves a
// login that works for the commands the CLI was built with.
func fitLoginScope(cat *catalog.Catalog) (string, []output.Warning, error) {
	scope := loginScope(cat)
	if len(scope) <= maxLoginScope {
		return scope, nil, nil
	}
	builtin, err := catalog.Load()
	if err != nil {
		return "", nil, err
	}
	fit := loginScope(builtin)
	asked := strings.Fields(fit)
	var left []string
	for _, s := range strings.Fields(scope) {
		if !slices.Contains(asked, s) {
			left = append(left, s)
		}
	}
	return fit, []output.Warning{{Code: "scopes_not_requested", Message: fmt.Sprintf(
		"the API commands' scopes come to %d bytes, more than the %d a login can ask for; asked for those of the built-in commands, without %s",
		len(scope), maxLoginScope, strings.Join(left, " "))}}, nil
}

// showDevicePrompt tells the user how to approve a login, on stderr, and
// opens the link in a browser when someone is likely at this terminal.
func showDevicePrompt(inv *Invocation, p auth.DevicePrompt) {
	fmt.Fprintf(inv.Stderr, "To sign in, open %s and enter the code %s\n", p.VerificationURI, p.UserCode)
	if p.VerificationURIComplete != p.VerificationURI {
		fmt.Fprintf(inv.Stderr, "  (or open %s)\n", p.VerificationURIComplete)
	}
	if inv.mayOpenBrowser() && webURL(p.VerificationURIComplete) {
		if err := openBrowser(p.VerificationURIComplete); err != nil {
			inv.Log.Debug("opening the browser failed", "error", err)
		} else {
			fmt.Fprintln(inv.Stderr, "Opened it in your browser.")
		}
	}
	fmt.Fprintf(inv.Stderr, "Waiting for the approval (the code expires in %s)...\n", p.ExpiresIn.Round(time.Minute))
}

// mayOpenBrowser reports whether a browser can be opened for the person
// running the command: stderr is a terminal and nothing says the session
// is headless.
func (inv *Invocation) mayOpenBrowser() bool {
	if !inv.stderrIsTerminal {
		return false
	}
	for _, k := range []string{NoBrowserEnv, "CI", "SSH_CONNECTION", "SSH_TTY"} {
		if inv.Getenv(k) != "" {
			return false
		}
	}
	return runtime.GOOS != "linux" || inv.Getenv("DISPLAY") != "" || inv.Getenv("WAYLAND_DISPLAY") != ""
}

// webURL reports whether u is a web page, the only kind handed to the
// system's opener.
func webURL(u string) bool {
	parsed, err := url.Parse(u)
	return err == nil && (parsed.Scheme == "https" || parsed.Scheme == "http") && parsed.Host != ""
}

// openBrowser opens a URL with the system's default handler, without a
// shell, so nothing in the URL is interpreted; tests replace it.
var openBrowser = func(target string) error {
	var c *osexec.Cmd
	switch runtime.GOOS {
	case "darwin":
		c = osexec.Command("open", target)
	case "windows":
		c = osexec.Command("rundll32", "url.dll,FileProtocolHandler", target)
	default:
		c = osexec.Command("xdg-open", target)
	}
	if err := c.Start(); err != nil {
		return err
	}
	go func() { _ = c.Wait() }()
	return nil
}

type statusResult struct {
	Authenticated   bool            `json:"authenticated"`
	Source          auth.Source     `json:"source"`
	Kind            auth.Kind       `json:"kind"`
	Profile         *string         `json:"profile"`
	Credential      string          `json:"credential"`
	Account         json.RawMessage `json:"account"`
	ExpiresAt       *int64          `json:"expires_at"`
	CredentialsFile string          `json:"credentials_file"`
	BaseURL         string          `json:"base_url"`
	Profiles        []string        `json:"profiles"`
	ActiveProfile   *string         `json:"active_profile"`
	// Token and Subject are set by --show-token; Subject is null when the
	// credential's account is not known.
	Token   string          `json:"token,omitempty"`
	Subject json.RawMessage `json:"subject,omitempty"`
}

// unauthenticatedResult is the result of a status that found no usable
// credential.
type unauthenticatedResult struct {
	Authenticated   bool     `json:"authenticated"`
	CredentialsFile string   `json:"credentials_file"`
	Profiles        []string `json:"profiles"`
	ActiveProfile   *string  `json:"active_profile"`
	// NeedsLogin is set when the profile in use is a login the server
	// stopped accepting.
	NeedsLogin *auth.NeedsLogin `json:"needs_login,omitempty"`
}

func newAuthStatusCommand() *cobra.Command {
	var showToken bool
	c := &cobra.Command{
		Use:   "status",
		Short: "Show which credential is in effect, where it came from and who it belongs to",
		Long: "Show which credential a command would send, where it came from (env, env-file,\n" +
			"host or file), the stored profile and account, and the profiles in the credentials\n" +
			"file. Without a usable credential it fails with code auth (exit 3) and still\n" +
			"reports the file and its profiles; needs_login then says when the server stopped\n" +
			"accepting the stored login. It reads only: an OAuth login is not refreshed here.",
		Args: cobra.NoArgs,
	}
	c.Flags().BoolVar(&showToken, "show-token", false, "also print the credential itself, for a host app that hands it to sandboxed tools")
	c.RunE = RunE(func(ctx context.Context, inv *Invocation, _ []string) (any, []output.Warning, error) {
		store, baseURL, err := authStore(inv)
		if err != nil {
			return nil, nil, err
		}
		// A corrupt file must not stop status from naming the file: that is
		// when the path matters most.
		f, _ := store.Read()
		var active *string
		if f != nil {
			active = &f.ActiveProfile
		}
		cred, err := inv.Auth().Resolve(ctx, baseURL)
		if err != nil {
			if e, ok := errors.AsType[*output.Error](err); ok && e.Code == output.CodeAuth {
				failed := *e
				res := unauthenticatedResult{CredentialsFile: store.Path, Profiles: f.ProfileNames(), ActiveProfile: active}
				if f != nil {
					name := cmp.Or(inv.Globals.Profile, f.ActiveProfile)
					res.NeedsLogin = auth.NeedsLoginOf(name, f.Profiles[name])
				}
				failed.Result = res
				return nil, nil, &failed
			}
			return nil, nil, err
		}
		res := statusResult{Authenticated: true, Source: cred.Source, Kind: cred.Kind, Credential: auth.MaskSecret(cred.Token),
			CredentialsFile: store.Path, BaseURL: baseURL, Profiles: f.ProfileNames(), ActiveProfile: active}
		if cred.Source == auth.SourceFile {
			res.Profile = &cred.Profile
			if f != nil && f.Profiles[cred.Profile] != nil {
				res.Account = f.Profiles[cred.Profile].Account
			}
			if cred.Kind == auth.KindOAuth && cred.ExpiresAt != 0 {
				res.ExpiresAt = &cred.ExpiresAt
			}
		}
		if showToken {
			res.Token = cred.Token
			res.Subject = json.RawMessage("null")
			if subject := cmp.Or(cred.Subject, cred.LoginID); subject != "" {
				res.Subject, _ = json.Marshal(subject)
			}
		}
		return res, nil, nil
	})
	return c
}

type logoutResult struct {
	Status          string   `json:"status"`
	Profile         string   `json:"profile"`
	CredentialsFile string   `json:"credentials_file"`
	Profiles        []string `json:"profiles"`
	ActiveProfile   string   `json:"active_profile"`
	// Revoked are the profiles whose OAuth login was revoked on the server.
	Revoked []string `json:"revoked"`
}

type deleteResult struct {
	Status          string   `json:"status"`
	CredentialsFile string   `json:"credentials_file"`
	Revoked         []string `json:"revoked"`
	// Kept are the profiles another process saved while the logout ran:
	// the file then stays, holding only them.
	Kept []string `json:"kept"`
}

func newAuthLogoutCommand() *cobra.Command {
	var all bool
	c := &cobra.Command{
		Use:   "logout",
		Short: "Sign out: revoke a stored login on the server and remove it from this machine",
		Long: "Remove the profile --profile names, or the active one, from the credentials file of\n" +
			"the current environment; --all deletes the whole file. An OAuth login is revoked on\n" +
			"the server first. When that fails (no network, the site does not offer it) the login\n" +
			"is still removed here, with a revoke_failed warning: it may then stay valid on the\n" +
			"server until it expires. An API key stays valid: revoke it in your Meshy account.\n\n" +
			"A login another process saves while the logout runs is kept: status replaced (for the\n" +
			"profile), or the names in kept (with --all). This covers the credentials file 0.8 and later\n" +
			"share; a pre-0.8 credentials.json is deleted as it is.",
		Args: cobra.NoArgs,
	}
	c.Flags().BoolVar(&all, "all", false, "delete the whole credentials file for this environment")
	c.RunE = RunE(func(ctx context.Context, inv *Invocation, _ []string) (any, []output.Warning, error) {
		store, baseURL, err := authStore(inv)
		if err != nil {
			return nil, nil, err
		}
		if all {
			// A file that cannot be read is still deleted, and nothing in
			// it can be revoked.
			f, readErr := store.Read()
			var names []string
			if f != nil {
				names = f.ProfileNames()
			}
			revoked, warnings, err := revokeProfiles(ctx, inv, store, baseURL, f, names)
			if err != nil {
				return nil, nil, err
			}
			if readErr != nil {
				warnings = append(warnings, output.Warning{Code: "revoke_skipped", Message: fmt.Sprintf(
					"the credentials file could not be read (%s), so no login in it was revoked on the server", output.Classify(readErr).Message)})
			}
			deleted, kept, err := store.DeleteLogins(ctx, f, readErr != nil)
			if err != nil {
				return nil, nil, withWarnings(err, warnings)
			}
			status := "nothing_to_delete"
			switch {
			case len(kept) > 0:
				status = "kept_new_logins"
			case deleted:
				status = "deleted"
			}
			return deleteResult{Status: status, CredentialsFile: store.Path, Revoked: revoked, Kept: append([]string{}, kept...)}, warnings, nil
		}
		f, err := store.Read()
		if err != nil {
			return nil, nil, err
		}
		target := inv.Globals.Profile
		if target == "" && f != nil {
			target = f.ActiveProfile
		}
		target = cmp.Or(target, auth.DefaultProfile)
		revoked, warnings, err := revokeProfiles(ctx, inv, store, baseURL, f, []string{target})
		if err != nil {
			return nil, nil, err
		}
		var read *auth.Profile
		if f != nil {
			read = f.Profiles[target]
		}
		status, after, err := store.RemoveLogin(ctx, target, read)
		if err != nil {
			return nil, nil, withWarnings(err, warnings)
		}
		return logoutResult{Status: status, Profile: target,
			CredentialsFile: store.Path, Profiles: after.ProfileNames(), ActiveProfile: after.ActiveProfile, Revoked: revoked}, warnings, nil
	})
	return c
}

// withWarnings carries the logout's warnings (a revocation that failed) on
// its error: a failure envelope shows only its error's warnings.
func withWarnings(err error, warnings []output.Warning) error {
	if len(warnings) == 0 {
		return err
	}
	e := *output.Classify(err)
	e.Warnings = append(warnings, e.Warnings...)
	return &e
}

// revokeProfiles revokes, on the server, the OAuth logins of the named
// profiles of f before they are removed. A failure is a warning, since the
// logout goes on; only an interruption stops it, before anything is
// removed.
func revokeProfiles(ctx context.Context, inv *Invocation, store *auth.Store, baseURL string, f *auth.File, names []string) ([]string, []output.Warning, error) {
	revoked := []string{}
	var warnings []output.Warning
	if f == nil {
		return revoked, nil, nil
	}
	for _, name := range names {
		p := f.Profiles[name]
		if p == nil {
			continue
		}
		ok, err := inv.Auth().Revoke(ctx, baseURL, store, name, p)
		switch {
		case ctx.Err() != nil:
			return nil, nil, ctx.Err()
		case err != nil:
			e := output.Classify(err)
			msg := fmt.Sprintf("revoking the login of profile '%s' on the server failed (%s); it may stay valid on the server until it expires, or until you revoke it in your Meshy account on the site it came from",
				name, e.Message)
			if e.Recovery != nil && e.Recovery.Action == "login" && e.Hint != "" {
				// How to reach that site again (a login whose site cannot
				// be told).
				msg += ". To use it again: " + e.Hint
			}
			warnings = append(warnings, output.Warning{Code: "revoke_failed", Message: msg})
		case ok:
			revoked = append(revoked, name)
		}
	}
	return revoked, warnings, nil
}
