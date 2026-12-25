package request

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/meshy-dev/meshy-cli/apiv2/spec"
)

type obj = map[string]any

// params are an operation's: a path id, a paged query, a header, and body
// fields of each shape the checks read.
var params = []spec.Param{
	{Name: "id", In: spec.InPath, Required: true, Schema: obj{"type": "string"}},
	{Name: "page_size", In: spec.InQuery, Schema: obj{"type": "integer"}},
	{Name: "tags", In: spec.InQuery, Schema: obj{"type": "array", "items": obj{"type": "string"}}},
	{Name: "X-Meshy-Locale", In: spec.InHeader, Schema: obj{"type": "string"}},
	{Name: "prompt", In: spec.InBody, Required: true, Schema: obj{"type": "string"}},
	{Name: "image_url", In: spec.InBody, Schema: obj{"type": "string"}},
	{Name: "model_url", In: spec.InBody, Schema: obj{"type": "string"}},
	{Name: "ratio", In: spec.InBody, Schema: obj{"type": []any{"number", "null"}}},
	{Name: "mode", In: spec.InBody, Schema: obj{"type": "string", "enum": []any{"preview", "refine"}}},
	{Name: "options", In: spec.InBody, Schema: obj{
		"type":       "object",
		"required":   []any{"format"},
		"properties": obj{"format": obj{"type": "string", "enum": []any{"glb"}}, "faces": obj{"type": "array", "items": obj{"type": "integer"}}},
	}},
	{Name: "options.lod", In: spec.InBody, Schema: obj{"type": "boolean"}},
}

var (
	exclusive = [][]string{{"image_url", "model_url"}}
	oneOf     = [][]string{{"image_url", "model_url", "tags"}}
)

func values() Values {
	return Values{
		Path:   map[string]string{"id": "abc"},
		Query:  map[string]any{},
		Header: map[string]any{},
		Body:   map[string]any{"prompt": "a chair"},
	}
}

func summary(ps []Problem) []string {
	var out []string
	for _, p := range ps {
		var names []string
		for _, q := range p.Params {
			names = append(names, q.Name)
		}
		out = append(out, string(p.Kind)+" "+strings.Join(names, ",")+": "+p.Message)
	}
	return out
}

func TestCheckAccepts(t *testing.T) {
	v := values()
	v.Query["page_size"] = json.Number("10")
	v.Query["tags"] = []any{"a", "b"}
	v.Header["X-Meshy-Locale"] = "en"
	v.Body["ratio"] = nil
	v.Body["image_url"] = "https://x"
	v.Body["model_url"] = "  " // blank: not sent, for the exclusive group
	v.Body["options"] = obj{"format": "glb", "faces": []any{json.Number("1"), 2, int64(3), 4.0}, "lod": true}
	problems, warnings := Check(params, exclusive, nil, v)
	if len(problems) != 0 || len(warnings) != 0 {
		t.Fatalf("problems %q, warnings %+v", summary(problems), warnings)
	}
	// A number may be sent where a number is asked for in any Go type.
	for _, n := range []any{json.Number("1.5"), 1.5, float32(1.5), 2, int8(2), uint64(2)} {
		v.Body["ratio"] = n
		if problems, _ := Check(params, nil, nil, v); len(problems) != 0 {
			t.Errorf("ratio %T(%v): %q", n, n, summary(problems))
		}
	}
}

func TestCheckRefuses(t *testing.T) {
	v := Values{Path: map[string]string{}, Query: map[string]any{"page_size": "10", "tags": []any{"a", json.Number("2")}}, Header: map[string]any{}, Body: map[string]any{
		"prompt":    "",
		"image_url": "https://x",
		"model_url": "https://y",
		"ratio":     "wide",
		"options":   obj{"faces": []any{json.Number("1.5")}, "lod": "yes"},
	}}
	problems, _ := Check(params, exclusive, nil, v)
	want := []string{
		"missing id: missing",
		`wrong_type page_size: want integer, got the string "10"`,
		"wrong_type tags: [1]: want string, got an integer 2",
		"empty prompt: empty; it is required",
		`wrong_type ratio: want number, got the string "wide"`,
		"wrong_type options: format is required",
		"wrong_type options: faces[0]: want integer, got a number 1.5",
		`wrong_type options.lod: want boolean, got the string "yes"`,
		"exclusive image_url,model_url: send at most one of image_url, model_url",
	}
	if got := summary(problems); !slices.Equal(got, want) {
		t.Fatalf("problems\n%q\nwant\n%q", got, want)
	}

	v = values()
	delete(v.Body, "prompt")
	v.Path["id"] = ""
	problems, _ = Check(params, nil, nil, v)
	want = []string{"missing id: missing", "missing prompt: missing; it is required"}
	if got := summary(problems); !slices.Equal(got, want) {
		t.Fatalf("problems\n%q\nwant\n%q", got, want)
	}
	v = values()
	v.Body["options"] = nil
	v.Query["page_size"] = nil
	problems, _ = Check(params, nil, nil, v)
	want = []string{"wrong_type page_size: must not be null", "wrong_type options: must not be null"}
	if got := summary(problems); !slices.Equal(got, want) {
		t.Fatalf("null: %q, want %q", got, want)
	}
}

