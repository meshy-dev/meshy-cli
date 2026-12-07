// Package credential resolves the credential an API request is sent with.
//
// A Resolver answers one question: which bearer credential goes to this API
// base for this run. Env reads MESHY_API_KEY only; the stored logins
// (credentials.v2.json, shared with the 0.x releases) are a Resolver of their
// own, behind the same interface.
package credential

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"strings"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// Kind is what kind of secret a credential is.
type Kind string

// Kinds.
const (
	// APIKey is a static key (msy_…).
	APIKey Kind = "api_key"
	// OAuth is an access token from a login.
	OAuth Kind = "oauth"
)

// Sources: where a credential came from.
const (
	// SourceEnv is the MESHY_API_KEY environment variable.
	SourceEnv = "env"
	// SourceHost is a host app's credential (DSH_MESHY_CREDENTIAL), which
	// MESHY_API_KEY takes precedence over and a stored login does not.
	SourceHost = "host"
)

// APIKeyEnv holds an API key. It takes precedence over a stored login, so CI
// and containers that export it are never overridden by a login someone once
// made on the machine.
const APIKeyEnv = "MESHY_API_KEY"

// Credential is the secret a request is sent with, and what it belongs to.
type Credential struct {
	// Secret is sent as the bearer token. Never log, print or store it.
	Secret string
	Kind   Kind
	// Source is one of the Source constants.
	Source string
	// Profile names the stored profile the credential came from; empty for
	// other sources.
	Profile string
	// Subject is the account an OAuth credential belongs to (its user id);
	// LoginID is the id minted at login, which identifies it when there is
	// no user id. Both are empty for an API key, whose secret identifies it.
	Subject string
	LoginID string
}

// Query says what a credential is wanted for.
type Query struct {
	// Profile is --profile; empty means the active profile.
	Profile string
	// BaseURL is the API base the request goes to. A stored login belongs
	// to one site and is not sent to another.
	BaseURL string
}

// Resolver finds the credential for a run. When there is none it returns an
// *output.Error with code auth.
type Resolver interface {
	Resolve(ctx context.Context, q Query) (Credential, error)
}

// Peeker is a Resolver that can also say which credential a request would
// be sent with, without changing anything (no token refresh): enough to
// match a create against its journal record, which may answer it with
// nothing sent.
type Peeker interface {
	Peek(ctx context.Context, q Query) (Credential, error)
}

// Renewer is a Resolver that can offer another credential after the API
// rejected one with a 401: the same login's token, refreshed meanwhile by
// another process. ok is false when there is none.
type Renewer interface {
	Renew(ctx context.Context, rejected Credential) (next Credential, ok bool)
}

// Env resolves MESHY_API_KEY. An empty value, or the placeholder from the
// examples, counts as unset.
type Env struct {
	Getenv func(string) string
}

// placeholders are values of MESHY_API_KEY that mean "not set": a blank one
// (CI exports MESHY_API_KEY="" to fall through to a stored login) and the one
// the examples show.
var placeholders = map[string]bool{"": true, "YOUR_MESHY_API_KEY_HERE": true}

// Resolve implements Resolver.
func (e Env) Resolve(_ context.Context, _ Query) (Credential, error) {
	key := strings.TrimSpace(e.Getenv(APIKeyEnv))
	if placeholders[key] {
		return Credential{}, &output.Error{
			Code:     output.CodeAuth,
			Message:  "no credential: " + APIKeyEnv + " is not set",
			Hint:     "export " + APIKeyEnv + "=msy_… with an API key from your Meshy account",
			Recovery: &output.Recovery{Action: "login"},
		}
	}
	return Credential{Secret: key, Kind: APIKey, Source: SourceEnv}, nil
}

// bindingDomain separates the API key digest from any other use of SHA-256
// on the key. The value is the one the 0.x releases use, so a record either
// version writes binds to the same key.
const bindingDomain = "meshy-cli/credential-binding/v1"

// Identity is what the operations journal binds a record to, for requests
// to the API at origin: a one-way digest over the source, profile, kind,
// origin and either the API key's digest, the OAuth subject or the login id.
// A refreshed access token keeps its identity; another key or another
// account does not.
//
// verified is false when nothing stable identifies the account (an OAuth
// credential with neither a subject nor a login id). Such a credential may
// start an operation but must not be matched against an existing one.
func (c Credential) Identity(origin string) (fingerprint string, verified bool) {
	var binding string
	switch {
	case c.Kind == OAuth && c.Subject != "":
		binding, verified = "subject:"+c.Subject, true
	case c.Kind == OAuth && c.LoginID != "":
		binding, verified = "login:"+c.LoginID, true
	case c.Kind == OAuth:
		binding = "unverified"
	case c.Secret != "":
		binding, verified = "key:"+digest(bindingDomain+"|"+c.Secret), true
	default:
		binding = "key:none"
	}
	return digest(strings.Join([]string{c.Source, c.Profile, string(c.Kind), origin, binding}, "|")), verified
}

// Origin is the scheme and host of a base URL, which is what a credential
// identity is bound to.
func Origin(baseURL string) string {
	u, err := url.Parse(baseURL)
	if err != nil || u.Host == "" {
		return baseURL
	}
	return u.Scheme + "://" + u.Host
}

func digest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
