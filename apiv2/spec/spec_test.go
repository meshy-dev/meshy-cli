package spec

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

type obj = map[string]any

// fixture is a small document with one operation of each shape the reader
// handles: a create with a body and a header, a paged list, an item get, a
// delete, a stream, a singleton and a bare-array list.
func fixture() obj {
	created := obj{"202": obj{"description": "created", "content": obj{"application/json": obj{"schema": obj{"$ref": "#/components/schemas/Widget"}}}}}
	return obj{
		"openapi":  "3.1.0",
		"info":     obj{"title": "test", "version": "v1+abc"},
		"servers":  []any{obj{"url": "https://elsewhere.example"}},
		"security": []any{obj{"bearer": []any{}}},
		"paths": obj{
			"/v2/widgets": obj{
				"parameters": []any{
					obj{"name": "X-Trace", "in": "header", "schema": obj{"type": "string"}},
				},
				"post": obj{
					"operationId":    "createWidget",
					"summary":        "Create a widget",
					"description":    "Makes one.",
					"x-meshy-scopes": []any{"widget:create"},
					"parameters": []any{
						obj{"name": "X-Meshy-Locale", "in": "header", "description": "The language.", "schema": obj{"type": "string", "description": "ignored"}},
						obj{"name": "X-Trace", "in": "header", "deprecated": true, "schema": obj{"type": "string"}},
					},
					"requestBody": obj{"$ref": "#/components/requestBodies/WidgetBody"},
					"responses":   created,
				},
				"get": obj{
					"operationId":        "listWidgets",
					"x-meshy-scopes":     []any{"widget:read"},
					"x-meshy-pagination": obj{"kind": "page", "max": json.Number("50"), "params": []any{"page_num", "page_size"}},
					"parameters": []any{
						obj{"name": "page_num", "in": "query", "schema": obj{"type": "integer", "minimum": 1}},
						obj{"name": "page_size", "in": "query", "schema": obj{"type": "integer", "maximum": 50}},
					},
					"responses": obj{"200": obj{"description": "ok", "content": obj{"application/json": obj{"schema": obj{
						"type": "object", "properties": obj{"data": obj{"type": "array", "items": obj{"$ref": "#/components/schemas/Widget"}}},
					}}}}},
				},
			},
			"/v2/widgets/{id}": obj{
				"parameters": []any{obj{"$ref": "#/components/parameters/ID"}},
				"get": obj{
					"operationId": "getWidget",
					"responses":   obj{"200": obj{"$ref": "#/components/responses/WidgetOK"}},
				},
				"delete": obj{
					"operationId": "deleteWidget",
					"responses":   obj{"204": obj{"description": "gone"}},
				},
			},
			"/v2/widgets/{id}/stream": obj{
				"parameters": []any{obj{"$ref": "#/components/parameters/ID"}},
				"get": obj{
					"operationId":    "streamWidget",
					"x-meshy-stream": obj{"error_event": "error", "terminal_events": []any{"SUCCEEDED"}},
					"responses":      obj{"200": obj{"description": "events", "content": obj{"text/event-stream": obj{}}}},
				},
			},
			"/v2/balance": obj{
				"get": obj{
					"operationId": "getBalance",
					"responses":   obj{"200": obj{"description": "ok", "content": obj{"application/json": obj{"schema": obj{"type": "object"}}}}},
				},
			},
			"/v2/gadgets": obj{
				"get": obj{
					"operationId": "listGadgets",
					"responses": obj{"200": obj{"description": "ok", "content": obj{"application/json": obj{"schema": obj{
						"type": "array", "items": obj{"$ref": "#/components/schemas/Widget"},
					}}}}},
				},
			},
		},
		"components": obj{
			"securitySchemes": obj{"bearer": obj{"type": "http", "scheme": "bearer", "x-meshy-scopes": []any{"widget:read", "widget:create", "widget:read"}}},
			"parameters": obj{
				"ID": obj{"name": "id", "in": "path", "required": true, "schema": obj{"type": "string", "description": "The widget's id."}},
			},
			"requestBodies": obj{
				"WidgetBody": obj{"content": obj{"application/json": obj{"schema": obj{"$ref": "#/components/schemas/WidgetInput"}}}},
			},
			"responses": obj{
				"WidgetOK": obj{"description": "ok", "content": obj{"application/json": obj{"schema": obj{"$ref": "#/components/schemas/Widget"}}}},
			},
			"schemas": obj{
				"Widget": obj{"type": "object", "properties": obj{"id": obj{"type": "string"}}},
				"Shape":  obj{"type": "string", "enum": []any{"round", "square"}, "description": "The shape."},
				"WidgetInput": obj{
					"type":        "object",
					"description": "What to make.",
					"required":    []any{"name"},
					"properties": obj{
						"name":  obj{"type": "string", "maxLength": 20, "description": "Its name."},
						"shape": obj{"$ref": "#/components/schemas/Shape", "description": "Overrides the shape's own."},
						"size":  obj{"type": []any{"number", "null"}, "default": 1.5, "minimum": 0},
					},
				},
			},
		},
	}
}

