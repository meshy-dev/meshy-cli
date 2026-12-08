package auth

// OAuth: the CLI signs in with the device authorization grant (RFC 8628),
// refreshes and revokes at the endpoints the API's authorization server
// metadata (RFC 8414) names, and at no other route: a site whose metadata
// does not name them offers no sign-in to this CLI, which then points at an
// API key. The device, token and revocation requests are forms
// (application/x-www-form-urlencoded), as RFC 6749 writes them, and are
// answered in the RFC 6749 error body.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/output"
	"github.com/meshy-dev/meshy-cli/internal/proxy"
	"github.com/meshy-dev/meshy-cli/internal/version"
)

// ClientID is the CLI's OAuth client.
const ClientID = "meshy-cli"

// IdentityScopes are asked for at every login so the userinfo endpoint can
// say whose login it is (it answers only a token granted openid).
const IdentityScopes = "openid profile email"

// MetadataPath is where an API origin serves its authorization server
// metadata.
const MetadataPath = "/.well-known/oauth-authorization-server"

const (
	// oauthTimeout bounds one discovery, device, token or revocation
	// request.
	oauthTimeout = 15 * time.Second
	// userInfoTimeout bounds the userinfo request of a login, whose answer
	// is only shown.
	userInfoTimeout = 10 * time.Second
	// maxOAuthBody caps a response body read from the authorization server.
	maxOAuthBody = 64 << 10
)

// Endpoints are the authorization server endpoints the CLI uses, from the
// metadata of the API origin. An empty one is not offered there.
type Endpoints struct {
	Issuer              string
	DeviceAuthorization string
	Token               string
	Revocation          string
	UserInfo            string
}

// metadata is the part of RFC 8414's document the CLI reads.
type metadata struct {
	Issuer                      string `json:"issuer"`
	TokenEndpoint               string `json:"token_endpoint"`
	DeviceAuthorizationEndpoint string `json:"device_authorization_endpoint"`
	RevocationEndpoint          string `json:"revocation_endpoint"`
	UserinfoEndpoint            string `json:"userinfo_endpoint"`
}

// UseAPIKeyHint is the way to authenticate when a site offers no OAuth
// sign-in to this CLI.
const UseAPIKeyHint = "Use an API key instead: meshy auth login --with-key msy_...  (or export MESHY_API_KEY)"

// unavailable is the error for a site that does not offer what a login, a
// refresh or a logout needs.
func unavailable(origin, what string) *output.Error {
	return &output.Error{
		Code:     output.CodeAuth,
		Message:  fmt.Sprintf("%s does not offer %s to this CLI (its OAuth metadata at %s%s names no such endpoint)", origin, what, origin, MetadataPath),
		Hint:     UseAPIKeyHint,
		Recovery: &output.Recovery{Action: "use_api_key"},
	}
}

// oauth sends the CLI's requests to the authorization server of one API
// origin.
type oauth struct {
	client *http.Client
	origin string
	// userAgent is version.UserAgent: sign-in never names the AI agent
	// (D-092), since an answer may send the browser or the next request
	// elsewhere.
	userAgent string
}

// newOAuth is the client of baseURL's authorization server; getenv is the
// run's environment (nil: the process's).
func newOAuth(client *http.Client, baseURL string, getenv func(string) string) (*oauth, error) {
	u, err := url.Parse(baseURL)
	if err != nil || u.Host == "" {
		return nil, output.Errorf(output.CodeUsage, "cannot sign in at API base %q: not a URL", baseURL)
	}
	if client == nil {
		client = defaultOAuthClient(getenv)
	}
	return &oauth{client: client, origin: origin(u), userAgent: version.UserAgent(getenv)}, nil
}