// A value outside an enum is sent as it is, with a warning, at any depth.
func TestCheckWarnsOnUnknownValues(t *testing.T) {
	v := values()
	v.Body["mode"] = "draft"
	v.Body["options"] = obj{"format": "obj"}
	problems, warnings := Check(params, nil, nil, v)
	if len(problems) != 0 {
		t.Fatalf("problems %q", summary(problems))
	}
	var got []string
	for _, w := range warnings {
		got = append(got, w.Param.Name+": "+w.Message)
	}
	want := []string{
		`mode: "draft" is not one of the known values ("preview", "refine"); sending it anyway`,
		`options: format: "obj" is not one of the known values ("glb"); sending it anyway`,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("warnings\n%q\nwant\n%q", got, want)
	}
	// Numbers compare by value whatever their type.
	s := obj{"enum": []any{json.Number("1"), 2.0}}
	for _, n := range []any{json.Number("2"), 1, uint8(2), float32(1)} {
		if msgs := checkEnum(s, n, ""); len(msgs) != 0 {
			t.Errorf("%T(%v): %q", n, n, msgs)
		}
	}
}

func TestJSONType(t *testing.T) {
	for _, tc := range []struct {
		v    any
		want string
	}{
		{json.Number("3"), "integer"}, {json.Number("3.0"), "integer"}, {json.Number("3.5"), "number"},
		{json.Number("1e400"), "number"}, {2.0, "integer"}, {math.Inf(1), "number"}, {float32(0.5), "number"},
		{uint16(1), "integer"}, {"s", "string"}, {false, "boolean"}, {[]any{}, "array"}, {obj{}, "object"},
		{struct{}{}, "struct {}"},
	} {
		if got := jsonType(tc.v); got != tc.want {
			t.Errorf("jsonType(%T %v) = %s, want %s", tc.v, tc.v, got, tc.want)
		}
	}
}

func TestSetBody(t *testing.T) {
	v := Values{Body: obj{"options": obj{"keep": true}, "flat": "x"}}
	if err := v.SetBody("options.lod", true); err != nil {
		t.Fatal(err)
	}
	if err := v.SetBody("new.deep.field", json.Number("1")); err != nil {
		t.Fatal(err)
	}
	want := obj{"options": obj{"keep": true, "lod": true}, "flat": "x", "new": obj{"deep": obj{"field": json.Number("1")}}}
	if !reflect.DeepEqual(v.Body, want) {
		t.Fatalf("body %v, want %v", v.Body, want)
	}
	if err := v.SetBody("flat.x", 1); err == nil || !strings.Contains(err.Error(), "flat is not a JSON object") {
		t.Fatalf("err = %v", err)
	}
	// The zero Values takes a field too.
	var zero Values
	if err := zero.SetBody("options.prompt", "a"); err != nil {
		t.Fatal(err)
	}
	if err := zero.SetBody("prompt", "b"); err != nil {
		t.Fatal(err)
	}
	if want := (obj{"options": obj{"prompt": "a"}, "prompt": "b"}); !reflect.DeepEqual(zero.Body, want) {
		t.Fatalf("zero Values: body %v, want %v", zero.Body, want)
	}
}