func encode(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func parse(t *testing.T, v any) *Document {
	t.Helper()
	d, err := Parse(encode(t, v))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return d
}

func TestOperations(t *testing.T) {
	d := parse(t, fixture())
	ops, skipped, err := d.Operations()
	if err != nil || len(skipped) != 0 {
		t.Fatalf("Operations: err %v, skipped %v", err, skipped)
	}
	got := map[string]*Operation{}
	var ids []string
	for _, op := range ops {
		got[op.ID] = op
		ids = append(ids, op.ID)
	}
	// By path, then in the order of Methods.
	wantIDs := []string{"getBalance", "listGadgets", "listWidgets", "createWidget", "getWidget", "deleteWidget", "streamWidget"}
	if !slices.Equal(ids, wantIDs) {
		t.Fatalf("operations %v, want %v", ids, wantIDs)
	}

	create := got["createWidget"]
	if create.Method != "POST" || create.Path != "/v2/widgets" || create.Summary != "Create a widget" ||
		!slices.Equal(create.Scopes, []string{"widget:create"}) || create.BodyDescription != "What to make." {
		t.Fatalf("create = %+v", create)
	}
	if want := (Response{Status: 202, Kind: ResponseObject, Schema: "Widget"}); create.Response != want {
		t.Fatalf("create response %+v, want %+v", create.Response, want)
	}
	var names []string
	for _, p := range create.Params {
		names = append(names, p.In+" "+p.Name)
	}
	// Headers in declared order, the path item's first, an operation's
	// parameter replacing the path item's of the same name; then the body
	// fields by name.
	if want := []string{"header X-Trace", "header X-Meshy-Locale", "body name", "body shape", "body size"}; !slices.Equal(names, want) {
		t.Fatalf("create params %v, want %v", names, want)
	}
	locale := create.Param("X-Meshy-Locale")
	if locale.Description != "The language." || locale.Schema["description"] != nil {
		t.Fatalf("a parameter's own description wins and leaves the schema: %+v", locale)
	}
	if trace := create.Param("X-Trace"); trace.Schema["deprecated"] != true {
		t.Fatalf("the operation's deprecated X-Trace replaces the path item's: %+v", trace)
	}
	shape := create.Param("shape")
	if shape.Description != "Overrides the shape's own." || !reflect.DeepEqual(shape.Schema["enum"], []any{"round", "square"}) || shape.Required {
		t.Fatalf("a $ref's sibling description is laid over its target: %+v", shape)
	}
	if name := create.Param("name"); !name.Required || name.Schema["maxLength"] != json.Number("20") {
		t.Fatalf("name = %+v: required, and numbers as the document writes them", name)
	}

	list := got["listWidgets"]
	if want := (Response{Status: 200, Kind: ResponseList}); list.Response != want {
		t.Fatalf("paged list response %+v, want %+v", list.Response, want)
	}
	if want := (&Pagination{Kind: "page", Max: 50, Params: []string{"page_num", "page_size"}}); !reflect.DeepEqual(list.Pagination, want) {
		t.Fatalf("pagination %+v, want %+v", list.Pagination, want)
	}

	get := got["getWidget"]
	if len(get.Params) != 1 || !reflect.DeepEqual(get.Params[0], Param{Name: "id", In: InPath, Required: true, Description: "The widget's id.", Schema: obj{"type": "string"}}) {
		t.Fatalf("get params %+v", get.Params)
	}
	if get.Param("id") != nil {
		t.Fatalf("Param finds no path parameter")
	}
	if want := (Response{Status: 200, Kind: ResponseObject, Schema: "Widget"}); get.Response != want {
		t.Fatalf("get response %+v, want %+v", get.Response, want)
	}
	if got["deleteWidget"].Response.Kind != ResponseEmpty || got["streamWidget"].Response.Kind != ResponseStream ||
		got["getBalance"].Response.Kind != ResponseObject {
		t.Fatalf("delete, stream, balance responses: %+v %+v %+v", got["deleteWidget"].Response, got["streamWidget"].Response, got["getBalance"].Response)
	}
	if want := (&Stream{ErrorEvent: "error", TerminalEvents: []string{"SUCCEEDED"}}); !reflect.DeepEqual(got["streamWidget"].Stream, want) {
		t.Fatalf("stream %+v", got["streamWidget"].Stream)
	}
	if want := (Response{Status: 200, Kind: ResponseList, Schema: "Widget[]"}); got["listGadgets"].Response != want {
		t.Fatalf("bare array response %+v, want %+v", got["listGadgets"].Response, want)
	}
}

// The same document always reads the same: maps are walked in order.
func TestOperationsAreDeterministic(t *testing.T) {
	b := encode(t, fixture())
	first := ""
	for range 20 {
		d, err := Parse(b)
		if err != nil {
			t.Fatal(err)
		}
		ops, _, err := d.Operations()
		if err != nil {
			t.Fatal(err)
		}
		s := string(encode(t, ops))
		if first == "" {
			first = s
		} else if s != first {
			t.Fatal("two reads of one document differ")
		}
	}
}

func TestParseRefuses(t *testing.T) {
	for _, tc := range []struct {
		name string
		doc  func() []byte
		want string
	}{
		// 8 MiB is the limit the CLI has always had; one byte more is refused.
		{"too large", func() []byte { return padded(t, 8<<20+1) }, "8388609 bytes, more than the 8388608"},
		{"not JSON", func() []byte { return []byte(`{`) }, "spec: unexpected EOF"},
		{"trailing data", func() []byte { return []byte(`{} {}`) }, "trailing data"},
		{"a closing brace after it", func() []byte { return append(encode(t, fixture()), '}') }, "trailing data"},
		{"a closing bracket after it", func() []byte { return append(encode(t, fixture()), ']') }, "trailing data"},
		{"not an object", func() []byte { return []byte(`[]`) }, "spec: not a JSON object"},
		{"OpenAPI 3.0", func() []byte { s := fixture(); s["openapi"] = "3.0.3"; return encode(t, s) }, `openapi "3.0.3", want 3.1.x`},
		{"no version", func() []byte { s := fixture(); s["info"] = obj{}; return encode(t, s) }, "is not a version"},
		{"control character in the version", func() []byte { s := fixture(); s["info"] = obj{"version": "1\n2"}; return encode(t, s) }, "is not a version"},
		{"no paths", func() []byte { s := fixture(); s["paths"] = obj{}; return encode(t, s) }, "spec: no paths"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(tc.doc())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want one containing %q", err, tc.want)
			}
		})
	}
}