// defaultOAuthClient is the client of the OAuth requests, through the proxy
// getenv names (nil: the process's environment).
func defaultOAuthClient(getenv func(string) string) *http.Client {
	t := proxy.Transport(getenv)
	t.DialContext = (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	t.TLSHandshakeTimeout = 10 * time.Second
	return &http.Client{
		Transport: t,
		// A redirect is answered, never followed: a refresh token must not
		// go to another URL.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// response is an answer read in full.
type response struct {
	status int
	header http.Header
	body   []byte
}

// do sends one request, bounded by oauthTimeout, and reads the answer. No
// answer is a network error, or ctx's error when ctx ended.
func (o *oauth) do(ctx context.Context, req *http.Request, what string) (*response, error) {
	req.Header.Set("User-Agent", o.userAgent)
	req.Header.Set("Accept", "application/json")
	resp, err := o.client.Do(req)
	if err != nil {
		if ctx.Err() != nil && !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, ctx.Err()
		}
		detail := err
		if ue, ok := errors.AsType[*url.Error](err); ok {
			detail = ue.Err
		}
		e := &output.Error{Code: output.CodeNetwork, Message: fmt.Sprintf("%s: %v", what, detail), Retryable: true,
			Recovery: &output.Recovery{Action: "retry"}, Err: err}
		// Signing in another way would go through the same proxy. Go does
		// not say whether a connection that closed early did so at the
		// proxy or past it, so a failed request through one points there.
		if pe := proxy.Failure(err); pe != nil {
			e.Message = fmt.Sprintf("%s: %v", what, pe)
			e.Hint = proxy.Hint
		} else if proxy.Through(o.client, req) {
			e.Hint = proxy.Hint
		}
		return nil, e
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxOAuthBody+1))
	if err != nil {
		if ctx.Err() != nil && !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, ctx.Err()
		}
		return nil, &output.Error{Code: output.CodeNetwork, Message: fmt.Sprintf("%s: reading the %d response: %v", what, resp.StatusCode, err), Retryable: true,
			Recovery: &output.Recovery{Action: "retry"}, Err: err}
	}
	if len(b) > maxOAuthBody {
		return nil, &output.Error{Code: output.CodeProtocol, Message: fmt.Sprintf("%s: the %d response exceeds %d bytes", what, resp.StatusCode, maxOAuthBody)}
	}
	return &response{status: resp.StatusCode, header: resp.Header, body: b}, nil
}

