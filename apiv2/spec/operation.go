package spec

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Parameter locations.
const (
	InPath   = "path"
	InQuery  = "query"
	InHeader = "header"
	// InBody is a top-level field of the JSON request body.
	InBody = "body"
)

// Response kinds.
const (
	ResponseObject = "object" // one JSON object
	ResponseList   = "list"   // a JSON array, or an object whose data is one
	ResponseStream = "stream" // Server-Sent Events
	ResponseEmpty  = "empty"  // no body
)

// Operation is one operation of the API.
type Operation struct {
	// ID is the operationId.
	ID string `json:"operation_id"`
	// Method is the HTTP method in upper case.
	Method string `json:"method"`
	// Path is the path template, such as /v2/tasks/{id}.
	Path        string `json:"path"`
	Summary     string `json:"summary,omitempty"`
	Description string `json:"description,omitempty"`
	// Scopes are the credential scopes the operation needs
	// (x-meshy-scopes).
	Scopes []string `json:"scopes,omitempty"`
	// Pagination says how a list pages (x-meshy-pagination).
	Pagination *Pagination `json:"pagination,omitempty"`
	// Stream describes the events of a Server-Sent Events response
	// (x-meshy-stream).
	Stream   *Stream  `json:"stream,omitempty"`
	Response Response `json:"response"`
	// Params are the path parameters in the order of the path, then the
	// query and header parameters in the order the document declares them
	// (the path item's before the operation's), then the request body's
	// top-level fields by name. Params fills them in.
	Params []Param `json:"params,omitempty"`
	// BodyDescription is the request body's own description.
	BodyDescription string `json:"body_description,omitempty"`
}

// Param is one parameter of an operation.
type Param struct {
	// Name is the name on the wire: the path, query or header parameter's
	// name, or the body field's.
	Name string `json:"name"`
	// In is one of the In* constants.
	In string `json:"in"`
	// Required is always true for a path parameter.
	Required    bool   `json:"required,omitempty"`
	Description string `json:"description,omitempty"`
	// Schema is the parameter's JSON Schema with every $ref resolved and its
	// own description moved to Description. A deprecated parameter's schema
	// says "deprecated": true.
	Schema map[string]any `json:"schema"`
}

// Pagination says how a list operation pages.
type Pagination struct {
	Kind string `json:"kind"`
	// Max is the largest page size.
	Max int `json:"max"`
	// Params are the query parameters that page.
	Params []string `json:"params,omitempty"`
}

// Stream describes a Server-Sent Events response.
type Stream struct {
	// ErrorEvent is the event name that carries an error and ends the stream.
	ErrorEvent string `json:"error_event,omitempty"`
	// TerminalEvents are the task statuses after which the stream closes.
	TerminalEvents []string `json:"terminal_events,omitempty"`
	Ordering       string   `json:"ordering,omitempty"`
	Reconnect      string   `json:"reconnect,omitempty"`
	Cancel         string   `json:"cancel,omitempty"`
}

// Response is what a successful call returns: the operation's lowest 2xx
// response.
type Response struct {
	// Status is the success HTTP status, such as 200 or 202.
	Status int `json:"status"`
	// Kind is one of the Response* constants.
	Kind string `json:"kind"`
	// Schema names the body's schema in the document ("RigTask"), with a
	// "[]" suffix for an array of them.
	Schema string `json:"schema,omitempty"`
}

// Param returns the parameter whose wire name is name and that is not a path
// parameter, or nil.
func (op *Operation) Param(name string) *Param {
	for i := range op.Params {
		if op.Params[i].In != InPath && op.Params[i].Name == name {
			return &op.Params[i]
		}
	}
	return nil
}

var pathParam = regexp.MustCompile(`\{([^{}/]+)\}`)

// Operation reads the operation at path and method (in any case), as Head
// and then Params do. It returns nil and every problem found when there is
// any: the caller decides whether to leave the operation out or to stop.
// Each problem starts with the method and path.
func (d *Document) Operation(path, method string) (*Operation, []string) {
	op, problems := d.Head(path, method)
	if op == nil {
		return nil, problems
	}
	if problems = append(problems, d.Params(op)...); len(problems) > 0 {
		return nil, problems
	}
	return op, nil
}

