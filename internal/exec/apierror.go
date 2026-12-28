package exec

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/meshy-dev/meshy-cli/apiv2/client"
	"github.com/meshy-dev/meshy-cli/internal/credential"
	"github.com/meshy-dev/meshy-cli/internal/files"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

// creditHint is what a 402 tells the caller to do next, unless the API
// says the plan is the cause (output.APIPlanUpgradeRequired).
const creditHint = "Out of credits, or this request needs a paid plan (the message says which). " +
	"Confirm with: meshy balance get. Upgrade your plan for more monthly credits, or buy a credit pack: " +
	"https://www.meshy.ai/settings/subscription?utm_source=meshy-cli&utm_medium=insufficient_credits"

// planHint is what a plan_upgrade_required, a 402 or a 403, tells the
// caller, with no top-up recovery: the account's plan does not cover that
// one request (a kind of task, a model, a download), so a balance check or
// a credit pack would not help.
const planHint = "The account's plan does not cover this request: it needs a higher plan, and credits do not lift that (plans: https://www.meshy.ai/pricing)."

// apiKeysPage is where an API key is created and its permissions edited.
const apiKeysPage = "https://www.meshy.ai/developers/keys"

// The hints of refusals whose fix is not in their message alone.
const (
	// IPNotAuthorizedHint is for a request from an address outside the API
	// key's IP allowlist.
	IPNotAuthorizedHint = "The address this request came from is not in the API key's IP allowlist: add it to the key's allowlist in your Meshy account, or run from an address the key allows."

	teamDeniedHint   = "The account is not a member of the team this request names: check the team, or use a credential of that team."
	accessDeniedHint = "Meshy refused this account or credential, for the reason the message gives: sending the same request again does not change that. If you think it is wrong, contact Meshy support."
	moderationHint   = "Content moderation refused the input: change the prompt, image or video in the request before you send it again."
	ipFilterHint     = "Your organization's IP filtering refused the input or a task's files: change the input, or ask your organization's administrator about its IP whitelist."
	// creativeLabIPHint is for creativeLabImageRefused.
	creativeLabIPHint = "Your team has IP Filtering turned on, and Meshy flagged the image, or the task's image, for third-party intellectual property: start again from an image you have the rights to use."
)

// RouteNotFound is where the path of a request came from, which decides
// whether a 404 route_not_found gets a hint.
type RouteNotFound int

const (
	// SpecRoute: the path came from the API reference; the CLI does not
	// guess why the API has no such route, so the error has no hint.
	SpecRoute RouteNotFound = iota
	// TypedRoute: the caller typed the path (meshy api), which may be wrong.
	TypedRoute
)

// ResponseError is the envelope error for a response that is not a 2xx.
// error.code comes from the HTTP status, as in the 0.x releases, and for a
// 403 from what the body says it refused (output.CodeForAPIError, and
// creativeLabImageRefused for the one without a code); the v2 body's type,
// code, doc_url and required_scopes (as apiv2/client.ParseError reads them)
// go in error.details.
func ResponseError(c Call, resp *Response, cred credential.Credential, route RouteNotFound) *output.Error {
	body := client.ParseError(resp)
	code := output.CodeForAPIError(resp.Status, body.Type, body.Code)
	imageRefused := creativeLabImageRefused(c, body)
	if imageRefused {
		code = output.CodeValidation
	}
	e := &output.Error{
		Code:       code,
		HTTPStatus: resp.Status,
		Retryable:  resp.Status == http.StatusTooManyRequests || resp.Status >= 500,
	}

	isV2 := body.V2()
	msg := body.Message
	details := map[string]any{}
	switch {
	case isV2:
		details["type"] = body.Type
		details["code"] = body.Code
		details["doc_url"] = body.DocURL
	case msg != "":
		// {"message": …}, with a code only from Creative Lab, for a refused
		// credential: Text to 3D rejects some requests before it reads the
		// API key this way.
		if body.Code != "" {
			details["code"] = body.Code
		}
	default:
		if snippet := clip(string(resp.Body), 200); snippet != "" {
			details["body"] = snippet
		}
		msg = http.StatusText(resp.Status)
	}
	if len(body.RequiredScopes) > 0 {
		details["required_scopes"] = body.RequiredScopes
	}
	if body.HasRetryAfter {
		details["retry_after_seconds"] = int(body.RetryAfter.Seconds())
	}
	if len(details) > 0 {
		e.Details = details
	}
	e.Message = fmt.Sprintf("%s %s returned %d: %s", c.Method, c.Path, resp.Status, msg)

	switch {
	case imageRefused:
		e.Hint = creativeLabIPHint
	case code == output.CodeAuth && resp.Status == http.StatusForbidden:
		forbiddenHint(e, c, cred, body)
	case code == output.CodeAuth:
		e.Recovery = &output.Recovery{Action: "login"}
		if cred.Source == credential.SourceEnv {
			e.Hint = "The API key in " + credential.APIKeyEnv + " was rejected: check it, or create a new key in your Meshy account."
		} else {
			e.Hint = "The credential was rejected or has expired."
		}
	case code == output.CodeValidation && body.Code == output.APIModerationBlockedIPFilter:
		e.Hint = ipFilterHint
	case code == output.CodeValidation && strings.HasPrefix(body.Code, output.APIModerationBlocked):
		e.Hint = moderationHint
	case code == output.CodeCredit:
		if body.Code == output.APIPlanUpgradeRequired {
			e.Hint = planHint
		} else {
			e.Recovery = &output.Recovery{Action: "top_up", Command: "meshy balance get"}
			e.Hint = creditHint
		}
	case code == output.CodeRateLimit:
		e.Recovery = &output.Recovery{Action: "wait"}
		e.Hint = "Rate limited, or too many of your tasks are queued or running: wait before retrying, or lower request concurrency."
	case code == output.CodeConflict:
		e.Recovery = &output.Recovery{Action: "wait"}
		e.Hint = "The task is still running: it cannot be stopped and its credits are spent. Wait for the result; delete it afterwards only if it should be gone (permanent, no refund)."
	case code == output.CodeNotFound:
		if isV2 && body.Code == "route_not_found" && route == TypedRoute {
			e.Hint = "No such v2 route: check the method and path against the API reference."
		}
	}
	return e
}

