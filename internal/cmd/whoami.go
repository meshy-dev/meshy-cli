package cmd

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/spf13/cobra"

	"github.com/meshy-dev/meshy-cli/internal/auth"
	"github.com/meshy-dev/meshy-cli/internal/credential"
	"github.com/meshy-dev/meshy-cli/internal/exec"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

func newAuthWhoamiCommand() *cobra.Command {
	c := &cobra.Command{
		Use:   "whoami",
		Short: "Ask the site whose credential is in effect, and the account's plan",
		Long: "Send the credential a command would use to the site's OpenID Connect userinfo endpoint and\n" +
			"show what it answers: the account id (sub), the account's name and email, and its plan once\n" +
			"the site reports it. A full-access API key gets the same as an OAuth login; a team's shared\n" +
			"key belongs to the team owner, so it answers with the owner's account. A line the site does\n" +
			"not send is left out. Unlike auth status it calls the site, refreshing an OAuth login that\n" +
			"is due as any command does; it spends no credits. A credential the site refuses fails with\n" +
			"code auth (exit 3). An API key restricted to some permissions, or sent from an address\n" +
			"outside its IP allowlist, fails with code server (exit 1) and a hint.",
		Args: cobra.NoArgs,
	}
	c.RunE = RunE(func(ctx context.Context, inv *Invocation, _ []string) (any, []output.Warning, error) {
		return runWhoami(ctx, inv)
	})
	return c
}

// whoamiResult is the result of auth whoami: the claims the site's userinfo
// endpoint sent, as it sent them (null when it sent none), and the
// credential and site they answer for.
type whoamiResult struct {
	// Sub is the account id. Name and Plan come with the profile scope and
	// Email with the email scope; a full-access API key gets all four, as a
	// login granted both scopes does. Plan only on a site that reports it.
	Sub   json.RawMessage `json:"sub"`
	Name  json.RawMessage `json:"name"`
	Email json.RawMessage `json:"email"`
	Plan  json.RawMessage `json:"plan"`
	Kind  credential.Kind `json:"kind"`
	// Profile is the stored profile the credential came from, null for
	// another source.
	Profile *string `json:"profile"`
	// Region is global or cn on a production site, null on another API
	// base.
	Region  *string `json:"region"`
	BaseURL string  `json:"base_url"`
}

// whoamiView is what pretty shows a person: the claims the site sent,
// without a line for one it did not.
type whoamiView struct {
	AccountID json.RawMessage `json:"account_id,omitempty"`
	Name      json.RawMessage `json:"name,omitempty"`
	Email     json.RawMessage `json:"email,omitempty"`
	Plan      json.RawMessage `json:"plan,omitempty"`
}

func runWhoami(ctx context.Context, inv *Invocation) (any, []output.Warning, error) {
	x := newExecutor(inv)
	cred, err := x.Credential(ctx)
	if err != nil {
		return nil, nil, err
	}
	base, err := x.BaseURL()
	if err != nil {
		return nil, nil, err
	}
	r := inv.Auth()
	endpoint, err := r.UserInfoEndpoint(ctx, base)
	if err != nil {
		return nil, nil, err
	}
	answer, err := r.GetUserInfo(ctx, endpoint, cred.Secret)
	if err == nil && answer.Status == http.StatusUnauthorized {
		// As for every API request (D-089): another process may have
		// refreshed the login since this run read it.
		if next, ok := renewedAfter401(ctx, x, cred); ok {
			cred = next
			answer, err = r.GetUserInfo(ctx, endpoint, cred.Secret)
		}
	}
	if err != nil {
		return nil, nil, err
	}
	if answer.Status < 200 || answer.Status > 299 {
		return nil, nil, userInfoRefused(inv, base, endpoint, cred, answer)
	}
	var claims map[string]json.RawMessage
	if err := json.Unmarshal(answer.Body, &claims); err != nil || claims == nil {
		return nil, nil, output.Errorf(output.CodeProtocol, "reading the account at %s: the answer is not a JSON object", endpoint)
	}
	if inv.Format == output.Pretty {
		return whoamiView{AccountID: claimOf(claims, "sub"), Name: claimOf(claims, "name"), Email: claimOf(claims, "email"), Plan: claimOf(claims, "plan")}, nil, nil
	}
	res := whoamiResult{Sub: claimOf(claims, "sub"), Name: claimOf(claims, "name"), Email: claimOf(claims, "email"), Plan: claimOf(claims, "plan"),
		Kind: cred.Kind, Region: siteRegion(base), BaseURL: base}
	if cred.Source == string(auth.SourceFile) {
		res.Profile = &cred.Profile
	}
	return res, nil, nil
}

