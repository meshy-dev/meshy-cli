// Package request checks a call of an API operation against the
// parameters the spec gives the operation, before anything is sent, and
// turns a checked call into the HTTP call that sends it.
//
// The checks are the ones a client can make without the server: a
// required parameter is there and not empty, each value has the JSON type
// its schema asks for (nested objects and arrays included), at most one
// parameter of each exclusive group is sent, and at least one of each
// one-of group is. A value outside an enum is not refused, only reported:
// the server decides, so a value it learned after the spec was read still
// works. Every other keyword (minimum, maxLength, format, …) is left to the
// server.
package request

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/meshy-dev/meshy-cli/apiv2/client"
	"github.com/meshy-dev/meshy-cli/apiv2/spec"
)

// Values are the values of one call, keyed by wire name. Values are what
// JSON decoding yields (string, bool, json.Number, []any, map[string]any,
// nil); Go integer and float types are accepted for numbers too.
type Values struct {
	Path   map[string]string
	Query  map[string]any
	Header map[string]any
	Body   map[string]any
}

// SetBody sets a body field, making Body when it is nil. A dotted field
// (options.include_result_json) is set inside its object, which is made
// when missing and otherwise keeps its other fields.
func (v *Values) SetBody(field string, x any) error {
	if v.Body == nil {
		v.Body = map[string]any{}
	}
	keys := strings.Split(field, ".")
	m := v.Body
	for _, k := range keys[:len(keys)-1] {
		next, ok := m[k].(map[string]any)
		if !ok {
			if _, set := m[k]; set {
				return fmt.Errorf("%s is not a JSON object, so it has no field %s", k, field)
			}
			next = map[string]any{}
			m[k] = next
		}
		m = next
	}
	m[keys[len(keys)-1]] = x
	return nil
}

// Kind is what is wrong with a call.
type Kind string

// Kinds of problem.
const (
	// Missing: a path parameter has no value, or a required parameter is
	// not there.
	Missing Kind = "missing"
	// Empty: a required parameter is the empty string.
	Empty Kind = "empty"
	// WrongType: a value, or a value inside it, does not have the JSON type
	// its schema asks for, or a nested object lacks a required property.
	WrongType Kind = "wrong_type"
	// Exclusive: more than one parameter of an exclusive group is sent.
	Exclusive Kind = "exclusive"
	// OneOf: no parameter of a one-of group is sent.
	OneOf Kind = "one_of"
)

// Problem is one reason a call is refused before it is sent.
type Problem struct {
	Kind Kind
	// Params are the parameters it is about: one, or for Exclusive each
	// one of the group that was sent and for OneOf the whole group, in the
	// group's order.
	Params []spec.Param
	// Message says what is wrong in words, without naming the parameter
	// (WrongType's names the place inside the value, as "items[0]: ").
	Message string
}

// Warning is a value outside the known values of an enum: it is sent as
// it is.
type Warning struct {
	Param   spec.Param
	Message string
}

// Check checks v against params (an operation's, as spec.Operation.Params
// lists them) and two kinds of group, each a list of wire names of query,
// header or body parameters: a call may send at most one of an exclusive
// group and must send at least one of a one-of group. Exactly one is a group
// given as both. A one-of group that names a parameter not in params is not
// checked. The problems come in the order of params, each parameter's in the
// order found, then the exclusive groups', then the one-of groups'. A call
// with no problem may still have warnings.
func Check(params []spec.Param, exclusive, oneOf [][]string, v Values) ([]Problem, []Warning) {
	var problems []Problem
	var warnings []Warning
	for _, p := range params {
		if p.In == spec.InPath {
			if x, ok := v.Path[p.Name]; !ok || x == "" {
				problems = append(problems, Problem{Kind: Missing, Params: []spec.Param{p}, Message: "missing"})
			}
			continue
		}
		x, ok := lookup(v, p)
		if !ok {
			if p.Required {
				problems = append(problems, Problem{Kind: Missing, Params: []spec.Param{p}, Message: "missing; it is required"})
			}
			continue
		}
		if p.Required && x == "" {
			problems = append(problems, Problem{Kind: Empty, Params: []spec.Param{p}, Message: "empty; it is required"})
			continue
		}
		for _, msg := range checkType(p.Schema, x, "") {
			problems = append(problems, Problem{Kind: WrongType, Params: []spec.Param{p}, Message: msg})
		}
		for _, msg := range checkEnum(p.Schema, x, "") {
			warnings = append(warnings, Warning{Param: p, Message: msg})
		}
	}
	for _, group := range exclusive {
		if _, sent := groupParams(params, group, v, isSent); len(sent) > 1 {
			problems = append(problems, Problem{Kind: Exclusive, Params: sent, Message: "send at most one of " + joinNames(sent)})
		}
	}
	for _, group := range oneOf {
		if known, sent := groupParams(params, group, v, isInput); len(sent) == 0 && len(known) == len(group) {
			problems = append(problems, Problem{Kind: OneOf, Params: known, Message: "send one of " + joinNames(known)})
		}
	}
	return problems, warnings
}