// post sends form to endpoint.
func (o *oauth) post(ctx context.Context, endpoint string, form url.Values, what string) (*response, error) {
	ctx, cancel := context.WithTimeout(ctx, oauthTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return o.do(ctx, req, what)
}

// Discover reads the authorization server metadata of the API origin. The
// endpoints it names must be on that origin: the token endpoint receives
// refresh tokens, and nothing the CLI holds goes to another host.
func (o *oauth) discover(ctx context.Context) (*Endpoints, error) {
	ctx, cancel := context.WithTimeout(ctx, oauthTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, o.origin+MetadataPath, nil)
	if err != nil {
		return nil, err
	}
	what := "reading the OAuth metadata of " + o.origin
	resp, err := o.do(ctx, req, what)
	if err != nil {
		return nil, err
	}
	if resp.status == http.StatusNotFound {
		return nil, &output.Error{
			Code:       output.CodeAuth,
			Message:    fmt.Sprintf("%s publishes no OAuth metadata (%s answered 404), so this CLI cannot sign in there", o.origin, MetadataPath),
			HTTPStatus: resp.status,
			Hint:       UseAPIKeyHint,
			Recovery:   &output.Recovery{Action: "use_api_key"},
		}
	}
	if resp.status < 200 || resp.status > 299 {
		return nil, statusError(what, resp)
	}
	var m metadata
	if err := json.Unmarshal(resp.body, &m); err != nil {
		return nil, output.Errorf(output.CodeProtocol, "%s: the response is not a metadata document: %v", what, err)
	}
	// RFC 8414 §3.3: the issuer is the origin the document was read from.
	if strings.TrimRight(m.Issuer, "/") != o.origin {
		return nil, output.Errorf(output.CodeProtocol, "%s: its issuer is %q, not %s", what, m.Issuer, o.origin)
	}
	ep := &Endpoints{Issuer: o.origin}
	for _, f := range []struct {
		raw  string
		into *string
		name string
	}{
		{m.TokenEndpoint, &ep.Token, "token_endpoint"},
		{m.DeviceAuthorizationEndpoint, &ep.DeviceAuthorization, "device_authorization_endpoint"},
		{m.RevocationEndpoint, &ep.Revocation, "revocation_endpoint"},
		{m.UserinfoEndpoint, &ep.UserInfo, "userinfo_endpoint"},
	} {
		if f.raw == "" {
			continue
		}
		u, err := url.Parse(f.raw)
		if err != nil || u.Host == "" || origin(u) != o.origin || u.User != nil || u.Fragment != "" {
			return nil, output.Errorf(output.CodeProtocol, "%s: its %s %q is not an endpoint of %s", what, f.name, f.raw, o.origin)
		}
		*f.into = f.raw
	}
	if ep.Token == "" {
		return nil, unavailable(o.origin, "an OAuth token endpoint")
	}
	return ep, nil
}

// oauthErrorBody is RFC 6749 §5.2's error response.
type oauthErrorBody struct {
	Error       string `json:"error"`
	Description string `json:"error_description"`
}

// oauthErrorOf reads the OAuth error code of a refusal, or "" when the body
// carries none.
func oauthErrorOf(resp *response) oauthErrorBody {
	var b oauthErrorBody
	_ = json.Unmarshal(resp.body, &b)
	return b
}

// statusError is the error for a refusal that is not a specific OAuth
// error: a 429 is rate_limit, a 5xx is server; both can be retried.
func statusError(what string, resp *response) *output.Error {
	body := oauthErrorOf(resp)
	detail := body.Description
	if detail == "" {
		detail = body.Error
	}
	if detail == "" {
		detail = http.StatusText(resp.status)
	}
	e := &output.Error{
		Code:       output.CodeForHTTPStatus(resp.status),
		Message:    fmt.Sprintf("%s: HTTP %d: %s", what, resp.status, detail),
		HTTPStatus: resp.status,
	}
	if body.Error != "" {
		e.Details = map[string]any{"oauth_error": body.Error}
	}
	switch {
	case resp.status == http.StatusNotFound:
		// The metadata named the endpoint, but the site has it turned off.
		e.Code = output.CodeAuth
		e.Message = fmt.Sprintf("%s: HTTP 404: the endpoint is not available on this site", what)
		e.Hint = UseAPIKeyHint
		e.Recovery = &output.Recovery{Action: "use_api_key"}
	case resp.status == http.StatusTooManyRequests:
		e.Retryable = true
		e.Recovery = &output.Recovery{Action: "wait"}
		if d, ok := retryAfter(resp.header); ok {
			e.Details = map[string]any{"oauth_error": body.Error, "retry_after_seconds": int(d.Seconds())}
		}
	case resp.status >= 500:
		e.Code = output.CodeServer
		e.Retryable = true
		e.Recovery = &output.Recovery{Action: "retry"}
	case body.Error == "invalid_client" || body.Error == "unauthorized_client":
		// The site does not let this CLI use OAuth.
		e.Code = output.CodeAuth
		e.Hint = UseAPIKeyHint
		e.Recovery = &output.Recovery{Action: "use_api_key"}
	case e.Code == output.CodeValidation || e.Code == output.CodeAuth:
		// A refusal of the CLI's own request: nothing the caller can fix
		// but signing in again.
		e.Code = output.CodeAuth
		e.Hint = "Run: meshy auth login"
		e.Recovery = &output.Recovery{Action: "login"}
	}
	return e
}

// tokens is a token response (RFC 6749 §5.1) the CLI accepts.
type tokens struct {
	AccessToken  string
	RefreshToken string
	ExpiresIn    time.Duration
	Scope        string
	// UserID is the account the tokens act for, which the server reports
	// to its own apps.
	UserID string
}

// parseTokens reads a token response. Every field the CLI relies on must be
// there: a rotated refresh token above all, since the old one stops working.
func parseTokens(what string, body []byte) (*tokens, error) {
	var raw struct {
		AccessToken  string          `json:"access_token"`
		TokenType    string          `json:"token_type"`
		ExpiresIn    json.RawMessage `json:"expires_in"`
		RefreshToken string          `json:"refresh_token"`
		Scope        string          `json:"scope"`
		UserID       string          `json:"user_id"`
	}
	bad := func(detail string) error {
		return output.Errorf(output.CodeProtocol, "%s: the token response %s", what, detail)
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, bad("is not a JSON object")
	}
	var expires float64
	if err := json.Unmarshal(raw.ExpiresIn, &expires); err != nil || math.IsNaN(expires) || expires <= 0 || expires > 1e9 {
		return nil, bad(fmt.Sprintf("has no valid expires_in (%s)", raw.ExpiresIn))
	}
	switch {
	case raw.AccessToken == "":
		return nil, bad("has no access_token")
	case !strings.EqualFold(raw.TokenType, "bearer"):
		return nil, bad(fmt.Sprintf("has token_type %q, not Bearer", raw.TokenType))
	case raw.RefreshToken == "":
		return nil, bad("has no refresh_token")
	}
	return &tokens{
		AccessToken:  raw.AccessToken,
		RefreshToken: raw.RefreshToken,
		ExpiresIn:    time.Duration(expires * float64(time.Second)),
		Scope:        raw.Scope,
		UserID:       raw.UserID,
	}, nil
}

// errInvalidGrant is a refresh the server refused as invalid_grant: the
// refresh token is no longer valid (rotated out, revoked, expired), and
// sending it again cannot succeed.
var errInvalidGrant = errors.New("invalid_grant")

// refresh redeems a refresh token (RFC 6749 §6). An invalid_grant refusal
// is errInvalidGrant.
func (o *oauth) refresh(ctx context.Context, ep *Endpoints, refreshToken string) (*tokens, error) {
	what := "refreshing the login at " + ep.Token
	resp, err := o.post(ctx, ep.Token, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
		"client_id":     {ClientID},
	}, what)
	if err != nil {
		return nil, err
	}
	if resp.status == http.StatusOK {
		return parseTokens(what, resp.body)
	}
	if resp.status == http.StatusBadRequest && oauthErrorOf(resp).Error == "invalid_grant" {
		return nil, errInvalidGrant
	}
	return nil, statusError(what, resp)
}