// isCreativeLab reports whether c is a request to the Creative Lab API,
// which has no v2 and no v2 error body.
func isCreativeLab(c Call) bool { return strings.HasPrefix(c.Path, "/creative-lab/") }

// creativeLabImageRefused reports whether a response to c is Creative Lab's
// refusal of an image by the team's IP Filtering. That 403 has a message
// and no code, as one to a banned account has, so the message alone tells
// it: a create says that the content was flagged, a read of the task, or a
// create that builds on it, only what for. A 403 with another message is
// not taken for one.
func creativeLabImageRefused(c Call, body *client.APIError) bool {
	if body.Status != http.StatusForbidden || !isCreativeLab(c) || body.Type != "" || body.Code != "" {
		return false
	}
	switch body.Message {
	case "prohibited content", "intellectual property content":
		return true
	}
	return strings.HasPrefix(body.Message, "Content flagged for intellectual property violation")
}

// forbiddenHint gives e, a 403 that refused the credential or its account,
// its hint, and the recovery a refusal for permissions has.
func forbiddenHint(e *output.Error, c Call, cred credential.Credential, body *client.APIError) {
	switch body.Code {
	case output.APIScopeNotGranted:
		// Outside the v2 API it refuses every credential restricted to some
		// permissions, which a login's token is: Creative Lab, which has no
		// v2, takes an API key with full access.
		creativeLab := isCreativeLab(c)
		switch {
		case creativeLab && cred.Kind == credential.OAuth:
			e.Recovery = &output.Recovery{Action: "use_api_key"}
			e.Hint = creativeLabKeyHint(cred, "", "")
		case creativeLab:
			e.Hint = "This API key is limited to some permissions, and the Creative Lab API takes a key with full access: run the command again with one (" + apiKeysPage + ")."
		case cred.Kind == credential.OAuth:
			e.Recovery = &output.Recovery{Action: "login"}
			e.Hint = scopeLoginHint(cred, body.RequiredScopes, "meshy catalog refresh", "Run: meshy auth login")
		default:
			e.Hint = "The API key lacks " + missing(body.RequiredScopes) + ": use a key with that access, or give it to this one with Edit access in the key's menu on the API Keys page (" + apiKeysPage + ")."
		}
	case output.APIIPNotAuthorized:
		e.Hint = IPNotAuthorizedHint
	case output.APITeamAccessDenied:
		e.Hint = teamDeniedHint
	default:
		e.Hint = accessDeniedHint
	}
}

// missing names the permissions a refusal says a credential lacks.
func missing(scopes []string) string {
	switch len(scopes) {
	case 0:
		return "a permission this request needs"
	case 1:
		return "a permission this request needs (" + scopes[0] + ")"
	}
	return "permissions this request needs (" + strings.Join(scopes, ", ") + ")"
}

// scopeLoginHint is what a login refused for its permissions tells the
// caller: how to sign in again with them. A login asks for what the copy of
// the API reference lists, so that is fetched first, and holds what the
// approval kept. refreshCmd refreshes the catalog of the site that refused
// the request; signIn is how to sign the stored login in again; a host
// app's login is made in that app.
func scopeLoginHint(cred credential.Credential, scopes []string, refreshCmd, signIn string) string {
	lead := "The login lacks " + missing(scopes) + ". "
	if cred.Source == credential.SourceHost {
		return lead + "Sign in again in the host app that supplied the credential, and approve every permission it asks for."
	}
	if refreshCmd == "" {
		refreshCmd = "meshy catalog refresh"
	}
	return lead + "Run " + refreshCmd + ", so that a login asks for the permissions of every command, then sign in again and approve them all. " + signIn
}