// groupParams are the parameters a group names that are in params, and those
// of them whose value in v counts as sent.
func groupParams(params []spec.Param, group []string, v Values, counts func(any) bool) (known, sent []spec.Param) {
	for _, name := range group {
		i := slices.IndexFunc(params, func(p spec.Param) bool { return p.In != spec.InPath && p.Name == name })
		if i < 0 {
			continue
		}
		known = append(known, params[i])
		if x, ok := lookup(v, params[i]); ok && counts(x) {
			sent = append(sent, params[i])
		}
	}
	return known, sent
}

func joinNames(ps []spec.Param) string {
	names := make([]string, len(ps))
	for i, p := range ps {
		names[i] = p.Name
	}
	return strings.Join(names, ", ")
}

// isSent says whether a value counts as sent for an exclusive group: null and
// a blank string do not. The API reads an empty string, and a prompt of only
// spaces, as not sent; a blank ID or URL it may still refuse, which this
// leaves to it rather than refusing a request the API would accept.
func isSent(v any) bool {
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s) != ""
	}
	return v != nil
}

// isInput says whether a value counts as sent for a one-of group: as isSent,
// but an empty list does not either, since it gives the API nothing to work
// on. Beside another field of an exclusive group it does count: the API
// refuses some lists for being empty.
func isInput(v any) bool {
	if list, ok := v.([]any); ok {
		return len(list) > 0
	}
	return isSent(v)
}

// lookup is the value of a query, header or body parameter; a dotted body
// field is looked up inside its object.
func lookup(v Values, p spec.Param) (any, bool) {
	var m map[string]any
	switch p.In {
	case spec.InQuery:
		m = v.Query
	case spec.InHeader:
		m = v.Header
	case spec.InBody:
		var x any = v.Body
		for k := range strings.SplitSeq(p.Name, ".") {
			m, ok := x.(map[string]any)
			if !ok {
				return nil, false
			}
			if x, ok = m[k]; !ok {
				return nil, false
			}
		}
		return x, true
	}
	x, ok := m[p.Name]
	return x, ok
}

// checkType reports where v does not have the JSON type s asks for, and a
// missing required property of a nested object. It reads type, items,
// properties and required; a schema without a type, and every other keyword
// (enum, minimum, maxLength, format, …), is left to the server.
func checkType(s map[string]any, v any, at string) []string {
	if v == nil {
		if spec.Nullable(s) || len(spec.Types(s)) == 0 {
			return nil
		}
		return []string{at + "must not be null"}
	}
	types := spec.Types(s)
	if len(types) == 0 {
		return nil
	}
	got := jsonType(v)
	if !slices.Contains(types, got) && !(got == "integer" && slices.Contains(types, "number")) {
		return []string{fmt.Sprintf("%swant %s, got %s", at, strings.Join(types, " or "), describe(v, got))}
	}
	switch got {
	case "array":
		items, _ := s["items"].(map[string]any)
		if items == nil {
			return nil
		}
		var out []string
		for i, x := range v.([]any) {
			out = append(out, checkType(items, x, fmt.Sprintf("%s[%d]: ", strings.TrimSuffix(at, ": "), i))...)
		}
		return out
	case "object":
		obj := v.(map[string]any)
		props, _ := s["properties"].(map[string]any)
		var out []string
		if req, ok := s["required"].([]any); ok {
			for _, r := range req {
				if name, ok := r.(string); ok {
					if _, present := obj[name]; !present {
						out = append(out, fmt.Sprintf("%s%s is required", prefix(at), name))
					}
				}
			}
		}
		keys := make([]string, 0, len(obj))
		for k := range obj {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			ps, ok := props[k].(map[string]any)
			if !ok {
				continue
			}
			out = append(out, checkType(ps, obj[k], prefix(at)+k+": ")...)
		}
		return out
	}
	return nil
}