// revoke revokes a token (RFC 7009); revoking any token of a login revokes
// the whole login.
func (o *oauth) revoke(ctx context.Context, ep *Endpoints, token, hint string) error {
	if ep.Revocation == "" {
		return unavailable(o.origin, "token revocation")
	}
	what := "revoking the login at " + ep.Revocation
	resp, err := o.post(ctx, ep.Revocation, url.Values{
		"token":           {token},
		"token_type_hint": {hint},
		"client_id":       {ClientID},
	}, what)
	if err != nil {
		return err
	}
	if resp.status == http.StatusOK {
		return nil
	}
	return statusError(what, resp)
}

// account is who an access token belongs to, from the userinfo endpoint,
// or nil when it cannot say: the account is shown, never relied on.
func (o *oauth) account(ctx context.Context, ep *Endpoints, accessToken string) json.RawMessage {
	if ep.UserInfo == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, userInfoTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ep.UserInfo, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	resp, err := o.do(ctx, req, "reading the account")
	if err != nil || resp.status != http.StatusOK {
		return nil
	}
	var claims struct {
		Name  string `json:"name"`
		Email string `json:"email"`
	}
	if json.Unmarshal(resp.body, &claims) != nil || (claims.Name == "" && claims.Email == "") {
		return nil
	}
	b, _ := json.Marshal(struct {
		Name  string `json:"name,omitempty"`
		Email string `json:"email,omitempty"`
	}{claims.Name, claims.Email})
	return b
}