// padded is the fixture with whitespace after it, n bytes in all.
func padded(t *testing.T, n int) []byte {
	b := encode(t, fixture())
	return append(b, bytes.Repeat([]byte(" "), n-len(b))...)
}

// A document of exactly 8 MiB is read.
func TestParseTakesEightMiB(t *testing.T) {
	if _, err := Parse(padded(t, 8<<20)); err != nil {
		t.Fatal(err)
	}
}

// A document from Parse reads only /v2/ operations, one at a time as in
// Operations; Decode reads any, so Lint and a build can report them.
func TestRuntimeReadsOnlyV2(t *testing.T) {
	s := fixture()
	s["paths"].(obj)["/v1/old"] = obj{"get": obj{"operationId": "old", "responses": obj{"200": obj{"description": "ok"}}}}
	d := parse(t, s)
	want := []string{"GET /v1/old: not a /v2/ operation"}
	if op, problems := d.Head("/v1/old", "GET"); op != nil || !slices.Equal(problems, want) {
		t.Fatalf("Head = %+v, %q", op, problems)
	}
	if op, problems := d.Operation("/v1/old", "GET"); op != nil || !slices.Equal(problems, want) {
		t.Fatalf("Operation = %+v, %q", op, problems)
	}
	if op, problems := mustDecode(t, s).Operation("/v1/old", "GET"); op == nil || len(problems) != 0 {
		t.Fatalf("Decode's Operation = %+v, %q", op, problems)
	}
}

