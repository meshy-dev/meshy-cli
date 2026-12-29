package build

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/catalog"
)

// runtime builds spec at run time against base.
func runtime(t *testing.T, spec obj, overlay string, base *catalog.Catalog, require ...string) (*catalog.Catalog, *Report) {
	t.Helper()
	b, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	cat, r, err := Runtime(RuntimeInputs{Spec: b, Overlay: []byte(overlay), Base: base, Require: require})
	if err != nil {
		t.Fatalf("Runtime: %v", err)
	}
	return cat, r
}

// fixtureBase is the fixture's catalog as cmd/catalog-gen builds it.
func fixtureBase(t *testing.T) *catalog.Catalog {
	t.Helper()
	return build(t, inputs(t, fixture(), fixtureOverlay))
}

func notesOf(r *Report, kind string) []string {
	var out []string
	for _, n := range r.Notes {
		if n.Kind == kind {
			out = append(out, n.Command+"|"+n.Operation+"|"+n.Message)
		}
	}
	return out
}

func hasNote(r *Report, kind, substr string) bool {
	return slices.ContainsFunc(notesOf(r, kind), func(n string) bool { return strings.Contains(n, substr) })
}

// stripExtensions removes every x-meshy-* key, as the docs site serves the
// spec before it publishes them.
func stripExtensions(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, e := range x {
			if !strings.HasPrefix(k, "x-meshy-") {
				out[k] = stripExtensions(e)
			}
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = stripExtensions(e)
		}
		return out
	}
	return v
}

// The same spec at run time gives the catalog cmd/catalog-gen gives.
func TestRuntimeMatchesBuild(t *testing.T) {
	base := fixtureBase(t)
	cat, r := runtime(t, fixture(), fixtureOverlay, base)
	if !reflect.DeepEqual(cat.Commands, base.Commands) || !slices.Equal(cat.Scopes, base.Scopes) {
		t.Fatalf("runtime catalog differs from Build's:\n%+v\nwant\n%+v", cat.Commands, base.Commands)
	}
	if !r.Extensions || len(r.Notes) != 0 {
		t.Fatalf("report = %+v, want extensions and no notes", r)
	}
	if cat.Spec.Version != "v1+abc" || len(cat.Spec.SHA256) != 64 {
		t.Fatalf("spec = %+v", cat.Spec)
	}
}

