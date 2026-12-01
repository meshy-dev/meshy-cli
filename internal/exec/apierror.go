package exec

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/meshy-dev/meshy-cli/internal/credential"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

// apiErrorBody is the v2 error body. A scope_not_granted refusal adds
// required_scopes.
type apiErrorBody struct {
	Type           string   `json:"type"`
	Code           string   `json:"code"`
	Message        string   `json:"message"`
	DocURL         *string  `json:"doc_url"`
	RequiredScopes []string `json:"required_scopes"`
}

// scopeNotGranted is the API's code for a credential limited to some
// permissions that the request goes beyond. The v2 body names the
// permissions in required_scopes; v1 answers {"message", "code"} alone.
const scopeNotGranted = "scope_not_granted"

// creditHint is what a 402 tells the caller to do next.
const creditHint = "Out of credits, or this request needs a paid plan (the message says which). " +
	"Confirm with: meshy balance get. Upgrade your plan for more monthly credits, or buy a credit pack: " +
	"https://www.meshy.ai/settings/subscription?utm_source=meshy-cli&utm_medium=insufficient_credits"

// RouteNotFound is how a 404 route_not_found is explained.
type RouteNotFound int

const (
	// SpecRoute: the path came from the API reference, so the route exists
	// and the account cannot reach it yet.
	SpecRoute RouteNotFound = iota
	// TypedRoute: the caller typed the path (meshy api), which may be wrong.
	TypedRoute
)

// ResponseError is the envelope error for a response that is not a 2xx.
// error.code comes from the HTTP status, as in the 0.x releases, except for
// the API's scope_not_granted, which is its own code; the v2 body's type,
// code and doc_url go in error.details.
func ResponseError(c Call, resp *Response, cred credential.Credential, route RouteNotFound) *output.Error {
	var body apiErrorBody
	parsed := json.Unmarshal(resp.Body, &body) == nil
	isV2 := parsed && body.Type != "" && body.Code != ""
	scope := parsed && body.Code == scopeNotGranted

	code := output.CodeForHTTPStatus(resp.Status)
	if scope {
		code = output.CodeScopeNotGranted
	}
	e := &output.Error{
		Code:       code,
		HTTPStatus: resp.Status,
		Retryable:  resp.Status == http.StatusTooManyRequests || resp.Status >= 500,
	}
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
	if scope {
		details["code"] = body.Code
		// null when the body names none (v1).
		details["required_scopes"] = body.RequiredScopes
	}
	if d, ok := RetryAfter(resp.Header); ok {
		details["retry_after_seconds"] = int(d.Seconds())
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
	case output.CodeScopeNotGranted:
		e.Recovery = &output.Recovery{Action: "login"}
		e.Hint = scopeHint(body.RequiredScopes, cred)
	case output.CodeCredit:
		e.Recovery = &output.Recovery{Action: "top_up", Command: "meshy balance get"}
		e.Hint = creditHint
	case output.CodeRateLimit:
		e.Recovery = &output.Recovery{Action: "wait"}
		e.Hint = "Rate limited, or too many of your tasks are queued or running: wait before retrying, or lower request concurrency."
	case output.CodeConflict:
		e.Recovery = &output.Recovery{Action: "wait"}
		e.Hint = "The task is still running: it cannot be stopped and its credits are spent. Wait for the result; delete it afterwards only if it should be gone (permanent, no refund)."
	case output.CodeNotFound:
		if isV2 && body.Code == "route_not_found" {
			if route == SpecRoute {
				e.Hint = "The v2 API is not open to this account yet. The command is not at fault; it works once v2 is available to the account."
			} else {
				e.Hint = "No such v2 route: check the method and path against the API reference. If the path is documented there, the v2 API is not open to this account yet."
			}
		}
	}
	return e
}

// scopeHint says which permissions a scope_not_granted refusal names and how
// to replace the credential where it came from. MESHY_API_KEY,
// --api-key-file and a host app's credential all take precedence over a
// stored login, so for them signing in again changes nothing; a stored
// profile is replaced by signing in again under the same name.
func scopeHint(required []string, cred credential.Credential) string {
	what, key := "The credential is limited to some permissions, and the API does not accept it for this request.", "a key with full access"
	if len(required) > 0 {
		what, key = "The credential is limited to some permissions, and this request needs "+strings.Join(required, ", ")+".", "a key that has them"
	}
	var fix string
	switch cred.Source {
	case credential.SourceEnv:
		fix = "Set " + credential.APIKeyEnv + " to " + key + "; it takes precedence over a stored login."
	case credential.SourceEnvFile:
		fix = "Set " + credential.APIKeyEnv + " in the --api-key-file to " + key + "."
	case credential.SourceHost:
		fix = "The key comes from " + credential.HostCredentialEnv + ", which the app running meshy sets: give that app " + key + "."
	default:
		login := "meshy auth login --with-key msy_..."
		if cred.Profile != "" && cred.Profile != "default" {
			login += " --profile " + cred.Profile
		}
		// Not "or export MESHY_API_KEY": with --profile that is refused.
		fix = "Sign in again with " + key + ": " + login + "."
	}
	return what + " " + fix + " " + scopesPaused
}

// scopesPaused is the last sentence of every scope hint. While the API does
// not accept credentials limited to some permissions at all, its refusal
// still lists the permissions the request needs, and only its message tells
// that a key holding them is refused too.
const scopesPaused = "If the API's message says credentials limited to some permissions are not accepted at the moment, retry later or use a key with full access."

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