// A document whose references fan out is stopped once it has written
// MaxNodes schema nodes, and Operations fails rather than give operations
// with parameters missing.
func TestParseBoundsExpansion(t *testing.T) {
	s := fixture()
	schemas := s["components"].(obj)["schemas"].(obj)
	// Level i holds ten references to level i+1: 10^6 nodes inline.
	for i := range 6 {
		props := obj{}
		for j := range 10 {
			props[fmt.Sprint("p", j)] = obj{"$ref": fmt.Sprintf("#/components/schemas/L%d", i+1)}
		}
		schemas[fmt.Sprintf("L%d", i)] = obj{"type": "object", "properties": props}
	}
	schemas["L6"] = obj{"type": "string"}
	s["paths"].(obj)["/v2/widgets"].(obj)["get"].(obj)["parameters"] = []any{obj{"name": "q", "in": "query", "schema": obj{"$ref": "#/components/schemas/L0"}}}
	d := parse(t, s)
	if _, _, err := d.Operations(); err == nil || !strings.Contains(err.Error(), "expand past") {
		t.Fatalf("err = %v, want the expansion bound", err)
	}
	// Decode sets no bound.
	if d, err := Decode(encode(t, s)); err != nil || d.Err() != nil {
		t.Fatalf("Decode: %v %v", err, d.Err())
	}
}

