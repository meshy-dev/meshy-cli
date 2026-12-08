// Package exec runs API commands: parse, validate against the catalog, plan
// (where --dry-run stops), resolve the credential, send, and shape the
// result for the envelope.
//
// A create (a POST) is sent exactly once, journaled before it leaves (see
// create.go). A GET is retried a bounded number of times after a 429, a 5xx
// or a failure to get any response. Anything else is sent once.
package exec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/catalog"
	"github.com/meshy-dev/meshy-cli/internal/credential"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

// Executor sends the API requests of one CLI run.
type Executor struct {
	Getenv func(string) string
	// Profile is --profile.
	Profile     string
	Log         *slog.Logger
	Credentials credential.Resolver
	// Transport replaces the HTTP transport when set (tests).
	Transport http.RoundTripper
	// Sleep replaces the wait between GET attempts when set (tests).
	Sleep func(context.Context, time.Duration) error
	// Now replaces the clock of the operations journal when set (tests).
	Now func() time.Time
	// Base, when set, is where the v2 API base comes from, so that it and
	// the credential come from one resolver; BaseURL(Getenv) otherwise.
	Base func() (string, error)
	// OnSend, when set, is called before each request goes to the API
	// (send, and the stream of tasks stream).
	OnSend func()

	client *http.Client
	// renewed maps the secret of a credential the API rejected with a 401
	// to the credential that replaced it (Do).
	mu      sync.Mutex
	renewed map[string]credential.Credential
	// answered is the credential of the latest 2xx response (AnsweredBy).
	answered *credential.Credential
}

// AnsweredBy is the credential the latest 2xx response of this run was sent
// with: what the API judged that response's content by, such as which links
// a task it returned carries. ok is false before any.
func (x *Executor) AnsweredBy() (cred credential.Credential, ok bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.answered == nil {
		return credential.Credential{}, false
	}
	return *x.answered, true
}