// Head reads what an operation is: its operationId, summary and
// description, its extensions and its success response, with no
// parameters. It returns nil only when the operation is missing, is outside
// /v2/ in a document from Parse, or has no usable success response; a
// broken extension is a problem but leaves the operation. Operation is Head
// and then Params; a caller that names an operation from what Head reads
// can do the two apart and report a problem of its own between them.
func (d *Document) Head(path, method string) (*Operation, []string) {
	where := strings.ToUpper(method) + " " + path
	var problems []string
	fail := func(format string, args ...any) {
		problems = append(problems, where+": "+fmt.Sprintf(format, args...))
	}
	_, raw := d.operation(path, method)
	switch {
	case raw == nil:
		fail("no such operation")
		return nil, problems
	case d.runtime && !strings.HasPrefix(path, "/v2/"):
		fail("not a /v2/ operation")
		return nil, problems
	}

	op := &Operation{
		ID:          str(raw["operationId"]),
		Method:      strings.ToUpper(method),
		Path:        path,
		Summary:     str(raw["summary"]),
		Description: str(raw["description"]),
		Scopes:      stringList(raw[ExtScopes]),
	}
	if pg, ok := raw[ExtPagination]; ok {
		op.Pagination = &Pagination{}
		if err := roundTrip(pg, op.Pagination); err != nil {
			fail("%s: %v", ExtPagination, err)
		}
	}
	if st, ok := raw[ExtStream]; ok {
		op.Stream = &Stream{}
		if err := roundTrip(st, op.Stream); err != nil {
			fail("%s: %v", ExtStream, err)
		}
	}

	resp, err := d.response(raw)
	if err != nil {
		fail("%v", err)
		return nil, problems
	}
	op.Response = resp
	return op, problems
}

// Params reads the parameters of an operation Head read, into op.Params and
// op.BodyDescription, and returns the problems it found. A parameter with a
// problem is left out.
func (d *Document) Params(op *Operation) []string {
	where := op.Method + " " + op.Path
	var problems []string
	fail := func(format string, args ...any) {
		problems = append(problems, where+": "+fmt.Sprintf(format, args...))
	}
	item, raw := d.operation(op.Path, op.Method)

	// parameters: path-level ones first, an operation-level one with the
	// same name and location replaces it
	declared := map[string]map[string]any{}
	var order []string
	for _, list := range []any{item["parameters"], raw["parameters"]} {
		ps, _ := list.([]any)
		for _, r := range ps {
			prm, err := d.resolve(r)
			if err != nil {
				fail("parameter: %v", err)
				continue
			}
			key := str(prm["in"]) + " " + str(prm["name"])
			if _, dup := declared[key]; !dup {
				order = append(order, key)
			}
			declared[key] = prm
		}
	}

	var params []Param
	for _, m := range pathParam.FindAllStringSubmatch(op.Path, -1) {
		prm, ok := declared["path "+m[1]]
		if !ok {
			fail("path parameter {%s} is not declared", m[1])
			continue
		}
		p, err := d.param(prm)
		if err != nil {
			fail("%v", err)
			continue
		}
		p.Required = true
		params = append(params, p)
	}
	for _, key := range order {
		prm := declared[key]
		in, name := str(prm["in"]), str(prm["name"])
		switch in {
		case InPath:
			if !strings.Contains(op.Path, "{"+name+"}") {
				fail("path parameter %s is not in the path", name)
			}
			continue
		case InQuery, InHeader:
		default:
			fail("parameter %s is in %q, which is not supported", name, in)
			continue
		}
		p, err := d.param(prm)
		if err != nil {
			fail("%v", err)
			continue
		}
		params = append(params, p)
	}

	body, desc, err := d.body(raw)
	if err != nil {
		fail("%v", err)
	}
	op.Params = append(params, body...)
	op.BodyDescription = desc
	return problems
}

// param reads a path, query or header parameter.
func (d *Document) param(prm map[string]any) (Param, error) {
	name := str(prm["name"])
	sch, err := d.inline(prm["schema"])
	if err != nil {
		return Param{}, fmt.Errorf("parameter %s: %w", name, err)
	}
	schema, _ := sch.(map[string]any)
	if schema == nil {
		return Param{}, fmt.Errorf("parameter %s has no schema", name)
	}
	desc := str(prm["description"])
	if desc == "" {
		desc = str(schema["description"])
	}
	delete(schema, "description")
	if dep, _ := prm["deprecated"].(bool); dep {
		schema["deprecated"] = true
	}
	required, _ := prm["required"].(bool)
	return Param{Name: name, In: str(prm["in"]), Required: required, Description: desc, Schema: schema}, nil
}