func TestOperationProblems(t *testing.T) {
	op := func(s obj, path, method string) obj {
		return s["paths"].(obj)[path].(obj)[method].(obj)
	}
	for _, tc := range []struct {
		name   string
		change func(s obj)
		path   string
		method string
		want   []string
	}{
		{"undeclared path parameter", func(s obj) { delete(s["paths"].(obj)["/v2/widgets/{id}"].(obj), "parameters") }, "/v2/widgets/{id}", "get",
			[]string{"GET /v2/widgets/{id}: path parameter {id} is not declared"}},
		{"path parameter not in the path", func(s obj) {
			op(s, "/v2/balance", "get")["parameters"] = []any{obj{"name": "x", "in": "path", "schema": obj{"type": "string"}}}
		}, "/v2/balance", "get", []string{"GET /v2/balance: path parameter x is not in the path"}},
		{"cookie", func(s obj) {
			op(s, "/v2/balance", "get")["parameters"] = []any{obj{"name": "c", "in": "cookie", "schema": obj{"type": "string"}}}
		}, "/v2/balance", "get", []string{`GET /v2/balance: parameter c is in "cookie", which is not supported`}},
		{"no schema", func(s obj) {
			op(s, "/v2/balance", "get")["parameters"] = []any{obj{"name": "q", "in": "query"}}
		}, "/v2/balance", "get", []string{"GET /v2/balance: parameter q has no schema"}},
		{"dangling $ref", func(s obj) {
			op(s, "/v2/balance", "get")["parameters"] = []any{obj{"$ref": "#/components/parameters/Nope"}}
		}, "/v2/balance", "get", []string{`GET /v2/balance: parameter: $ref "#/components/parameters/Nope" does not resolve`}},
		{"remote $ref", func(s obj) {
			op(s, "/v2/balance", "get")["parameters"] = []any{obj{"name": "q", "in": "query", "schema": obj{"$ref": "other.json#/x"}}}
		}, "/v2/balance", "get", []string{`GET /v2/balance: parameter q: $ref "other.json#/x" is not a local reference`}},
		{"recursive schema", func(s obj) {
			s["components"].(obj)["schemas"].(obj)["Loop"] = obj{"type": "object", "properties": obj{"next": obj{"$ref": "#/components/schemas/Loop"}}}
			op(s, "/v2/balance", "get")["parameters"] = []any{obj{"name": "q", "in": "query", "schema": obj{"$ref": "#/components/schemas/Loop"}}}
		}, "/v2/balance", "get", []string{"GET /v2/balance: parameter q: recursive schema at #/components/schemas/Loop"}},
		{"$ref cycle", func(s obj) {
			s["components"].(obj)["parameters"].(obj)["A"] = obj{"$ref": "#/components/parameters/B"}
			s["components"].(obj)["parameters"].(obj)["B"] = obj{"$ref": "#/components/parameters/A"}
			op(s, "/v2/balance", "get")["parameters"] = []any{obj{"$ref": "#/components/parameters/A"}}
		}, "/v2/balance", "get", []string{"GET /v2/balance: parameter: $ref cycle at #/components/parameters/A"}},
		{"body allOf", func(s obj) {
			op(s, "/v2/widgets", "post")["requestBody"] = obj{"content": obj{"application/json": obj{"schema": obj{"allOf": []any{obj{"type": "object"}}}}}}
		}, "/v2/widgets", "post", []string{"POST /v2/widgets: request body uses allOf; only a plain object maps to parameters"}},
		{"body not JSON", func(s obj) {
			op(s, "/v2/widgets", "post")["requestBody"] = obj{"content": obj{"text/plain": obj{}}}
		}, "/v2/widgets", "post", []string{"POST /v2/widgets: request body text/plain: only application/json is supported"}},
		{"body not an object", func(s obj) {
			op(s, "/v2/widgets", "post")["requestBody"] = obj{"content": obj{"application/json": obj{"schema": obj{"type": "array"}}}}
		}, "/v2/widgets", "post", []string{"POST /v2/widgets: request body is array, not an object"}},
		{"body requires an undefined field", func(s obj) {
			s["components"].(obj)["schemas"].(obj)["WidgetInput"].(obj)["required"] = []any{"nope"}
		}, "/v2/widgets", "post", []string{"POST /v2/widgets: request body requires nope, which it does not define"}},
		{"broken extensions and no 2xx", func(s obj) {
			o := op(s, "/v2/balance", "get")
			o["x-meshy-pagination"] = obj{"max": "fifty"}
			o["x-meshy-stream"] = obj{"nope": true}
			o["responses"] = obj{"400": obj{"description": "bad"}}
		}, "/v2/balance", "get", []string{
			"GET /v2/balance: x-meshy-pagination: json: cannot unmarshal string into Go struct field Pagination.max of type int",
			`GET /v2/balance: x-meshy-stream: json: unknown field "nope"`,
			"GET /v2/balance: no 2xx response",
		}},
		{"no JSON success", func(s obj) {
			op(s, "/v2/balance", "get")["responses"] = obj{"200": obj{"description": "ok", "content": obj{"application/xml": obj{}}}}
		}, "/v2/balance", "get", []string{"GET /v2/balance: response 200: no JSON or event-stream content"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := fixture()
			tc.change(s)
			got, problems := parse(t, s).Operation(tc.path, tc.method)
			if got != nil || !slices.Equal(problems, tc.want) {
				t.Fatalf("Operation = %+v, problems\n%q\nwant\n%q", got, problems, tc.want)
			}
		})
	}
}

