// Package spec reads the Meshy API v2 reference, an OpenAPI 3.1 document,
// into operations: what each one sends, which credential scopes it needs,
// how it pages or streams, and what it answers.
//
// A document comes from Decode or Parse. Decode only decodes it: it is for a
// document the caller checks itself, such as a copy kept in a repository,
// whose publication checks (Lint) a test runs. Parse is for a document
// fetched at run time and refuses one that is unusable as a whole: too
// large, not OpenAPI 3.1, without a version or without paths. It also bounds
// how far resolving $ref may expand the document's schemas.
//
// Neither reads the document's servers: where the API is, and which
// credential goes there, is for the caller to say, never for a fetched
// document. A document from Parse reads only operations under /v2/ (Head,
// Operation, Operations); Lint reports any other path.
package spec

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
)

// MaxSize is the largest document Parse reads, in bytes.
const MaxSize = 8 << 20

// MaxNodes bounds how many schema nodes Parse's document may write out as it
// resolves $ref, across all its operations: a document whose references fan
// out could otherwise grow without bound. The Meshy API v2 reference needs
// about 1,300.
const MaxNodes = 500_000

// Document is a decoded OpenAPI document. Numbers stay json.Number, so a
// schema repeats them exactly as the document writes them.
type Document struct {
	root map[string]any
	// runtime marks a document from Parse: it reads only /v2/ operations,
	// and budget is how many more schema nodes inline may write, which goes
	// below zero once the document has written too many.
	runtime bool
	budget  int
}

// Methods are the HTTP methods an OpenAPI path item may hold, in the order
// a document's operations are read.
var Methods = []string{"get", "put", "post", "delete", "patch", "head", "options", "trace"}

// Decode decodes b as an OpenAPI document without checking what it holds
// beyond its being a JSON object. Its schemas may expand without limit.
func Decode(b []byte) (*Document, error) {
	v, err := decodeJSON(b)
	if err != nil {
		return nil, err
	}
	root, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("not a JSON object")
	}
	return &Document{root: root}, nil
}

// Parse reads a document fetched at run time. It refuses one larger than
// MaxSize, one that is not a JSON object, not OpenAPI 3.1.x, without an
// info.version that reads as a version, or without paths. Its operations
// are read only under /v2/, and resolving $ref in its schemas may write out
// at most MaxNodes nodes; past that, Err says so.
func Parse(b []byte) (*Document, error) {
	if len(b) > MaxSize {
		return nil, fmt.Errorf("spec: %d bytes, more than the %d a spec may have", len(b), MaxSize)
	}
	d, err := Decode(b)
	if err != nil {
		return nil, fmt.Errorf("spec: %w", err)
	}
	d.runtime, d.budget = true, MaxNodes
	if oa := d.OpenAPI(); !strings.HasPrefix(oa, "3.1.") {
		return nil, fmt.Errorf("spec: openapi %q, want 3.1.x", oa)
	}
	version := d.Version()
	if version == "" || len(version) > 200 || strings.ContainsFunc(version, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return nil, fmt.Errorf("spec: info.version %q is not a version", version)
	}
	if paths, _ := d.root["paths"].(map[string]any); len(paths) == 0 {
		return nil, fmt.Errorf("spec: no paths")
	}
	return d, nil
}

// OpenAPI is the document's openapi field, such as "3.1.0".
func (d *Document) OpenAPI() string {
	s, _ := d.root["openapi"].(string)
	return s
}

// Version is the document's info.version.
func (d *Document) Version() string {
	s, _ := d.get("info", "version").(string)
	return s
}

// Err reports a document whose schemas expanded past MaxNodes while its
// operations were read. Once it does, every operation read after may be
// missing parameters, and the document should not be used.
func (d *Document) Err() error {
	if d.runtime && d.budget < 0 {
		return fmt.Errorf("its schemas expand past %d nodes", MaxNodes)
	}
	return nil
}

