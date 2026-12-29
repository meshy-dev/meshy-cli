package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

// APIError is a response that is not a 2xx, as the v2 API answers one: its
// status, the fields of its error body, and its Retry-After.
type APIError struct {
	Status int
	// Type and Code are the v2 error body's: what to do next, and the
	// specific problem. A v2 error body (V2) has both; another body keeps
	// whichever of them it has.
	Type string
	Code string
	// Message is the body's message, which may come without a type and a
	// code: Text to 3D refuses some requests before it reads the API key
	// that way.
	Message string
	// DocURL is the body's doc_url, nil when it is null or missing.
	DocURL *string
	// RequiredScopes are the permissions the credential lacks, which a 403
	// scope_not_granted names; nil when the body has none.
	RequiredScopes []string
	// RetryAfter is the Retry-After header, when HasRetryAfter.
	RetryAfter    time.Duration
	HasRetryAfter bool
	// Body is the response body as it came.
	Body []byte

	v2 bool
}

// V2 reports whether the body is a v2 error body: a JSON object with a type
// and a code.
func (e *APIError) V2() bool { return e.v2 }

func (e *APIError) Error() string {
	switch {
	case e.v2:
		return fmt.Sprintf("HTTP %d %s: %s", e.Status, e.Code, e.Message)
	case e.Message != "":
		return fmt.Sprintf("HTTP %d: %s", e.Status, e.Message)
	}
	return fmt.Sprintf("HTTP %d: %s", e.Status, http.StatusText(e.Status))
}

// ParseError reads the error of a response; it is meant for one that is
// not a 2xx. From a body that is not a v2 error body it keeps the fields
// it can read, and V2 is false.
func ParseError(resp *Response) *APIError {
	var body struct {
		Type    string  `json:"type"`
		Code    string  `json:"code"`
		Message string  `json:"message"`
		DocURL  *string `json:"doc_url"`
		// Raw, so that a list of another shape does not make the body less
		// of a v2 error body.
		RequiredScopes json.RawMessage `json:"required_scopes"`
	}
	err := json.Unmarshal(resp.Body, &body)
	var scopes []string
	if json.Unmarshal(body.RequiredScopes, &scopes) != nil {
		scopes = nil
	}
	e := &APIError{
		Status:         resp.Status,
		Type:           body.Type,
		Code:           body.Code,
		Message:        body.Message,
		DocURL:         body.DocURL,
		RequiredScopes: scopes,
		Body:           resp.Body,
		v2:             err == nil && body.Type != "" && body.Code != "",
	}
	e.RetryAfter, e.HasRetryAfter = RetryAfter(resp.Header)
	return e
}

// Outcome is what a create did, as far as its caller can tell.
type Outcome string

// Outcomes.
const (
	// Created: a 2xx that names the task it made.
	Created Outcome = "created"
	// Rejected: the API answered with a 4xx other than 408 and 499: it made
	// no task.
	Rejected Outcome = "rejected"
	// NotSent: the request was not written whole, so the API cannot have
	// acted on it.
	NotSent Outcome = "not_sent"
	// Unknown: the request may have reached the API and nothing says what
	// it did: no response once it was written, a 3xx, a 408, a 499, a 5xx,
	// or a 2xx without a task id. Sending it again may make a second task.
	Unknown Outcome = "unknown"
)

// Create is the outcome of sending a create once.
type Create struct {
	Outcome Outcome
	// TaskID is the task a Created outcome made.
	TaskID string
	// RequestID is the response's X-Request-Id, when there is a response.
	RequestID string
	// Reason says why an Unknown outcome is unknown.
	Reason string
	// Err is what made it Unknown or NotSent: the error of the send, or of
	// reading a 2xx body.
	Err error
}

// statusClientClosed is the status some proxies give a request whose
// client went away before the answer came: the request may have been passed
// on.
const statusClientClosed = 499

// createdTask is the part of a create response that names the task.
type createdTask struct {
	ID string `json:"id"`
	// Result is the task id too. Text to 3D sends it alongside id, and on
	// its own in a 202 that predates the v2 task object.
	Result string `json:"result"`
}

// ClassifyCreate says what a create did from what sending it once gave:
// the response, or the error of a request that got none.
func ClassifyCreate(resp *Response, err error) Create {
	if err != nil {
		if se, ok := errors.AsType[*SendError](err); ok && !se.Sent {
			return Create{Outcome: NotSent, Err: err}
		}
		return Create{Outcome: Unknown, Reason: err.Error(), Err: err}
	}
	out := Create{RequestID: resp.Header.Get("X-Request-Id")}
	switch {
	case resp.Status == http.StatusRequestTimeout || resp.Status == statusClientClosed:
		// A proxy in front of the API may answer these once it has passed
		// the request on: they do not say the API refused it.
		out.Outcome, out.Reason = Unknown, fmt.Sprintf("HTTP %d", resp.Status)
		return out
	case resp.Status >= 400 && resp.Status < 500:
		out.Outcome = Rejected
		return out
	case resp.Status < 200 || resp.Status > 299:
		out.Outcome, out.Reason = Unknown, fmt.Sprintf("HTTP %d", resp.Status)
		return out
	}
	var task createdTask
	err = json.Unmarshal(resp.Body, &task)
	id := strings.TrimSpace(task.ID)
	if id == "" {
		id = strings.TrimSpace(task.Result)
	}
	if err != nil || id == "" {
		out.Outcome, out.Err = Unknown, err
		out.Reason = fmt.Sprintf("the %d response holds no task id: %s", resp.Status, clip(string(resp.Body), 200))
		return out
	}
	out.Outcome, out.TaskID = Created, id
	return out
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