// claimOf is a claim of a userinfo answer as the site sent it, or nil when
// it sent none, null or an empty string.
func claimOf(claims map[string]json.RawMessage, name string) json.RawMessage {
	v := bytes.TrimSpace(claims[name])
	if len(v) == 0 || string(v) == "null" || string(v) == `""` {
		return nil
	}
	return v
}

// renewedAfter401 is the credential to send again after the site answered
// cred with a 401: an OAuth login's token, as another process refreshed it
// meanwhile (credential.Renewer), as exec.Executor.Do takes it.
func renewedAfter401(ctx context.Context, x *exec.Executor, cred credential.Credential) (credential.Credential, bool) {
	r, ok := x.Credentials.(credential.Renewer)
	if !ok || cred.Kind != credential.OAuth {
		return cred, false
	}
	next, ok := r.Renew(ctx, cred)
	if !ok || next.Secret == "" || next.Secret == cred.Secret {
		return cred, false
	}
	return next, true
}

// The codes of the site's 403s to an API key at userinfo, as the API's
// bodies carry them: a key restricted to some permissions, which the site
// honors on the v2 API alone, and a request from an address outside the
// key's IP allowlist.
const (
	keyScopeNotGranted = "scope_not_granted"
	keyIPNotAuthorized = "ip_not_authorized"
)

// userInfoRefused is the error for a userinfo answer other than a 2xx. Its
// code comes from the status, as for an API response: a 401 is auth (exit
// 3), a 403 server (exit 1). A login refused is signed in again; an API key
// refused may be a valid one, since a site that does not answer API keys at
// userinfo yet refuses every one. An API key refused for its permissions or
// its IP allowlist gets a hint saying which (D-116); details.oauth_error
// carries the site's code for a script.
func userInfoRefused(inv *Invocation, base, endpoint string, cred credential.Credential, a *auth.UserInfoAnswer) *output.Error {
	var body struct {
		Error       string `json:"error"`
		Description string `json:"error_description"`
		Message     string `json:"message"`
	}
	_ = json.Unmarshal(a.Body, &body)
	e := &output.Error{
		Code:       output.CodeForHTTPStatus(a.Status),
		Message:    fmt.Sprintf("GET %s returned %d: %s", endpoint, a.Status, cmp.Or(body.Description, body.Message, body.Error, http.StatusText(a.Status))),
		HTTPStatus: a.Status,
		Retryable:  a.Status == http.StatusTooManyRequests || a.Status >= 500,
	}
	if body.Error != "" {
		e.Details = map[string]any{"oauth_error": body.Error}
	}
	switch {
	case a.Status == http.StatusUnauthorized && cred.Kind == credential.APIKey:
		e.Message = fmt.Sprintf("GET %s returned 401: this site does not answer API keys there yet, or the key is not valid", endpoint)
		e.Hint = "Check the key with the free meshy balance get: when that works, the key is valid, and only this lookup does not take API keys yet."
	case a.Status == http.StatusUnauthorized && cred.Source == string(auth.SourceHost):
		e.Recovery = &output.Recovery{Action: "login"}
		e.Hint = "Sign in again in the host app that sets " + auth.HostCredentialEnv + "."
	case a.Status == http.StatusUnauthorized:
		command, hint := inv.Auth().Relogin(base, cred.Profile, &auth.Profile{Region: string(auth.RegionOf(base))})
		e.Recovery = &output.Recovery{Action: "login", Command: command}
		e.Hint = hint
	case a.Status == http.StatusForbidden && cred.Kind == credential.APIKey && body.Error == keyScopeNotGranted:
		e.Hint = "This API key is restricted to some permissions, and auth whoami takes a key with full access: run it with a full-access key, which you can create in your Meshy account."
	case a.Status == http.StatusForbidden && cred.Kind == credential.APIKey && body.Error == keyIPNotAuthorized:
		e.Hint = "The address this request came from is not in the API key's IP allowlist: add it to the key's allowlist in your Meshy account, or run from an address the key allows."
	case a.Status == http.StatusTooManyRequests:
		e.Recovery = &output.Recovery{Action: "wait"}
	case a.Status >= 500:
		e.Recovery = &output.Recovery{Action: "retry"}
	}
	return e
}

// siteRegion is the region whose production site base is, or nil for
// another API base.
func siteRegion(base string) *string {
	for _, r := range []auth.Region{auth.RegionGlobal, auth.RegionCN} {
		if base == auth.RegionBaseURL(r) {
			s := string(r)
			return &s
		}
	}
	return nil
}