// Head reads what an operation is without its parameters; a broken
// extension is a problem but leaves the operation.
func TestHeadThenParams(t *testing.T) {
	s := fixture()
	s["paths"].(obj)["/v2/widgets"].(obj)["post"].(obj)["x-meshy-stream"] = obj{"nope": true}
	d := parse(t, s)
	op, problems := d.Head("/v2/widgets", "post")
	if op == nil || op.ID != "createWidget" || len(op.Params) != 0 || len(problems) != 1 {
		t.Fatalf("Head = %+v, %q", op, problems)
	}
	if more := d.Params(op); len(more) != 0 || len(op.Params) != 5 {
		t.Fatalf("Params = %q, %d params", more, len(op.Params))
	}
	if op, problems := d.Head("/v2/nope", "get"); op != nil || len(problems) != 1 {
		t.Fatalf("Head of a missing operation = %+v, %q", op, problems)
	}
}

func TestOperationsSkips(t *testing.T) {
	s := fixture()
	paths := s["paths"].(obj)
	paths["/v1/old"] = obj{"get": obj{"operationId": "old", "responses": obj{"200": obj{"description": "ok"}}}}
	paths["/v2/anon"] = obj{"get": obj{"responses": obj{"200": obj{"description": "ok"}}}}
	paths["/v2/twin"] = obj{"get": obj{"operationId": "getBalance", "responses": obj{"200": obj{"description": "ok"}}}}
	paths["/v2/scoped"] = obj{"get": obj{"operationId": "scoped", "x-meshy-scopes": []any{"a b"}, "responses": obj{"200": obj{"description": "ok"}}}}
	paths["/v2/broken"] = obj{"get": obj{"operationId": "broken", "responses": obj{}}}
	ops, skipped, err := parse(t, s).Operations()
	if err != nil || len(ops) != 7 {
		t.Fatalf("Operations: %d operations, err %v", len(ops), err)
	}
	var got []string
	for _, sk := range skipped {
		got = append(got, sk.ID+"|"+sk.Reason)
	}
	want := []string{
		"old|GET /v1/old is not a /v2/ operation",
		"|GET /v2/anon has no operationId",
		"broken|GET /v2/broken: no 2xx response",
		`scoped|x-meshy-scopes holds "a b", not a scope name`,
		"getBalance|GET /v2/twin: another operation has the operationId getBalance",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("skipped\n%q\nwant\n%q", got, want)
	}
}

func TestLint(t *testing.T) {
	if problems := mustDecode(t, fixture()).Lint(); len(problems) != 0 {
		t.Fatalf("the fixture: %q", problems)
	}
	s := fixture()
	s["openapi"] = "3.0.0"
	s["info"].(obj)["description"] = "Fixed in ABC-123, as MPEG-4 always was."
	s["info"].(obj)["x-internal"] = true
	paths := s["paths"].(obj)
	paths["/v1/old"] = obj{"get": obj{"operationId": "old", "responses": obj{}}}
	paths["/v2/anon"] = obj{"post": obj{"responses": obj{}}}
	paths["/v2/twin"] = obj{"get": obj{"operationId": "getBalance", "responses": obj{}}}
	got := mustDecode(t, s).Lint()
	want := []string{
		`spec: openapi "3.0.0", want 3.1.x`,
		`spec /info/description: text names "ABC-123", which looks like an issue key`,
		"spec /info/x-internal: extension x-internal is not allowed",
		"spec: path /v1/old is not under /v2/",
		"POST /v2/anon: no operationId",
		"GET /v2/twin: operationId getBalance also names GET /v2/balance",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("Lint\n%q\nwant\n%q", got, want)
	}
}