// sanitizeBase strips any embedded URL credentials, query or fragment from an
// API base before printing it in a hint.
func sanitizeBase(base string) string {
	base = strings.TrimSpace(base)
	if base == "" {
		return ""
	}
	u, err := url.Parse(base)
	if err != nil {
		return ""
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/")
}

// catalogRefreshCommand builds the catalog refresh command for the site and
// profile that received a permission refusal, with shell-safe quoting and
// without leaking any credential material.
func catalogRefreshCommand(base, profile, explicitProfile string) string {
	cmd := "meshy catalog refresh"
	if clean := sanitizeBase(base); clean != "" {
		cmd += " --base-url-v2 " + files.ShellWord(clean)
	}
	if p := strings.TrimSpace(profile); p != "" && (p != "default" || strings.TrimSpace(explicitProfile) == "default") {
		cmd += " --profile " + files.ShellWord(p)
	}
	return cmd
}

// ResponseError is ResponseError for a response to a request x sent: the
// hint of a Creative Lab refusal of a login keeps to x's site and says what
// to do with x's --profile, and that of a stored login refused for its
// permissions signs that login in again on x's site.
func (x *Executor) ResponseError(c Call, resp *Response, cred credential.Credential, route RouteNotFound) *output.Error {
	e := ResponseError(c, resp, cred, route)
	if resp.Status != http.StatusForbidden || e.Recovery == nil {
		return e
	}
	base, err := x.BaseURL()
	if err != nil {
		return e
	}
	switch {
	case e.Recovery.Action == "use_api_key":
		e.Hint = creativeLabKeyHint(cred, base, x.Profile)
	case e.Recovery.Action == "login" && cred.Source != credential.SourceHost && x.Relogin != nil:
		command, signIn := x.Relogin(base, cred.Profile)
		e.Recovery.Command = command
		e.Hint = scopeLoginHint(cred, client.ParseError(resp).RequiredScopes, catalogRefreshCommand(base, cred.Profile, x.Profile), signIn)
	}
	return e
}

// creativeLabKeyHint is what a Creative Lab refusal of a login (cred) tells
// the caller: run the command again with an API key in MESHY_API_KEY, on
// the same site base ("" when not known). MESHY_API_KEY wins over every
// other credential, but --profile next to it is refused, and without
// --profile the site follows the active profile unless MESHY_REGION or
// MESHY_BASE_URL_V2 says. It holds for that run alone: a key saved under a
// profile (auth login --with-key) would also make that profile the active
// one, which commands run without --profile would then use. A host app's
// credential takes no --profile and keeps its site.
func creativeLabKeyHint(cred credential.Credential, base, profile string) string {
	const lead = "The Creative Lab API takes an API key, not a sign-in: run the command again with " + credential.APIKeyEnv + "=<msy_...>"
	switch {
	case cred.Source == credential.SourceHost:
		return lead + " set, which takes precedence over the host app's credential."
	case base == "":
		return lead + " set, on the same site."
	}
	hint := lead + " set"
	if region := regionOf(base); region != "" {
		hint = lead + " and " + RegionEnv + "=" + region + " set"
	} else {
		hint += ", keeping " + BaseURLEnv + " set to this API base"
	}
	if profile != "" {
		hint += ", without --profile"
	}
	return hint + "."
}

// regionOf is the region whose site base is, or "" for another API base.
func regionOf(base string) string {
	for region, api := range regionAPIs {
		if base == api+"/openapi/v2" {
			return region
		}
	}
	return ""
}

// SendFailure is the envelope error for a read that got no response: a
// network failure, which the caller may retry.
func SendFailure(c Call, err error) *output.Error {
	return &output.Error{
		Code:      output.CodeNetwork,
		Message:   fmt.Sprintf("%s %s: %v", c.Method, c.Path, err),
		Retryable: true,
		Recovery:  &output.Recovery{Action: "retry"},
		Err:       err,
	}
}

// Failure is the envelope error for err, the outcome of sending c:
// interrupted when ctx ended, a network failure for a *SendError, and err
// itself otherwise.
func Failure(c Call, err error) error {
	var se *SendError
	switch {
	case isInterrupt(err):
		return &output.Error{Code: output.CodeInterrupted, Message: fmt.Sprintf("interrupted during %s %s", c.Method, c.Path), Err: err}
	case errors.As(err, &se):
		return SendFailure(c, err)
	}
	return err
}

// clip shortens s to at most n bytes, on a rune boundary, and trims it.
func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}