// The committed spec at run time gives exactly the embedded catalog: a run
// on a fresh cache of today's spec sees the commands it ships with.
func TestRuntimeRepoSpec(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	spec, err := os.ReadFile(filepath.Join(root, "spec", "openapi.v2.json"))
	if err != nil {
		t.Fatal(err)
	}
	ov, err := os.ReadFile(filepath.Join(root, "overlay", "cli.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	base, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	cat, r, err := Runtime(RuntimeInputs{Spec: spec, Overlay: ov, Base: base, Require: []string{"tasks.get", "balance.get"}})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cat, base) {
		t.Fatal("the committed spec built at run time differs from the embedded catalog")
	}
	if len(r.Notes) != 0 {
		t.Fatalf("notes = %+v", r.Notes)
	}

	// Without its extensions (the docs site today), the commands, their
	// scopes, paging and streaming are the embedded catalog's.
	var doc any
	if err := json.Unmarshal(spec, &doc); err != nil {
		t.Fatal(err)
	}
	stripped, _ := json.Marshal(stripExtensions(doc))
	cat, r, err = Runtime(RuntimeInputs{Spec: stripped, Overlay: ov, Base: base})
	if err != nil {
		t.Fatal(err)
	}
	if r.Extensions || len(r.Notes) != 0 {
		t.Fatalf("report = %+v, want no extensions and no notes", r)
	}
	if !reflect.DeepEqual(cat.Commands, base.Commands) || !slices.Equal(cat.Scopes, base.Scopes) ||
		!slices.Equal(cat.ResponseScopes, base.ResponseScopes) {
		t.Fatal("the spec without extensions does not give the embedded commands, scopes and response scopes")
	}
}

func TestRuntimeFollowsTheSpec(t *testing.T) {
	base := fixtureBase(t)

	t.Run("added parameter", func(t *testing.T) {
		s := fixture()
		createProps(s)["finish"] = obj{"type": "string", "description": "The finish."}
		cat, _ := runtime(t, s, fixtureOverlay, base)
		p := cat.Find([]string{"widgets", "create"}).Param("finish")
		if p == nil || p.Name != "finish" || p.In != catalog.InBody || p.Description != "The finish." {
			t.Fatalf("finish = %+v", p)
		}
	})

	// A field this release does not know may be another way to give the
	// input, so the API decides whether one is missing; the rest of the
	// overlay stays. A new header or query parameter is no input.
	t.Run("added input", func(t *testing.T) {
		s := fixture()
		createProps(s)["model_file_id"] = obj{"type": "string", "description": "An uploaded model."}
		cat, r := runtime(t, s, fixtureOverlay, base)
		c := cat.Find([]string{"widgets", "create"})
		if len(c.OneOf) != 0 || len(c.Exclusive) != 1 || !hasNote(r, NoteOverlayDropped, "does not know (model_file_id)") {
			t.Fatalf("one_of %v, exclusive %v, notes %+v", c.OneOf, c.Exclusive, r.Notes)
		}
		if _, err := c.Validate(catalog.Request{Body: obj{"count": 1, "model_file_id": "f1"}}); err != nil {
			t.Errorf("the new input alone: %v", err)
		}
	})
	t.Run("added header", func(t *testing.T) {
		s := fixture()
		op := create(s)
		params, _ := op["parameters"].([]any)
		op["parameters"] = append(slices.Clone(params), obj{"name": "X-Meshy-Locale", "in": "header", "schema": obj{"type": "string"}})
		cat, _ := runtime(t, s, fixtureOverlay, base)
		if c := cat.Find([]string{"widgets", "create"}); len(c.OneOf) != 1 || c.Param("X-Meshy-Locale") == nil {
			t.Fatalf("one_of %v, params %+v", c.OneOf, c.Params)
		}
	})

	t.Run("added operation", func(t *testing.T) {
		s := fixture()
		paths(s)["/v2/gadgets"] = obj{"post": obj{
			"operationId":    "createGadget",
			"x-meshy-scopes": []any{"gadget:create"},
			"requestBody": obj{"content": obj{"application/json": obj{"schema": obj{
				"type": "object", "properties": obj{"size": obj{"type": "integer"}},
			}}}},
			"responses": obj{"202": obj{"description": "ok", "content": obj{"application/json": obj{"schema": obj{"$ref": "#/components/schemas/Widget"}}}}},
		}}
		cat, r := runtime(t, s, fixtureOverlay, base)
		c := cat.Find([]string{"gadgets", "create"})
		if c == nil || c.Param("size") == nil || !slices.Equal(c.Scopes, []string{"gadget:create"}) {
			t.Fatalf("gadgets create = %+v", c)
		}
		// The overlay says nothing of it, so it may spend credits.
		if c.Billing != catalog.BillingMayCharge || !hasNote(r, NoteBillingAssumed, "gadgets.create") {
			t.Fatalf("billing %q, notes %+v", c.Billing, r.Notes)
		}
		if !slices.Contains(cat.Scopes, "gadget:create") {
			t.Fatalf("scopes = %v: a login asks for the union", cat.Scopes)
		}
	})

	t.Run("removed operation", func(t *testing.T) {
		s := fixture()
		delete(paths(s)["/v2/widgets/{id}"].(obj), "delete")
		cat, _ := runtime(t, s, fixtureOverlay, base)
		if cat.Find([]string{"widgets", "delete"}) != nil {
			t.Fatal("widgets delete is still there")
		}
	})

	t.Run("renamed field", func(t *testing.T) {
		s := fixture()
		props := createProps(s)
		props["model"] = props["model_url"]
		delete(props, "model_url")
		cat, r := runtime(t, s, fixtureOverlay, base)
		c := cat.Find([]string{"widgets", "create"})
		if c.Param("model") == nil || c.Param("model_url") != nil {
			t.Fatalf("params = %+v", c.Params)
		}
		// The overlay's media and group entries name the old field.
		if len(c.Media) != 0 || len(c.Exclusive) != 0 || len(c.OneOf) != 0 {
			t.Fatalf("media %v, exclusive %v, one_of %v", c.Media, c.Exclusive, c.OneOf)
		}
		if !hasNote(r, NoteOverlayDropped, "media field model_url") || !hasNote(r, NoteOverlayDropped, "exclusive field model_url") {
			t.Fatalf("notes = %+v", r.Notes)
		}
		// The rest of the overlay still applies.
		if c.Billing != catalog.BillingMayCharge || c.Hint != "Make one widget per call." {
			t.Fatalf("billing %q hint %q", c.Billing, c.Hint)
		}
	})

	t.Run("renamed operation", func(t *testing.T) {
		s := fixture()
		create(s)["operationId"] = "makeWidget"
		cat, r := runtime(t, s, fixtureOverlay, base)
		c := cat.Find([]string{"widgets", "create"})
		if c == nil || c.OperationID != "makeWidget" || c.Billing != catalog.BillingMayCharge || len(c.Media) != 0 {
			t.Fatalf("widgets create = %+v", c)
		}
		if !hasNote(r, NoteOverlayDropped, "createWidget is not applied") || !hasNote(r, NoteBillingAssumed, "widgets.create") {
			t.Fatalf("notes = %+v", r.Notes)
		}
	})
}

// A spec without the extensions takes them from the built-in commands of
// the same operation; a new operation has none and the report says so.
func TestRuntimeWithoutExtensions(t *testing.T) {
	base := fixtureBase(t)
	s := stripExtensions(fixture()).(obj)
	paths(s)["/v2/gadgets"] = obj{"get": obj{
		"operationId": "listGadgets",
		"responses":   obj{"200": obj{"description": "ok", "content": obj{"application/json": obj{"schema": obj{"type": "array", "items": obj{"type": "object"}}}}}},
	}}
	cat, r := runtime(t, s, fixtureOverlay, base)
	if r.Extensions {
		t.Fatal("extensions = true")
	}
	for _, name := range []string{"widgets.list", "widgets.stream", "widgets.create"} {
		got, want := cat.Find(strings.Split(name, ".")), base.Find(strings.Split(name, "."))
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s =\n%+v\nwant the built-in\n%+v", name, got, want)
		}
	}
	if !hasNote(r, NoteNoScopes, "gadgets.list") {
		t.Fatalf("notes = %+v", r.Notes)
	}
}

