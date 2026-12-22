package auth

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// Environment variables the resolution reads; the names are those of the
// 0.x releases.
const (
	APIKeyEnv  = "MESHY_API_KEY"
	RegionEnv  = "MESHY_REGION"
	BaseURLEnv = "MESHY_BASE_URL_V2"
	// A host app that runs the CLI in a sandbox which cannot write the
	// credential store (DeepSeek Harness) hands every call a current
	// credential, used as is: never refreshed or stored here.
	HostCredentialEnv = "DSH_MESHY_CREDENTIAL"
	HostRegionEnv     = "DSH_MESHY_REGION"
	HostSubjectEnv    = "DSH_MESHY_SUBJECT"
)

// BaseURLFlag is the global flag that names the v2 API base in place of
// BaseURLEnv, which it overrides: a command the CLI prints carries it, since
// a variable set for one command does not reach the shell that runs it.
const BaseURLFlag = "--base-url-v2"

// LoginHint is how to get a stored credential.
const LoginHint = "Run: meshy auth login  (or export MESHY_API_KEY)"

// placeholderKeys count as unset: CI relies on MESHY_API_KEY="" meaning
// "use the stored login".
var placeholderKeys = map[string]bool{"": true, "YOUR_MESHY_API_KEY_HERE": true}

// An OAuth access token is a JWT: three base64url segments joined by dots.
// An API key (msy_...) has no dot.
var jwtShape = regexp.MustCompile(`^[\w-]+\.[\w-]+\.[\w-]+$`)

// Region is one of Meshy's two sites; they share accounts and differ only in
// their hosts.
type Region string

// Regions.
const (
	RegionGlobal Region = "global"
	RegionCN     Region = "cn"
)

var regionAPI = map[Region]string{RegionGlobal: "https://api.meshy.ai", RegionCN: "https://api.meshy.cn"}

// ParseRegion reads a region named by source (a flag or variable).
func ParseRegion(raw, source string) (Region, error) {
	if r := Region(raw); r == RegionGlobal || r == RegionCN {
		return r, nil
	}
	return "", output.Errorf(output.CodeUsage, "%s must be global or cn, got '%s'", source, raw)
}

// RegionBaseURL is the default v2 API base of a region.
func RegionBaseURL(r Region) string { return regionAPI[r] + "/openapi/v2" }

// Source is where the credential in use came from.
type Source string

// Credential sources, in the order they are tried.
const (
	SourceEnv     Source = "env"
	SourceEnvFile Source = "env-file"
	SourceHost    Source = "host"
	SourceFile    Source = "file"
)

// Credential is what a request is sent with, and where it came from.
type Credential struct {
	// Token is the bearer token: an API key or an OAuth access token.
	Token  string
	Kind   Kind
	Source Source
	// Profile is the stored profile, when Source is SourceFile.
	Profile string
	// ExpiresAt is when a stored OAuth access token expires, in Unix epoch
	// milliseconds; 0 when unknown.
	ExpiresAt int64
	// Subject is the account the credential belongs to (a stored OAuth
	// profile's user id, or the host's DSH_MESHY_SUBJECT), when known.
	Subject string
	// LoginID identifies a stored OAuth login across token refreshes.
	LoginID string
}

// Resolver finds the API base and the credential of one invocation, from
// the environment, --profile and --api-key-file.
type Resolver struct {
	Getenv func(string) string
	// Profile is --profile: the stored profile to use instead of the active
	// one.
	Profile string
	// APIKeyFile is --api-key-file.
	APIKeyFile string
	// BaseURLArg is --base-url-v2: the v2 API base, as BaseURLEnv names
	// it, which it overrides.
	BaseURLArg string
	Keyring    *Keyring
	// HTTPClient sends the OAuth requests (login, refresh, revocation);
	// nil is a client that follows no redirect and goes through the proxy
	// Getenv names.
	HTTPClient *http.Client
	// UserInfoTimeout bounds a userinfo request (GetUserInfo); 0 is
	// userInfoTimeout. Tests shorten it.
	UserInfoTimeout time.Duration
	// Now and Sleep replace the clock when set (tests).
	Now   func() time.Time
	Sleep func(context.Context, time.Duration) error
}