func TestCall(t *testing.T) {
	v := values()
	v.Path["id"] = "a b/c"
	v.Query["page_size"] = json.Number("10")
	v.Query["tags"] = []any{"x", true, json.Number("2.5")}
	v.Header["X-Meshy-Locale"] = 2.5
	call, err := Call("POST", "/v2/things/{id}", params, v)
	if err != nil {
		t.Fatal(err)
	}
	if call.Method != "POST" || call.Path != "/v2/things/a%20b%2Fc" {
		t.Fatalf("call %+v", call)
	}
	if want := (url.Values{"page_size": {"10"}, "tags": {"x", "true", "2.5"}}); !reflect.DeepEqual(call.Query, want) {
		t.Fatalf("query %v, want %v", call.Query, want)
	}
	if want := (http.Header{"X-Meshy-Locale": {"2.5"}}); !reflect.DeepEqual(call.Header, want) {
		t.Fatalf("header %v, want %v", call.Header, want)
	}
	if string(call.Body) != `{"prompt":"a chair"}` {
		t.Fatalf("body %s", call.Body)
	}

	// An object query value is JSON; a body operation without values sends {}.
	v = Values{Path: map[string]string{"id": "1"}, Query: map[string]any{"tags": obj{"a": json.Number("1")}}}
	if call, err = Call("POST", "/v2/things/{id}", params, v); err != nil || string(call.Body) != "{}" || call.Query.Get("tags") != `{"a":1}` {
		t.Fatalf("call %+v, err %v", call, err)
	}
	// An operation without body parameters sends no body.
	if call, err = Call("GET", "/v2/things/{id}", params[:2], values()); err != nil || call.Body != nil {
		t.Fatalf("call %+v, err %v", call, err)
	}

	for _, dot := range []string{".", ".."} {
		v = values()
		v.Path["id"] = dot
		_, err := Call("GET", "/v2/things/{id}", params, v)
		var pe *PathError
		if !errors.As(err, &pe) || pe.Param.Name != "id" || pe.Value != dot {
			t.Fatalf("%q: err %v", dot, err)
		}
	}
	v = values()
	v.Body["ratio"] = math.NaN()
	if _, err := Call("POST", "/v2/things/{id}", params, v); err == nil {
		t.Fatal("a body JSON cannot encode is an error")
	}
}

// A one-of group needs one of its parameters, wherever it goes; a value the
// API reads as not sent is not one, and any other value is.
func TestCheckOneOf(t *testing.T) {
	missing := []string{"one_of image_url,model_url,tags: send one of image_url, model_url, tags"}
	cases := map[string]struct {
		set  func(v Values)
		want []string
	}{
		"none":            {func(v Values) {}, missing},
		"null":            {func(v Values) { v.Body["image_url"] = nil }, append([]string{"wrong_type image_url: must not be null"}, missing...)},
		"a blank string":  {func(v Values) { v.Body["image_url"] = " " }, missing},
		"an empty list":   {func(v Values) { v.Query["tags"] = []any{} }, missing},
		"one":             {func(v Values) { v.Body["model_url"] = "https://h.test/m.glb" }, nil},
		"one in a query":  {func(v Values) { v.Query["tags"] = []any{"a"} }, nil},
		"two, both taken": {func(v Values) { v.Body["model_url"], v.Query["tags"] = "https://h.test/m.glb", []any{"a"} }, nil},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			v := values()
			c.set(v)
			problems, _ := Check(params, nil, oneOf, v)
			if got := summary(problems); !slices.Equal(got, c.want) {
				t.Errorf("problems %q, want %q", got, c.want)
			}
		})
	}

	// Zero and false are values: action 0 is one.
	number := []spec.Param{{Name: "action_id", In: spec.InBody, Schema: obj{"type": "integer"}}, {Name: "auto", In: spec.InBody, Schema: obj{"type": "boolean"}}}
	for _, body := range []obj{{"action_id": 0}, {"auto": false}} {
		if problems, _ := Check(number, nil, [][]string{{"action_id", "auto"}}, Values{Body: body}); len(problems) != 0 {
			t.Errorf("%v: %q", body, summary(problems))
		}
	}
	// A group that names a parameter the operation lacks cannot be judged.
	if problems, _ := Check(params, nil, [][]string{{"image_url", "gone"}}, values()); len(problems) != 0 {
		t.Errorf("a group with an unknown name: %q", summary(problems))
	}
	// An empty list is no input, but beside a value it is one too many of an
	// exclusive group.
	v := values()
	v.Body["image_url"], v.Query["tags"] = "https://h.test/a.png", []any{}
	both := [][]string{{"image_url", "tags"}}
	problems, _ := Check(params, both, both, v)
	if got, want := summary(problems), []string{"exclusive image_url,tags: send at most one of image_url, tags"}; !slices.Equal(got, want) {
		t.Errorf("an empty list beside a value: %q, want %q", got, want)
	}
}