// answer records cred as the credential of a response of status.
func (x *Executor) answer(cred credential.Credential, status int) {
	if status < 200 || status > 299 {
		return
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	x.answered = &cred
}

// New is the executor of a run: credentials from the environment.
func New(getenv func(string) string, profile string, log *slog.Logger) *Executor {
	return &Executor{Getenv: getenv, Profile: profile, Log: log, Credentials: credential.Env{Getenv: getenv}}
}

// BaseURL is the v2 API base of this run.
func (x *Executor) BaseURL() (string, error) {
	if x.Base != nil {
		return x.Base()
	}
	return BaseURL(x.Getenv)
}

// Credential resolves the credential of this run.
func (x *Executor) Credential(ctx context.Context) (credential.Credential, error) {
	base, err := x.BaseURL()
	if err != nil {
		return credential.Credential{}, err
	}
	return x.Credentials.Resolve(ctx, credential.Query{Profile: x.Profile, BaseURL: base})
}

// peek is the credential a request would be sent with, without refreshing
// it when the source can tell (credential.Peeker).
func (x *Executor) peek(ctx context.Context) (credential.Credential, error) {
	p, ok := x.Credentials.(credential.Peeker)
	if !ok {
		return x.Credential(ctx)
	}
	base, err := x.BaseURL()
	if err != nil {
		return credential.Credential{}, err
	}
	return p.Peek(ctx, credential.Query{Profile: x.Profile, BaseURL: base})
}

// Options are the CLI's own flags on a generated command.
type Options struct {
	// DryRun returns the request that would be sent and sends nothing.
	DryRun bool
	// OperationID is --operation-id on a create.
	OperationID string
	// BeforeSubmit, when set, runs once a create is known to be a new
	// submission (its --operation-id is not in the journal), before the
	// credential is refreshed or the operation recorded. Its error stops the
	// create: nothing is sent or recorded.
	BeforeSubmit func() error
	// Reconcile is the command that lists the tasks a create makes, which
	// a create whose outcome is unknown points to; it is asked for once the
	// credential is resolved. nil is meshy tasks list.
	Reconcile func() string
}

func (o Options) reconcile() string {
	if o.Reconcile == nil {
		return "meshy tasks list"
	}
	return o.Reconcile()
}

// Plan is the result of --dry-run: the request as it would be sent, without
// the credential and the headers every request carries.
type Plan struct {
	DryRun  bool        `json:"dry_run"`
	Request PlanRequest `json:"request"`
}

// PlanRequest is a request that was not sent.
type PlanRequest struct {
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	Body    json.RawMessage   `json:"body"`
}

// Run executes one call of a generated command.
func (x *Executor) Run(ctx context.Context, c *catalog.Command, req catalog.Request, o Options) (any, []output.Warning, error) {
	warnings, err := c.Validate(req)
	if err != nil {
		return nil, warnings, err
	}
	call, err := BuildCall(c, req)
	if err != nil {
		return nil, warnings, err
	}
	target, err := x.URL(call)
	if err != nil {
		return nil, warnings, err
	}
	if o.DryRun {
		return planOf(call, target), warnings, nil
	}
	// A create may be answered by its journal record with nothing sent; it
	// resolves the credential it sends with only once it sends (create.go).
	resolve := x.Credential
	if call.Method == http.MethodPost {
		resolve = x.peek
	}
	cred, err := resolve(ctx)
	if err != nil {
		return nil, warnings, err
	}

	var result any
	var more []output.Warning
	switch call.Method {
	case http.MethodPost:
		result, more, err = x.create(ctx, c, call, cred, o)
	case http.MethodGet:
		result, more, err = x.read(ctx, c, call, cred)
	default:
		result, err = x.once(ctx, c, call, cred)
	}
	warnings = append(warnings, more...)
	if err != nil {
		if e, ok := errors.AsType[*output.Error](err); ok {
			e.Warnings = append(warnings, e.Warnings...)
		}
		return nil, nil, err
	}
	return result, warnings, nil
}

// read sends a GET with retries and decodes the body.
func (x *Executor) read(ctx context.Context, c *catalog.Command, call Call, cred credential.Credential) (any, []output.Warning, error) {
	resp, warnings, err := x.Get(ctx, cred, call)
	if err != nil {
		return nil, warnings, Failure(call, err)
	}
	result, err := x.decode(c, call, cred, resp)
	return result, warnings, err
}

// once sends a call a single time and decodes the body.
func (x *Executor) once(ctx context.Context, c *catalog.Command, call Call, cred credential.Credential) (any, error) {
	resp, err := x.Do(ctx, cred, call)
	if err != nil {
		return nil, Failure(call, err)
	}
	return x.decode(c, call, cred, resp)
}

// decode turns a response into the command's result: the JSON body as the
// API sent it, or null for an empty one.
func (x *Executor) decode(c *catalog.Command, call Call, cred credential.Credential, resp *Response) (any, error) {
	if resp.Status < 200 || resp.Status > 299 {
		return nil, x.ResponseError(call, resp, cred, SpecRoute)
	}
	if c.Response.Kind == catalog.ResponseEmpty && len(strings.TrimSpace(string(resp.Body))) == 0 {
		return nil, nil
	}
	if !json.Valid(resp.Body) {
		return nil, &output.Error{
			Code:       output.CodeProtocol,
			Message:    fmt.Sprintf("%s %s returned %d with a body that is not JSON: %s", call.Method, call.Path, resp.Status, clip(string(resp.Body), 200)),
			HTTPStatus: resp.Status,
		}
	}
	return json.RawMessage(resp.Body), nil
}

// BuildCall turns a validated request into the call that sends it.
func BuildCall(c *catalog.Command, req catalog.Request) (Call, error) {
	call := Call{Method: c.Method, Path: c.HTTPPath, Query: url.Values{}, Header: http.Header{}}
	for _, a := range c.Args {
		v := req.Path[a.Field]
		if v == "." || v == ".." {
			return Call{}, output.Errorf(output.CodeUsage, "%s: <%s> cannot be %q", c.Name(), a.Name, v)
		}
		call.Path = strings.ReplaceAll(call.Path, "{"+a.Field+"}", url.PathEscape(v))
	}
	hasBody := false
	for i := range c.Params {
		p := &c.Params[i]
		switch p.In {
		case catalog.InBody:
			hasBody = true
		case catalog.InQuery:
			if v, ok := req.Query[p.Field]; ok {
				for _, s := range queryValues(v) {
					call.Query.Add(p.Field, s)
				}
			}
		case catalog.InHeader:
			if v, ok := req.Header[p.Field]; ok && v != nil {
				call.Header.Set(p.Field, scalarText(v))
			}
		}
	}
	if hasBody {
		body := req.Body
		if body == nil {
			body = map[string]any{}
		}
		b, err := json.Marshal(body)
		if err != nil {
			return Call{}, output.Errorf(output.CodeUsage, "%s: the request body cannot be encoded: %v", c.Name(), err)
		}
		call.Body = b
	}
	return call, nil
}

// queryValues are the query strings of one parameter: one per element of a
// list, JSON for an object.
func queryValues(v any) []string {
	switch x := v.(type) {
	case nil:
		return nil
	case []any:
		out := make([]string, 0, len(x))
		for _, e := range x {
			out = append(out, scalarText(e))
		}
		return out
	}
	return []string{scalarText(v)}
}

// scalarText is how a value is written in a query string or header.
func scalarText(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int:
		return strconv.Itoa(x)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

func planOf(call Call, target string) Plan {
	headers := map[string]string{}
	for k := range call.Header {
		headers[k] = call.Header.Get(k)
	}
	body := json.RawMessage("null")
	if call.Body != nil {
		body = call.Body
	}
	return Plan{DryRun: true, Request: PlanRequest{Method: call.Method, URL: target, Headers: headers, Body: body}}
}

// isInterrupt reports whether err is the run's context ending (Ctrl-C or a
// terminate signal).
func isInterrupt(err error) bool {
	return errors.Is(err, context.Canceled)
}