// oauthClient sends the OAuth requests: HTTPClient, or one through the
// proxy r.Getenv names.
func (r *Resolver) oauthClient() *http.Client {
	if r.HTTPClient != nil {
		return r.HTTPClient
	}
	return defaultOAuthClient(r.Getenv)
}

func (r *Resolver) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Resolver) sleep(ctx context.Context, d time.Duration) error {
	if r.Sleep != nil {
		return r.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (r *Resolver) log() *slog.Logger { return r.Keyring.logger() }

// NewResolver returns a resolver with its own keyring.
func NewResolver(getenv func(string) string, profile, apiKeyFile string) *Resolver {
	return &Resolver{Getenv: getenv, Profile: profile, APIKeyFile: apiKeyFile, Keyring: &Keyring{Getenv: getenv}}
}

func (r *Resolver) hostCredential() string {
	c := strings.TrimSpace(r.Getenv(HostCredentialEnv))
	if placeholderKeys[c] {
		return ""
	}
	return c
}

// Site is the API base of one run, and the read of the credentials file
// that chose it. The run's stored credential comes from that same read
// (ResolveAt), so a login another process makes meanwhile cannot pair one
// profile's site with another profile's credential.
type Site struct {
	// BaseURL is the v2 API base.
	BaseURL string
	// From says what chose it: BaseURLFlag, BaseURLEnv, RegionEnv,
	// HostRegionEnv, "profile" (the region of the stored login in use) or
	// "default".
	From string
	// read is set when choosing the base read the production credentials
	// file: file is what it held (nil when nothing) and readErr why it
	// could not be read, which resolving the credential reports.
	read    bool
	store   *Store
	file    *File
	readErr error

	mu sync.Mutex
	// used is set once the run's first credential came from that read; pin
	// is that credential when it was a stored profile.
	used bool
	pin  *Credential
}

// Profile is the stored profile the run's credentials come from: the one
// its first credential came from, which later ones keep to even when
// another profile became active meanwhile. It is "" before the first
// credential, and when that one did not come from a stored profile.
func (s *Site) Profile() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pin == nil {
		return ""
	}
	return s.pin.Profile
}

// Kind is the kind of credential the profile of Profile held when the run's
// first credential came from it: an API key or a login. It is "" when
// Profile is.
func (s *Site) Kind() Kind {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pin == nil {
		return ""
	}
	return s.pin.Kind
}

// Site chooses the v2 API base of a run: --base-url-v2 or MESHY_BASE_URL_V2
// when set, else the site of MESHY_REGION, else of a host credential's
// region, else of the profile in use in the production file (the one
// --profile names, or the active one), else global.
func (r *Resolver) Site() (*Site, error) {
	if explicit, from, err := r.explicitBaseURL(); err != nil {
		return nil, err
	} else if explicit != "" {
		return &Site{BaseURL: explicit, From: from}, nil
	}
	if raw := strings.TrimSpace(r.Getenv(RegionEnv)); raw != "" {
		region, err := ParseRegion(raw, RegionEnv)
		if err != nil {
			return nil, err
		}
		return &Site{BaseURL: RegionBaseURL(region), From: RegionEnv}, nil
	}
	if raw := strings.TrimSpace(r.Getenv(HostRegionEnv)); raw != "" && r.hostCredential() != "" {
		region, err := ParseRegion(raw, HostRegionEnv)
		if err != nil {
			return nil, err
		}
		return &Site{BaseURL: RegionBaseURL(region), From: HostRegionEnv}, nil
	}
	site := &Site{BaseURL: RegionBaseURL(RegionGlobal), From: "default"}
	file, err := CredentialsPath(r.Getenv, "")
	if err != nil {
		// Without a home directory only a credential from the environment
		// can work; its base is the default.
		return site, nil
	}
	// The production file is also the file of either production base.
	site.read, site.store = true, &Store{Path: file, Keyring: r.Keyring}
	site.file, site.readErr = site.store.Read()
	if f := site.file; f != nil {
		if p := f.Profiles[cmp.Or(r.Profile, f.ActiveProfile)]; p != nil && p.Region == string(RegionCN) {
			site.BaseURL, site.From = RegionBaseURL(RegionCN), "profile"
		}
	}
	return site, nil
}

// BaseURL is the v2 API base of Site.
func (r *Resolver) BaseURL() (string, error) {
	s, err := r.Site()
	if err != nil {
		return "", err
	}
	return s.BaseURL, nil
}

// BaseURLIn is the v2 API base for a region named outright (auth login
// --region): --base-url-v2 or MESHY_BASE_URL_V2 when set, else the region's
// base.
func (r *Resolver) BaseURLIn(region Region) (string, error) {
	if explicit, _, err := r.explicitBaseURL(); explicit != "" || err != nil {
		return explicit, err
	}
	return RegionBaseURL(region), nil
}

// explicitBaseURL is the API base --base-url-v2 names, else
// MESHY_BASE_URL_V2, without trailing slashes, and which of the two it came
// from; "" when neither is set. A value that is not an http(s) URL is a
// usage error, not a fall-back to the default: the base selects the
// credentials file, and a typo must not land on the production login.
func (r *Resolver) explicitBaseURL() (base, from string, err error) {
	raw, from := strings.TrimSpace(r.BaseURLArg), BaseURLFlag
	if raw == "" {
		raw, from = strings.TrimSpace(r.Getenv(BaseURLEnv)), BaseURLEnv
	}
	if raw == "" {
		return "", "", nil
	}
	u, err := url.Parse(raw)
	// A bare ? or # leaves RawQuery and Fragment empty, and a path joined to
	// the base would land after it.
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || strings.ContainsAny(raw, "?#") {
		// The value itself is not echoed: it may carry a password or token.
		return "", "", output.Errorf(output.CodeUsage, "%s must be an http(s) URL such as https://api.meshy.ai/openapi/v2, without credentials, a query or a fragment", from)
	}
	return strings.TrimRight(raw, "/"), from, nil
}

// RegionOf is the region a stored login on baseURL belongs to: cn for the
// China API host, otherwise none.
func RegionOf(baseURL string) Region {
	if u, err := url.Parse(baseURL); err == nil && origin(u) == regionAPI[RegionCN] {
		return RegionCN
	}
	return ""
}

// Store is the credentials file for an API base.
func (r *Resolver) Store(baseURL string) (*Store, error) {
	file, err := CredentialsPath(r.Getenv, baseURL)
	if err != nil {
		return nil, err
	}
	return &Store{Path: file, Keyring: r.Keyring}, nil
}

// Resolve finds the credential to send to baseURL, trying in order:
//
//  1. MESHY_API_KEY
//  2. --api-key-file (only MESHY_API_KEY is read from it)
//  3. a host app's credential (DSH_MESHY_CREDENTIAL)
//  4. the stored profile --profile names, or the active one
//
// The variable comes first on purpose: CI and containers export
// MESHY_API_KEY and must not be overridden by whatever someone once logged
// into on that machine. An --api-key-file is checked even when the variable
// wins: naming a broken file is a mistake worth hearing about.
//
// A --profile is an instruction to use that stored profile, so when one of
// the sources above it supplies the credential instead, Resolve refuses
// (usage) rather than send the request as another account.
//
// Resolve only reads: a stored OAuth login is returned as it is, never
// refreshed. ResolveAt is what a run that sends requests uses.
func (r *Resolver) Resolve(ctx context.Context, baseURL string) (*Credential, error) {
	return r.resolve(ctx, &Site{BaseURL: baseURL}, false, nil)
}

// ResolveAt is the credential a run sends to site, as Resolve finds it. The
// run's first credential comes from the read of the credentials file that
// chose site, so that the two belong to one profile. Later ones come from a
// new read, which must still hold that stored login: refreshed meanwhile is
// fine, removed or replaced by another login is an auth error. A stored
// OAuth login whose access token is due is refreshed first (refresh.go).
func (r *Resolver) ResolveAt(ctx context.Context, site *Site) (*Credential, error) {
	return r.resolveAt(ctx, site, true)
}

// PeekAt is ResolveAt without the refresh: the credential a request would
// be sent with, for deciding whether one is sent at all.
func (r *Resolver) PeekAt(ctx context.Context, site *Site) (*Credential, error) {
	return r.resolveAt(ctx, site, false)
}

func (r *Resolver) resolveAt(ctx context.Context, site *Site, refresh bool) (*Credential, error) {
	site.mu.Lock()
	defer site.mu.Unlock()
	read := site
	if site.used {
		read = &Site{BaseURL: site.BaseURL}
	}
	c, err := r.resolve(ctx, read, refresh, site.pin)
	if !site.used {
		site.used = true
		if err == nil && c.Source == SourceFile {
			pinned := *c
			site.pin = &pinned
		}
	}
	return c, err
}

func (r *Resolver) resolve(ctx context.Context, site *Site, refresh bool, pin *Credential) (*Credential, error) {
	var envFileKey string
	if r.APIKeyFile != "" {
		var err error
		if envFileKey, err = loadEnvFile(r.APIKeyFile); err != nil {
			return nil, err
		}
	}
	// The credentials file is located only when the stored profile is
	// reached: an API key from the environment works where no home
	// directory is known.
	var c *Credential
	if key := strings.TrimSpace(r.Getenv(APIKeyEnv)); !placeholderKeys[key] {
		c = &Credential{Token: key, Kind: KindAPIKey, Source: SourceEnv}
	} else if r.APIKeyFile != "" {
		key := strings.TrimSpace(envFileKey)
		if placeholderKeys[key] {
			return nil, output.Errorf(output.CodeAuth,
				"--api-key-file %s does not define a usable %s (missing, empty or placeholder). Fix the file or drop --api-key-file to use another credential source.",
				r.APIKeyFile, APIKeyEnv)
		}
		c = &Credential{Token: key, Kind: KindAPIKey, Source: SourceEnvFile}
	} else if host := r.hostCredential(); host != "" {
		c = &Credential{Token: host, Kind: KindAPIKey, Source: SourceHost, Subject: strings.TrimSpace(r.Getenv(HostSubjectEnv))}
		if jwtShape.MatchString(host) {
			c.Kind = KindOAuth
		}
	}
	if c != nil {
		if r.Profile != "" {
			return nil, profileOverridden(r.Profile, c.Source)
		}
		return c, nil
	}
	store, f, err := r.siteFile(site)
	if err != nil {
		return nil, err
	}
	return r.stored(ctx, site.BaseURL, store, f, refresh, pin)
}

// siteFile is the credentials file of site and what it holds: the read that
// chose the site when there was one, a new read otherwise.
func (r *Resolver) siteFile(site *Site) (*Store, *File, error) {
	if site.read {
		return site.store, site.file, site.readErr
	}
	store, err := r.Store(site.BaseURL)
	if err != nil {
		return nil, nil, err
	}
	f, err := store.Read()
	return store, f, err
}

func profileOverridden(profile string, source Source) *output.Error {
	by := map[Source]string{
		SourceEnv:     APIKeyEnv + " is set",
		SourceEnvFile: "--api-key-file is given",
		SourceHost:    HostCredentialEnv + " is set",
	}[source]
	return output.Errorf(output.CodeUsage,
		"--profile %s cannot be used: %s, and it takes precedence over stored profiles. Drop --profile, or unset that credential to use the profile.",
		profile, by)
}

// selected is the stored profile a run uses: the one --profile names, or
// the active one.
func (r *Resolver) selected(f *File) (string, *Profile) {
	name := r.Profile
	if name == "" && f != nil {
		name = f.ActiveProfile
	}
	if f == nil {
		return name, nil
	}
	return name, f.Profiles[name]
}

func (r *Resolver) stored(ctx context.Context, baseURL string, store *Store, f *File, refresh bool, pin *Credential) (*Credential, error) {
	name, p := r.selected(f)
	if pin != nil {
		// The profile this run already uses, even if another became active.
		name, p = pin.Profile, nil
		if f != nil {
			p = f.Profiles[name]
		}
		if p == nil || p.Kind != pin.Kind || p.LoginID != pin.LoginID || (pin.Subject != "" && p.UserID != pin.Subject) {
			return nil, r.loginGone(f, baseURL, name, p, sameAccount(pin.Kind, pin.Subject, p))
		}
	}
	if p == nil && r.Profile != "" {
		return nil, &output.Error{Code: output.CodeAuth,
			Message: fmt.Sprintf("No stored profile named '%s' in %s. Known: %s", r.Profile, store.Path, knownProfiles(f)),
			Hint:    r.signInHint(baseURL, r.Profile),
		}
	}
	if p == nil {
		return nil, r.authRequired(baseURL, name, nil)
	}
	if p.NeedsLoginAt != 0 {
		return nil, r.needsLoginError(baseURL, name, p)
	}
	secrets, err := r.OpenSecrets(ctx, baseURL, store, name, p)
	if err != nil {
		return nil, err
	}
	if pin != nil && p.Kind == KindAPIKey && secrets.APIKey != pin.Token {
		// An API key names no account: another one may be anyone's.
		return nil, r.loginGone(f, baseURL, name, p, false)
	}
	if refresh && p.Kind == KindOAuth && refreshDue(p, secrets.AccessToken, r.now()) {
		return r.refresh(ctx, baseURL, store, name, p, secrets)
	}
	c := credentialOf(name, p, secrets)
	if placeholderKeys[c.Token] {
		return nil, r.authRequired(baseURL, name, p)
	}
	return c, nil
}

// OpenSecrets opens the secrets of the stored login p (profile name), read
// from the credentials file of siteBase, as Store.Secrets does. When they
// cannot be opened, the error says how to sign in again as that login, on
// its own site (relogin), instead of a bare meshy auth login.
func (r *Resolver) OpenSecrets(ctx context.Context, siteBase string, store *Store, name string, p *Profile) (Secrets, error) {
	s, err := store.Secrets(ctx, p)
	if e, ok := errors.AsType[*output.Error](err); ok && e.Code == output.CodeAuth {
		command, hint := r.relogin(siteBase, name, p)
		out := *e
		out.Hint = unlockHint + hint
		out.Recovery = &output.Recovery{Action: "login", Command: command}
		return s, &out
	}
	return s, err
}

// credentialOf is the credential a stored profile holds.
func credentialOf(name string, p *Profile, secrets Secrets) *Credential {
	c := &Credential{Kind: KindAPIKey, Source: SourceFile, Profile: name, Token: secrets.APIKey}
	if p.Kind != KindAPIKey {
		c.Kind, c.Token = KindOAuth, secrets.AccessToken
		c.ExpiresAt, c.Subject, c.LoginID = p.ExpiresAt, p.UserID, p.LoginID
	}
	return c
}

// ErrLoginChanged is in the chain of the error for a stored login that was
// removed, or replaced by another one, while a command ran.
var ErrLoginChanged = errors.New("the stored login changed while the command ran")

// ErrSameAccountLogin is also in that chain when the profile now holds a
// login of the same account, which a run that names the profile (--profile)
// sends to the same site: that run reads what the first login did, even
// when another profile became active meanwhile.
var ErrSameAccountLogin = errors.New("the stored profile holds a new login of the same account, on the same site")

// loginGone is the error for the stored login name that was removed, or
// replaced by p, after the run that sends to siteBase started using it; f
// is the credentials file as read now. A login would be wrong (without
// --profile it writes the default profile and makes it the active one):
// the way on is another run. As far as this read can tell, that run is the
// same one only when it takes name again (the profile --profile names,
// else the one f makes active), p holds a login of the same account
// (sameAccount), and it sends to the same site. Anything else (another
// account, a removed profile, another profile made active, the same account
// signed in on the other site) could pay with another account or miss the
// task, and is for a person to check first. Only another profile made
// active still leaves a run that names name as the same one: the chain
// then holds ErrSameAccountLogin, for a caller that prints such a command,
// and the hint stays. Whatever changes after this read, this error cannot
// see.
func (r *Resolver) loginGone(f *File, siteBase, name string, p *Profile, sameAccount bool) *output.Error {
	e := &output.Error{
		Code:    output.CodeAuth,
		Message: fmt.Sprintf("the login stored as profile '%s' was removed or replaced by another login while this command ran", name),
		Err:     ErrLoginChanged,
	}
	if sameAccount && r.nextSite(p) == siteBase {
		e.Err = errors.Join(ErrLoginChanged, ErrSameAccountLogin)
		if next, _ := r.selected(f); next == name {
			e.Hint = fmt.Sprintf("Run the command again: profile '%s' now holds a new login of the same account.", name)
			e.Retryable, e.Recovery = true, &output.Recovery{Action: "retry"}
			return e
		}
	}
	status, quote := "meshy auth status", ""
	if r.Profile != "" {
		status += " --profile " + r.Profile
		_, quote = loginCommand(r.Profile)
	}
	e.Hint = fmt.Sprintf("Another run may use another account or site: check which it would use (%s%s), and run the command again only if that is the account to use.", status, quote)
	return e
}

// nextSite is the API base another run takes with the stored profile p, as
// Site chooses it: --base-url-v2, MESHY_BASE_URL_V2 or MESHY_REGION when
// set (they hold for this run too), else the region p is stored for.
func (r *Resolver) nextSite(p *Profile) string {
	if explicit, _, err := r.explicitBaseURL(); explicit != "" || err != nil {
		return explicit
	}
	if raw := strings.TrimSpace(r.Getenv(RegionEnv)); raw != "" {
		return RegionBaseURL(Region(raw))
	}
	if p != nil && p.Region == string(RegionCN) {
		return RegionBaseURL(RegionCN)
	}
	return RegionBaseURL(RegionGlobal)
}

// sameAccount reports whether the stored profile p holds an OAuth login of
// the account a run's first login (kind, subject: its user id) belonged
// to. Nothing else can be told apart: an API key names no account.
func sameAccount(kind Kind, subject string, p *Profile) bool {
	return p != nil && kind == KindOAuth && p.Kind == KindOAuth && subject != "" && p.UserID == subject
}

// NeedsLogin is a stored login the server stopped accepting.
type NeedsLogin struct {
	Profile string `json:"profile"`
	// Reason is how the server refused it, such as invalid_grant.
	Reason string `json:"reason"`
	// At is when, in Unix epoch milliseconds.
	At int64 `json:"at"`
}

// NeedsLoginOf is the mark on profile name, or nil when it has none.
func NeedsLoginOf(name string, p *Profile) *NeedsLogin {
	if p == nil || p.NeedsLoginAt == 0 {
		return nil
	}
	return &NeedsLogin{Profile: name, Reason: cmp.Or(p.NeedsLoginReason, "unknown"), At: p.NeedsLoginAt}
}

// needsLoginError is the error for a profile marked as needing a new login,
// read from the credentials file of siteBase.
func (r *Resolver) needsLoginError(siteBase, name string, p *Profile) *output.Error {
	mark := NeedsLoginOf(name, p)
	command, hint := r.relogin(siteBase, name, p)
	return &output.Error{
		Code: output.CodeAuth,
		Message: fmt.Sprintf("The login stored as profile '%s' is no longer accepted (the server answered %s on %s); sign in again.",
			name, mark.Reason, time.UnixMilli(mark.At).UTC().Format(time.RFC3339)),
		Hint:     hint,
		Recovery: &output.Recovery{Action: "login", Command: command},
		Details:  map[string]any{"needs_login": mark, "oauth_error": mark.Reason},
	}
}

func knownProfiles(f *File) string {
	if names := f.ProfileNames(); len(names) > 0 {
		return strings.Join(names, ", ")
	}
	return "(none)"
}

// AuthRequired is the error for "no credential anywhere".
func AuthRequired() *output.Error {
	return &output.Error{
		Code:     output.CodeAuth,
		Message:  "No credentials found. Export MESHY_API_KEY, pass --api-key-file, or log in.",
		Hint:     LoginHint,
		Recovery: &output.Recovery{Action: "login"},
	}
}

// authRequired is AuthRequired for a run on siteBase whose selected profile
// name holds no usable credential: p, a stored profile with a placeholder
// key, is signed in again as itself (relogin, which keeps its region);
// with no stored profile, the hint signs in where this run looks for the
// login, and no command is named: nothing says which region that is.
func (r *Resolver) authRequired(siteBase, name string, p *Profile) *output.Error {
	e := AuthRequired()
	if p != nil {
		command, hint := r.relogin(siteBase, name, p)
		e.Hint, e.Recovery = hint, &output.Recovery{Action: "login", Command: command}
		return e
	}
	e.Hint = r.signInHint(siteBase, name)
	return e
}

// signInHint is how to sign in as profile name ("" is the default one) for
// a run on siteBase. On a site other than production, the login lands where
// this run looks for it only while MESHY_BASE_URL_V2 stays as it is.
func (r *Resolver) signInHint(siteBase, name string) string {
	login, quote := loginCommand(cmp.Or(name, DefaultProfile))
	if IsNonProdBaseURL(siteBase) {
		return fmt.Sprintf("With %s still set to this API base, run: %s%s  (or export MESHY_API_KEY)", BaseURLEnv, login, quote)
	}
	return fmt.Sprintf("Run: %s%s  (or export MESHY_API_KEY)", login, quote)
}