func TestRuntimeLeavesOut(t *testing.T) {
	base := fixtureBase(t)
	cases := []struct {
		name  string
		edit  func(s obj)
		check func(t *testing.T, cat *catalog.Catalog, r *Report)
	}{
		{"an operation outside /v2/", func(s obj) {
			paths(s)["/creative-lab/x/v1/build"] = obj{"post": obj{"operationId": "clBuild", "responses": obj{"202": obj{"description": "ok"}}}}
			paths(s)["/v1/old"] = obj{"get": obj{"operationId": "old", "responses": obj{"200": obj{"description": "ok"}}}}
		}, func(t *testing.T, cat *catalog.Catalog, r *Report) {
			if len(cat.Commands) != len(base.Commands) || !hasNote(r, NoteSkipped, "/creative-lab/x/v1/build is not a /v2/ operation") ||
				!hasNote(r, NoteSkipped, "/v1/old is not a /v2/ operation") {
				t.Fatalf("commands %v, notes %+v", names(cat), r.Notes)
			}
		}},
		{"a built-in operation that no longer builds keeps its definition", func(s obj) {
			createSchema(s)["type"] = "array"
		}, func(t *testing.T, cat *catalog.Catalog, r *Report) {
			if !reflect.DeepEqual(cat.Find([]string{"widgets", "create"}), base.Find([]string{"widgets", "create"})) ||
				!hasNote(r, NoteKeptBuiltin, "not an object") {
				t.Fatalf("notes %+v", r.Notes)
			}
		}},
		{"a new operation that does not build", func(s obj) {
			paths(s)["/v2/gadgets"] = obj{"put": obj{"operationId": "putGadget", "responses": obj{"200": obj{"description": "ok"}}}}
		}, func(t *testing.T, cat *catalog.Catalog, r *Report) {
			if !hasNote(r, NoteSkipped, "putGadget") {
				t.Fatalf("notes %+v", r.Notes)
			}
		}},
		{"an optional parameter named like a CLI flag", func(s obj) {
			createProps(s)["format"] = obj{"type": "string"}
		}, func(t *testing.T, cat *catalog.Catalog, r *Report) {
			c := cat.Find([]string{"widgets", "create"})
			if c.Param("format") != nil || c.Param("count") == nil || !hasNote(r, NoteFlagDropped, "--format") {
				t.Fatalf("params %+v notes %+v", c.Params, r.Notes)
			}
		}},
		{"a required parameter named like a CLI flag", func(s obj) {
			createProps(s)["format"] = obj{"type": "string"}
			createSchema(s)["required"] = []any{"count", "format"}
		}, func(t *testing.T, cat *catalog.Catalog, r *Report) {
			if !reflect.DeepEqual(cat.Find([]string{"widgets", "create"}), base.Find([]string{"widgets", "create"})) ||
				!hasNote(r, NoteKeptBuiltin, "required parameter --format") {
				t.Fatalf("notes %+v", r.Notes)
			}
		}},
		{"an operation at a hand-written command's path", func(s obj) {
			paths(s)["/v2/schema"] = obj{"post": obj{"operationId": "createSchema", "responses": obj{"202": obj{"description": "ok"}}}}
		}, func(t *testing.T, cat *catalog.Catalog, r *Report) {
			if cat.Find([]string{"schema", "create"}) != nil || !hasNote(r, NoteSkipped, `hand-written command "schema"`) {
				t.Fatalf("notes %+v", r.Notes)
			}
		}},
		{"two operations that make one command", func(s obj) {
			// Without paging, GET /v2/widgets is a second widgets get.
			delete(paths(s)["/v2/widgets"].(obj)["get"].(obj), "x-meshy-pagination")
		}, func(t *testing.T, cat *catalog.Catalog, r *Report) {
			c := cat.Find([]string{"widgets", "get"})
			if c == nil || c.OperationID != "getWidget" || !hasNote(r, NoteSkipped, "listWidgets") {
				t.Fatalf("widgets get %+v notes %+v", c, r.Notes)
			}
		}},
		{"a scope that is not one word", func(s obj) {
			paths(s)["/v2/widgets"].(obj)["get"].(obj)["x-meshy-scopes"] = []any{"widget:read openid"}
		}, func(t *testing.T, cat *catalog.Catalog, r *Report) {
			if slices.Contains(cat.Scopes, "widget:read openid") || !hasNote(r, NoteKeptBuiltin, "not a scope name") {
				t.Fatalf("scopes %v notes %+v", cat.Scopes, r.Notes)
			}
		}},
		{"text that looks like an issue key", func(s obj) {
			createProps(s)["count"].(obj)["description"] = "An MPEG-4 count."
		}, func(t *testing.T, cat *catalog.Catalog, r *Report) {
			if cat.Find([]string{"widgets", "create"}).Param("count").Description != "An MPEG-4 count." {
				t.Fatal("the publishing check refused the operation")
			}
		}},
		{"a stream the CLI does not follow", func(s obj) {
			paths(s)["/v2/gadgets/{id}/stream"] = obj{
				"parameters": []any{obj{"name": "id", "in": "path", "required": true, "schema": obj{"type": "string"}}},
				"get": obj{
					"operationId": "streamGadget",
					"responses":   obj{"200": obj{"description": "events", "content": obj{"text/event-stream": obj{"schema": obj{"type": "string"}}}}},
				},
			}
		}, func(t *testing.T, cat *catalog.Catalog, r *Report) {
			if cat.Find([]string{"gadgets", "stream"}) != nil || cat.Find([]string{"widgets", "stream"}) == nil ||
				!hasNote(r, NoteSkipped, "follows only for widgets.stream") {
				t.Fatalf("commands %v notes %+v", names(cat), r.Notes)
			}
		}},
		{"servers", func(s obj) {
			s["servers"] = []any{obj{"url": "https://elsewhere.example"}}
		}, func(t *testing.T, cat *catalog.Catalog, r *Report) {
			b, _ := json.Marshal(cat)
			if strings.Contains(string(b), "elsewhere") {
				t.Fatal("the catalog carries the spec's servers")
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := fixture()
			tc.edit(s)
			b, err := json.Marshal(s)
			if err != nil {
				t.Fatal(err)
			}
			cat, r, err := Runtime(RuntimeInputs{Spec: b, Overlay: []byte(fixtureOverlay), Base: base, Streams: []string{"widgets.stream"}})
			if err != nil {
				t.Fatal(err)
			}
			tc.check(t, cat, r)
		})
	}
}

func TestRuntimeRefuses(t *testing.T) {
	base := fixtureBase(t)
	cases := []struct {
		name string
		spec func() []byte
		want string
	}{
		{"bad JSON", func() []byte { return []byte(`{"openapi": "3.1.0",`) }, "spec:"},
		{"not an object", func() []byte { return []byte(`[]`) }, "not a JSON object"},
		{"OpenAPI 3.0", func() []byte { s := fixture(); s["openapi"] = "3.0.3"; return mustJSON(t, s) }, "want 3.1.x"},
		{"no version", func() []byte { s := fixture(); s["info"] = obj{}; return mustJSON(t, s) }, "info.version"},
		{"no paths", func() []byte { s := fixture(); s["paths"] = obj{}; return mustJSON(t, s) }, "no paths"},
		{"a required command missing", func() []byte {
			s := fixture()
			delete(paths(s), "/v2/account")
			return mustJSON(t, s)
		}, "no account get command"},
		{"references that fan out", func() []byte {
			s := fixture()
			schemas := s["components"].(obj)["schemas"].(obj)
			// Each level holds ten references to the next: 10^8 nodes.
			for i := range 8 {
				props := obj{}
				for j := range 10 {
					props[fmt.Sprint("p", j)] = obj{"$ref": fmt.Sprintf("#/components/schemas/L%d", i+1)}
				}
				schemas[fmt.Sprintf("L%d", i)] = obj{"type": "object", "properties": props}
			}
			schemas["L8"] = obj{"type": "string"}
			createProps(s)["deep"] = obj{"$ref": "#/components/schemas/L0"}
			return mustJSON(t, s)
		}, "expand past"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := Runtime(RuntimeInputs{Spec: tc.spec(), Overlay: []byte(fixtureOverlay), Base: base, Require: []string{"account.get"}})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestRuntimeIsDeterministic(t *testing.T) {
	base := fixtureBase(t)
	s := stripExtensions(fixture()).(obj)
	a, ra := runtime(t, s, fixtureOverlay, base)
	for range 5 {
		b, rb := runtime(t, s, fixtureOverlay, base)
		if !reflect.DeepEqual(a, b) || !reflect.DeepEqual(ra, rb) {
			t.Fatal("two runtime builds of one spec differ")
		}
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A new operation in a group of hand-written commands is left out, so the
// CLI never gets two groups of one name; one in a group where the built-in
// catalog has generated commands (as tasks wait sits beside tasks get) is
// kept.
func TestRuntimeLeavesHandWrittenGroups(t *testing.T) {
	base := fixtureBase(t)
	overlay := strings.Replace(fixtureOverlay, "commands:\n  - schema\n", "commands:\n  - schema\n  - auth login\n  - widgets wait\n", 1)
	if overlay == fixtureOverlay {
		t.Fatal("the fixture overlay has no commands list to extend")
	}
	s := fixture()
	like := func(id string) obj {
		op := obj{}
		for k, v := range create(s) {
			op[k] = v
		}
		op["operationId"] = id
		return op
	}
	paths(s)["/v2/auth/things"] = obj{"post": like("createAuthThing")}
	paths(s)["/v2/widgets/polish"] = obj{"post": like("createWidgetPolish")}
	cat, r := runtime(t, s, overlay, base)
	if cat.Find([]string{"auth", "things", "create"}) != nil || !hasNote(r, NoteSkipped, `"auth" is a group of hand-written commands`) ||
		cat.Find([]string{"widgets", "polish", "create"}) == nil {
		t.Fatalf("commands %v, notes %+v", names(cat), r.Notes)
	}
}