func mustDecode(t *testing.T, v any) *Document {
	t.Helper()
	d, err := Decode(encode(t, v))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestScopes(t *testing.T) {
	scopes, problems := parse(t, fixture()).Scopes()
	if !slices.Equal(scopes, []string{"widget:create", "widget:read"}) || len(problems) != 0 {
		t.Fatalf("Scopes = %v, %q", scopes, problems)
	}
	s := fixture()
	s["security"] = []any{obj{"bearer": []any{}, "missing": []any{}}}
	s["components"].(obj)["securitySchemes"].(obj)["bearer"].(obj)["x-meshy-scopes"] = []any{"ok", "not ok", 3}
	scopes, problems = parse(t, s).Scopes()
	want := []string{
		"spec security scheme bearer: x-meshy-scopes holds not ok, not a scope name",
		"spec security scheme bearer: x-meshy-scopes holds 3, not a scope name",
		"spec security: missing is not a security scheme",
	}
	if !slices.Equal(scopes, []string{"ok"}) || !slices.Equal(problems, want) {
		t.Fatalf("Scopes = %v,\n%q\nwant\n%q", scopes, problems, want)
	}
	if got := CheckScopes([]string{"task:read", "", "a\"b", strings.Repeat("a", 101)}); len(got) != 3 {
		t.Fatalf("CheckScopes = %q", got)
	}
}

// A document published without extensions can be lent them: paging turns
// a GET into a list, and the document then has them.
func TestSetExtensions(t *testing.T) {
	s := fixture()
	var strip func(v any)
	strip = func(v any) {
		switch x := v.(type) {
		case obj:
			for k, e := range x {
				if strings.HasPrefix(k, "x-meshy-") {
					delete(x, k)
				} else {
					strip(e)
				}
			}
		case []any:
			for _, e := range x {
				strip(e)
			}
		}
	}
	strip(s)
	d := parse(t, s)
	if d.HasExtensions() {
		t.Fatal("HasExtensions of a document without them")
	}
	if op, _ := d.Operation("/v2/widgets", "GET"); op.Response.Kind != ResponseObject || op.Pagination != nil {
		t.Fatalf("without paging: %+v", op)
	}
	d.SetExtensions("/v2/widgets", "GET", Extensions{Scopes: []string{"widget:read"}, Pagination: &Pagination{Kind: "page", Max: 50}})
	d.SetExtensions("/v2/nope", "GET", Extensions{Scopes: []string{"x"}})
	op, problems := d.Operation("/v2/widgets", "GET")
	if len(problems) != 0 || op.Response.Kind != ResponseList || !slices.Equal(op.Scopes, []string{"widget:read"}) ||
		!reflect.DeepEqual(op.Pagination, &Pagination{Kind: "page", Max: 50}) || !d.HasExtensions() {
		t.Fatalf("lent: %+v %q", op, problems)
	}
}

func TestTypes(t *testing.T) {
	for _, tc := range []struct {
		schema   obj
		types    []string
		nullable bool
	}{
		{obj{"type": "string"}, []string{"string"}, false},
		{obj{"type": []any{"integer", "null"}}, []string{"integer"}, true},
		{obj{"type": "null"}, nil, true},
		{obj{}, nil, false},
	} {
		if got := Types(tc.schema); !slices.Equal(got, tc.types) || Nullable(tc.schema) != tc.nullable {
			t.Errorf("%v: Types %v, Nullable %v", tc.schema, got, Nullable(tc.schema))
		}
	}
}

// The Meshy API v2 reference this repository carries reads in full and
// passes Lint. The file is not part of the module, so the test is skipped
// where it is missing.
func TestRepositorySpec(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "spec", "openapi.v2.json"))
	if os.IsNotExist(err) {
		t.Skip("no spec/openapi.v2.json beside the module")
	}
	if err != nil {
		t.Fatal(err)
	}
	d, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	if problems := d.Lint(); len(problems) != 0 {
		t.Fatalf("Lint: %q", problems)
	}
	ops, skipped, err := d.Operations()
	if err != nil || len(skipped) != 0 || len(ops) == 0 {
		t.Fatalf("Operations: %d, skipped %v, err %v", len(ops), skipped, err)
	}
	for _, op := range ops {
		if !strings.HasPrefix(op.Path, "/v2/") || op.ID == "" {
			t.Errorf("%+v", op)
		}
		if _, err := op.InputSchema(Projection{}); err != nil {
			t.Errorf("InputSchema: %v", err)
		}
	}
}