// checkEnum reports values outside an enum, recursing like checkType.
func checkEnum(s map[string]any, v any, at string) []string {
	if v == nil {
		return nil
	}
	if e, ok := s["enum"].([]any); ok && !containsValue(e, v) {
		return []string{fmt.Sprintf("%s%s is not one of the known values (%s); sending it anyway", at, display(v), list(e))}
	}
	switch x := v.(type) {
	case []any:
		items, _ := s["items"].(map[string]any)
		if items == nil {
			return nil
		}
		var out []string
		for _, it := range x {
			out = append(out, checkEnum(items, it, at)...)
		}
		return out
	case map[string]any:
		props, _ := s["properties"].(map[string]any)
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		var out []string
		for _, k := range keys {
			if ps, ok := props[k].(map[string]any); ok {
				out = append(out, checkEnum(ps, x[k], prefix(at)+k+": ")...)
			}
		}
		return out
	}
	return nil
}

func prefix(at string) string {
	if at == "" {
		return ""
	}
	return strings.TrimSuffix(at, ": ") + "."
}

// jsonType is the JSON Schema type of a decoded value; a whole number is
// "integer".
func jsonType(v any) string {
	switch x := v.(type) {
	case string:
		return "string"
	case bool:
		return "boolean"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	case json.Number:
		if _, err := x.Int64(); err == nil {
			return "integer"
		}
		if f, err := x.Float64(); err == nil && f == math.Trunc(f) && !math.IsInf(f, 0) {
			return "integer"
		}
		return "number"
	case float64:
		if x == math.Trunc(x) && !math.IsInf(x, 0) {
			return "integer"
		}
		return "number"
	case float32:
		return jsonType(float64(x))
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return "integer"
	}
	return fmt.Sprintf("%T", v)
}

func describe(v any, t string) string {
	switch t {
	case "string":
		return fmt.Sprintf("the string %q", v)
	case "array", "object":
		return "an " + t
	}
	return fmt.Sprintf("%s %s", article(t), display(v))
}

func article(t string) string {
	if strings.IndexByte("aeiou", t[0]) >= 0 {
		return "an " + t
	}
	return "a " + t
}

func display(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

func list(e []any) string {
	parts := make([]string, len(e))
	for i, x := range e {
		parts[i] = display(x)
	}
	return strings.Join(parts, ", ")
}

func containsValue(e []any, v any) bool {
	for _, x := range e {
		if equalValue(x, v) {
			return true
		}
	}
	return false
}

// equalValue compares two decoded scalars; numbers compare by value whatever
// their Go type.
func equalValue(a, b any) bool {
	if fa, ok := number(a); ok {
		fb, ok := number(b)
		return ok && fa == fb
	}
	return a == b
}

func number(v any) (float64, bool) {
	switch x := v.(type) {
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int8:
		return float64(x), true
	case int16:
		return float64(x), true
	case int32:
		return float64(x), true
	case int64:
		return float64(x), true
	case uint:
		return float64(x), true
	case uint8:
		return float64(x), true
	case uint16:
		return float64(x), true
	case uint32:
		return float64(x), true
	case uint64:
		return float64(x), true
	}
	return 0, false
}

// PathError is a path parameter whose value would change the path rather
// than fill one segment of it.
type PathError struct {
	Param spec.Param
	Value string
}

func (e *PathError) Error() string {
	return fmt.Sprintf("path parameter %s cannot be %q", e.Param.Name, e.Value)
}

// Call turns a checked call of the operation at method and path (the
// template) into the HTTP call that sends it: path parameters escaped into
// the path, query parameters as one value per element of a list (JSON for
// an object), header parameters as text, and the body as JSON when the
// operation has body parameters (an empty object when none was given).
// The error is a *PathError for a path value of "." or "..", or the body's
// encoding error.
func Call(method, path string, params []spec.Param, v Values) (client.Call, error) {
	call := client.Call{Method: method, Path: path, Query: url.Values{}, Header: http.Header{}}
	hasBody := false
	for _, p := range params {
		switch p.In {
		case spec.InPath:
			x := v.Path[p.Name]
			if x == "." || x == ".." {
				return client.Call{}, &PathError{Param: p, Value: x}
			}
			call.Path = strings.ReplaceAll(call.Path, "{"+p.Name+"}", url.PathEscape(x))
		case spec.InBody:
			hasBody = true
		case spec.InQuery:
			if x, ok := v.Query[p.Name]; ok {
				for _, s := range queryValues(x) {
					call.Query.Add(p.Name, s)
				}
			}
		case spec.InHeader:
			if x, ok := v.Header[p.Name]; ok && x != nil {
				call.Header.Set(p.Name, scalarText(x))
			}
		}
	}
	if hasBody {
		body := v.Body
		if body == nil {
			body = map[string]any{}
		}
		b, err := json.Marshal(body)
		if err != nil {
			return client.Call{}, err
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
