package exec

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/meshy-dev/meshy-cli/apiv2/client"
	"github.com/meshy-dev/meshy-cli/internal/credential"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

// creditHint is what a 402 tells the caller to do next, unless the API
// says the plan is the cause (planUpgradeRequired).
const creditHint = "Out of credits, or this request needs a paid plan (the message says which). " +
	"Confirm with: meshy balance get. Upgrade your plan for more monthly credits, or buy a credit pack: " +
	"https://www.meshy.ai/settings/subscription?utm_source=meshy-cli&utm_medium=insufficient_credits"

// planUpgradeRequired is the v2 code of a request the account's plan does
// not cover: a kind of task, a model or a download. It is about that one
// request, not the account, and credits do not lift it.
const planUpgradeRequired = "plan_upgrade_required"

// planHint is what a 402 planUpgradeRequired tells the caller, with no
// top-up recovery: a balance check or a credit pack would not help.
const planHint = "The account's plan does not cover this request: it needs a higher plan, and credits do not lift that (plans: https://www.meshy.ai/pricing)."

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
// error.code comes from the HTTP status, as in the 0.x releases; the v2
// body's type, code and doc_url (as apiv2/client.ParseError reads them) go
// in error.details.
func ResponseError(c Call, resp *Response, cred credential.Credential, route RouteNotFound) *output.Error {
	code := output.CodeForHTTPStatus(resp.Status)
	e := &output.Error{
		Code:       code,
		HTTPStatus: resp.Status,
		Retryable:  resp.Status == http.StatusTooManyRequests || resp.Status >= 500,
	}

	body := client.ParseError(resp)
	isV2 := body.V2()
	msg := body.Message
	details := map[string]any{}
	switch {
	case isV2:
		details["type"] = body.Type
		details["code"] = body.Code
		details["doc_url"] = body.DocURL
	case msg != "":
		// {"message": …} without a code: Text to 3D rejects some requests
		// before it reads the API key this way.
	default:
		if snippet := clip(string(resp.Body), 200); snippet != "" {
			details["body"] = snippet
		}
		msg = http.StatusText(resp.Status)
	}
	if body.HasRetryAfter {
		details["retry_after_seconds"] = int(body.RetryAfter.Seconds())
	}
	if len(details) > 0 {
		e.Details = details
	}
	e.Message = fmt.Sprintf("%s %s returned %d: %s", c.Method, c.Path, resp.Status, msg)

	switch code {
	case output.CodeAuth:
		e.Recovery = &output.Recovery{Action: "login"}
		if cred.Source == credential.SourceEnv {
			e.Hint = "The API key in " + credential.APIKeyEnv + " was rejected: check it, or create a new key in your Meshy account."
		} else {
			e.Hint = "The credential was rejected or has expired."
		}
	case output.CodeCredit:
		if isV2 && body.Code == planUpgradeRequired {
			e.Hint = planHint
		} else {
			e.Recovery = &output.Recovery{Action: "top_up", Command: "meshy balance get"}
			e.Hint = creditHint
		}
	case output.CodeRateLimit:
		e.Recovery = &output.Recovery{Action: "wait"}
		e.Hint = "Rate limited, or too many of your tasks are queued or running: wait before retrying, or lower request concurrency."
	case output.CodeConflict:
		e.Recovery = &output.Recovery{Action: "wait"}
		e.Hint = "The task is still running: it cannot be stopped and its credits are spent. Wait for the result; delete it afterwards only if it should be gone (permanent, no refund)."
	case output.CodeNotFound:
		if isV2 && body.Code == "route_not_found" && route == TypedRoute {
			e.Hint = "No such v2 route: check the method and path against the API reference."
		}
	}
	if resp.Status == http.StatusForbidden && cred.Kind == credential.OAuth && strings.HasPrefix(c.Path, "/creative-lab/") && body.Code == scopeNotGranted {
		// A login's token holds the permissions it was granted, which only
		// the v2 API honors: Creative Lab, which has no v2, refuses it.
		e.Recovery = &output.Recovery{Action: "use_api_key"}
		e.Hint = creativeLabKeyHint(cred, "", "")
	}
	return e
}

// scopeNotGranted is the code of the API's refusal of a credential for its
// permissions. Outside the v2 API it refuses every credential restricted to
// some, which a login's token is; other refusals there (a banned account, a
// moderated image) have other codes.
const scopeNotGranted = "scope_not_granted"

// ResponseError is ResponseError for a response to a request x sent: the
// hint of a Creative Lab refusal of a login keeps to x's site and says what
// to do with x's --profile.
func (x *Executor) ResponseError(c Call, resp *Response, cred credential.Credential, route RouteNotFound) *output.Error {
	e := ResponseError(c, resp, cred, route)
	if e.Recovery != nil && e.Recovery.Action == "use_api_key" && strings.HasPrefix(c.Path, "/creative-lab/") {
		if base, err := x.BaseURL(); err == nil {
			e.Hint = creativeLabKeyHint(cred, base, x.Profile)
		}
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