// Ref names one operation of a document.
type Ref struct {
	// Path is the path template, such as /v2/tasks/{id}.
	Path string
	// Method is the HTTP method in upper case.
	Method string
	// ID is the operationId, or "" when it has none.
	ID string
}

// Refs are every operation of the document, whatever its path, by path in
// byte order and then in the order of Methods.
func (d *Document) Refs() []Ref {
	var out []Ref
	paths, _ := d.root["paths"].(map[string]any)
	for _, p := range sortedKeys(paths) {
		item, _ := paths[p].(map[string]any)
		for _, m := range Methods {
			op, ok := item[m].(map[string]any)
			if !ok {
				continue
			}
			id, _ := op["operationId"].(string)
			out = append(out, Ref{Path: p, Method: strings.ToUpper(m), ID: id})
		}
	}
	return out
}

// operation is the raw operation object at path and method, and its path
// item.
func (d *Document) operation(path, method string) (item, op map[string]any) {
	paths, _ := d.root["paths"].(map[string]any)
	item, _ = paths[path].(map[string]any)
	op, _ = item[strings.ToLower(method)].(map[string]any)
	return item, op
}

// Extension names the catalog reads.
const (
	ExtScopes     = "x-meshy-scopes"
	ExtPagination = "x-meshy-pagination"
	ExtStream     = "x-meshy-stream"
	ExtUnion      = "x-meshy-union"
)

// Extensions are the extension values of an operation that Head reads.
type Extensions struct {
	Scopes     []string
	Pagination *Pagination
	Stream     *Stream
}

// HasExtensions reports whether the document carries x-meshy-scopes,
// x-meshy-pagination or x-meshy-stream anywhere. A document published
// before they were has none of them.
func (d *Document) HasExtensions() bool {
	found := false
	walk(d.root, "", func(_, key string, _ any) {
		if key == ExtScopes || key == ExtPagination || key == ExtStream {
			found = true
		}
	})
	return found
}

// SetExtensions gives the operation at path and method the extensions e
// holds, as if the document declared them: scopes when e has any, paging and
// streaming when e has them. A caller that knows an operation from an
// earlier copy of the document can lend it what a copy published without
// extensions lacks. Paging decides whether a GET answers a list, so it must
// be set before Head reads the operation.
func (d *Document) SetExtensions(path, method string, e Extensions) {
	_, op := d.operation(path, method)
	if op == nil {
		return
	}
	if len(e.Scopes) > 0 {
		scopes := make([]any, len(e.Scopes))
		for i, sc := range e.Scopes {
			scopes[i] = sc
		}
		op[ExtScopes] = scopes
	}
	if e.Pagination != nil {
		op[ExtPagination] = asJSON(e.Pagination)
	}
	if e.Stream != nil {
		op[ExtStream] = asJSON(e.Stream)
	}
}

// asJSON is v as decodeJSON would have read it from a document.
func asJSON(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	out, _ := decodeJSON(b)
	return out
}

func decodeJSON(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	// Anything but white space after the document is refused: More alone
	// lets a stray closing bracket through.
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		return nil, fmt.Errorf("trailing data after the JSON document")
	}
	return v, nil
}

func (d *Document) get(path ...string) any {
	var cur any = d.root
	for _, p := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[p]
	}
	return cur
}

// walk calls fn for every object key (with its value) and every array
// element (with an empty key), depth first, in sorted key order. at is the
// JSON pointer of the value.
func walk(v any, at string, fn func(at, key string, val any)) {
	switch x := v.(type) {
	case map[string]any:
		for _, k := range sortedKeys(x) {
			p := at + "/" + strings.ReplaceAll(strings.ReplaceAll(k, "~", "~0"), "/", "~1")
			fn(p, k, x[k])
			walk(x[k], p, fn)
		}
	case []any:
		for i, e := range x {
			p := fmt.Sprintf("%s/%d", at, i)
			fn(p, "", e)
			walk(e, p, fn)
		}
	}
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