// body reads the request body's top-level properties as parameters.
func (d *Document) body(op map[string]any) ([]Param, string, error) {
	if op["requestBody"] == nil {
		return nil, "", nil
	}
	rb, err := d.resolve(op["requestBody"])
	if err != nil {
		return nil, "", fmt.Errorf("requestBody: %w", err)
	}
	content, _ := rb["content"].(map[string]any)
	for _, mt := range sortedKeys(content) {
		if mt != "application/json" {
			return nil, "", fmt.Errorf("request body %s: only application/json is supported", mt)
		}
	}
	media, _ := content["application/json"].(map[string]any)
	if media == nil {
		return nil, "", fmt.Errorf("requestBody has no application/json content")
	}
	root, err := d.resolve(media["schema"])
	if err != nil {
		return nil, "", fmt.Errorf("request body: %w", err)
	}
	for _, k := range []string{"allOf", "oneOf", "anyOf"} {
		if _, ok := root[k]; ok {
			return nil, "", fmt.Errorf("request body uses %s; only a plain object maps to parameters", k)
		}
	}
	if t := root["type"]; t != "object" {
		return nil, "", fmt.Errorf("request body is %v, not an object", t)
	}
	required := stringList(root["required"])
	props, _ := root["properties"].(map[string]any)
	for _, r := range required {
		if _, ok := props[r]; !ok {
			return nil, "", fmt.Errorf("request body requires %s, which it does not define", r)
		}
	}
	var out []Param
	for _, field := range sortedKeys(props) {
		sch, err := d.inline(props[field])
		if err != nil {
			return nil, "", fmt.Errorf("body field %s: %w", field, err)
		}
		schema, _ := sch.(map[string]any)
		if schema == nil {
			return nil, "", fmt.Errorf("body field %s has no schema", field)
		}
		desc := str(schema["description"])
		delete(schema, "description")
		out = append(out, Param{
			Name:        field,
			In:          InBody,
			Required:    slices.Contains(required, field),
			Description: desc,
			Schema:      schema,
		})
	}
	return out, str(root["description"]), nil
}

// response describes the operation's success response: the lowest 2xx.
func (d *Document) response(op map[string]any) (Response, error) {
	responses, _ := op["responses"].(map[string]any)
	for _, code := range sortedKeys(responses) {
		status, err := strconv.Atoi(code)
		if err != nil || status < 200 || status > 299 {
			continue
		}
		r, err := d.resolve(responses[code])
		if err != nil {
			return Response{}, fmt.Errorf("response %s: %w", code, err)
		}
		out := Response{Status: status}
		content, _ := r["content"].(map[string]any)
		switch {
		case len(content) == 0:
			out.Kind = ResponseEmpty
		case content["text/event-stream"] != nil:
			out.Kind = ResponseStream
		case content["application/json"] != nil:
			media, _ := content["application/json"].(map[string]any)
			sch, err := d.resolve(media["schema"])
			if err != nil {
				return Response{}, fmt.Errorf("response %s: %w", code, err)
			}
			out.Kind = ResponseObject
			out.Schema = refName(media["schema"])
			if sch["type"] == "array" {
				out.Kind = ResponseList
				if n := refName(sch["items"]); n != "" {
					out.Schema = n + "[]"
				}
			} else if props, ok := sch["properties"].(map[string]any); ok && op[ExtPagination] != nil {
				if data, err := d.resolve(props["data"]); err == nil && data["type"] == "array" {
					out.Kind = ResponseList
				}
			}
		default:
			return Response{}, fmt.Errorf("response %s: no JSON or event-stream content", code)
		}
		return out, nil
	}
	return Response{}, fmt.Errorf("no 2xx response")
}

// Skipped is an operation Operations left out, and why.
type Skipped struct {
	Ref
	Reason string
}

// Operations reads every operation that is under /v2/ and has an
// operationId no other operation has, as Operation does, in the order of
// Refs. An operation it cannot read, or whose scopes CheckScopes refuses, is
// left out and listed with every problem found, as is one outside /v2/, one
// without an operationId and one whose operationId an earlier one has. The
// error is Err's.
func (d *Document) Operations() ([]*Operation, []Skipped, error) {
	var ops []*Operation
	var skipped []Skipped
	seen := map[string]bool{}
	for _, r := range d.Refs() {
		where := r.Method + " " + r.Path
		switch {
		case !strings.HasPrefix(r.Path, "/v2/"):
			skipped = append(skipped, Skipped{r, where + " is not a /v2/ operation"})
			continue
		case r.ID == "":
			skipped = append(skipped, Skipped{r, where + " has no operationId"})
			continue
		case seen[r.ID]:
			skipped = append(skipped, Skipped{r, where + ": another operation has the operationId " + r.ID})
			continue
		}
		seen[r.ID] = true
		op, problems := d.Operation(r.Path, r.Method)
		if err := d.Err(); err != nil {
			return nil, nil, err
		}
		if op != nil {
			problems = CheckScopes(op.Scopes)
		}
		if len(problems) > 0 {
			skipped = append(skipped, Skipped{r, strings.Join(problems, "; ")})
			continue
		}
		ops = append(ops, op)
	}
	return ops, skipped, nil
}

func str(v any) string { s, _ := v.(string); return s }

func stringList(v any) []string {
	xs, _ := v.([]any)
	var out []string
	for _, x := range xs {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// roundTrip decodes a generic JSON value into a typed struct, refusing
// fields the struct does not know.
func roundTrip(v any, into any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	return dec.Decode(into)
}
