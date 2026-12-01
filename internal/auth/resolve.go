package auth

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"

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

// LoginHint is how to get a stored credential.
const LoginHint = "Run: meshy auth login --with-key msy_...  (or export MESHY_API_KEY)"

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
	Keyring    *Keyring
}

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

// Region is MESHY_REGION, else the region of a host credential, else the
// region of the profile in use in the production file (the one --profile
// names, or the active one), else global. A production file that cannot be
// read is left for Resolve to report.
func (r *Resolver) Region() (Region, error) {
	if raw := strings.TrimSpace(r.Getenv(RegionEnv)); raw != "" {
		return ParseRegion(raw, RegionEnv)
	}
	if raw := strings.TrimSpace(r.Getenv(HostRegionEnv)); raw != "" && r.hostCredential() != "" {
		return ParseRegion(raw, HostRegionEnv)
	}
	file, err := CredentialsPath(r.Getenv, "")
	if err != nil {
		return RegionGlobal, nil
	}
	f, err := (&Store{Path: file, Keyring: r.Keyring}).Read()
	if err != nil || f == nil {
		return RegionGlobal, nil
	}
	if p := f.Profiles[cmp.Or(r.Profile, f.ActiveProfile)]; p != nil && p.Region == string(RegionCN) {
		return RegionCN, nil
	}
	return RegionGlobal, nil
}

// BaseURL is the v2 API base: MESHY_BASE_URL_V2 when set, else the base of
// Region.
func (r *Resolver) BaseURL() (string, error) {
	if explicit, err := r.explicitBaseURL(); explicit != "" || err != nil {
		return explicit, err
	}
	region, err := r.Region()
	if err != nil {
		return "", err
	}
	return RegionBaseURL(region), nil
}

// BaseURLIn is the v2 API base for a region named outright (auth login
// --region): MESHY_BASE_URL_V2 when set, else the region's base.
func (r *Resolver) BaseURLIn(region Region) (string, error) {
	if explicit, err := r.explicitBaseURL(); explicit != "" || err != nil {
		return explicit, err
	}
	return RegionBaseURL(region), nil
}

// explicitBaseURL is MESHY_BASE_URL_V2 without trailing slashes, or "" when
// it is unset. A value that is not an http(s) URL is a usage error, not a
// fall-back to the default: the base selects the credentials file, and a
// typo must not land on the production login.
func (r *Resolver) explicitBaseURL() (string, error) {
	raw := strings.TrimSpace(r.Getenv(BaseURLEnv))
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		// The value itself is not echoed: it may carry a password or token.
		return "", output.Errorf(output.CodeUsage, "%s must be an http(s) URL such as https://api.meshy.ai/openapi/v2, without credentials, a query or a fragment", BaseURLEnv)
	}
	return strings.TrimRight(raw, "/"), nil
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
func (r *Resolver) Resolve(ctx context.Context, baseURL string) (*Credential, error) {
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
	store, err := r.Store(baseURL)
	if err != nil {
		return nil, err
	}
	return r.stored(ctx, store)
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

func (r *Resolver) stored(ctx context.Context, store *Store) (*Credential, error) {
	f, err := store.Read()
	if err != nil {
		return nil, err
	}
	name := r.Profile
	if name == "" && f != nil {
		name = f.ActiveProfile
	}
	var p *Profile
	if f != nil {
		p = f.Profiles[name]
	}
	if p == nil && r.Profile != "" {
		return nil, &output.Error{Code: output.CodeAuth,
			Message: fmt.Sprintf("No stored profile named '%s' in %s. Known: %s", r.Profile, store.Path, knownProfiles(f)),
			Hint:    fmt.Sprintf("Run: meshy auth login --with-key msy_... --profile %s", r.Profile),
		}
	}
	if p == nil {
		return nil, AuthRequired()
	}
	secrets, err := store.Secrets(ctx, p)
	if err != nil {
		return nil, err
	}
	c := &Credential{Kind: KindAPIKey, Source: SourceFile, Profile: name, Token: secrets.APIKey}
	if p.Kind != KindAPIKey {
		c.Kind, c.Token = KindOAuth, secrets.AccessToken
		c.ExpiresAt, c.Subject, c.LoginID = p.ExpiresAt, p.UserID, p.LoginID
	}
	if placeholderKeys[c.Token] {
		return nil, AuthRequired()
	}
	return c, nil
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
