package spec

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func createOp(t *testing.T) *Operation {
	t.Helper()
	op, problems := parse(t, fixture()).Operation("/v2/widgets", "POST")
	if op == nil {
		t.Fatal(problems)
	}
	return op
}

func TestInputSchema(t *testing.T) {
	got, err := createOp(t).InputSchema(Projection{})
	if err != nil {
		t.Fatal(err)
	}
	want := obj{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []any{"name"},
		"properties": obj{
			"X-Trace":        obj{"type": "string", "deprecated": true},
			"X-Meshy-Locale": obj{"type": "string", "description": "The language."},
			"name":           obj{"type": "string", "maxLength": json.Number("20"), "description": "Its name."},
			"shape":          obj{"type": "string", "enum": []any{"round", "square"}, "description": "Overrides the shape's own."},
			"size":           obj{"type": []any{"number", "null"}, "default": json.Number("1.5"), "minimum": json.Number("0")},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("InputSchema\n%v\nwant\n%v", got, want)
	}
}

func TestInputSchemaProjects(t *testing.T) {
	op := createOp(t)
	got, err := op.InputSchema(Projection{
		Params:       []string{"shape", "name"},
		Names:        map[string]string{"shape": "form", "name": "title"},
		Descriptions: map[string]string{"name": "What to call it."},
	})
	if err != nil {
		t.Fatal(err)
	}
	props := got["properties"].(obj)
	// A renamed required parameter is required under its new name.
	if len(props) != 2 || props["form"].(obj)["enum"] == nil || props["title"].(obj)["description"] != "What to call it." ||
		!reflect.DeepEqual(got["required"], []any{"title"}) {
		t.Fatalf("InputSchema = %v", got)
	}
	// The result is the caller's: changing it leaves the operation as it was.
	props["form"].(obj)["enum"].([]any)[0] = "oval"
	if op.Param("shape").Schema["enum"].([]any)[0] != "round" {
		t.Fatal("InputSchema shares its values with the operation")
	}

	for _, tc := range []struct {
		p    Projection
		want string
	}{
		{Projection{Params: []string{"nope"}}, "has no parameter nope"},
		{Projection{Params: []string{"name"}, Names: map[string]string{"shape": "x"}}, "a name is given for shape"},
		{Projection{Params: []string{"name"}, Descriptions: map[string]string{"shape": "x"}}, "a description is given for shape"},
		{Projection{Names: map[string]string{"shape": "name"}}, "body name and body shape would both be the property name"},
		{Projection{Names: map[string]string{"shape": ""}}, "is given an empty name"},
	} {
		if _, err := op.InputSchema(tc.p); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: err %v, want %q", tc.p, err, tc.want)
		}
	}
}

// Keywords that only OpenAPI defines, and extensions, are dropped at any
// depth; a property that has the name of one, and instance data, are kept.
func TestInputSchemaIsPortable(t *testing.T) {
	op := &Operation{Method: "POST", Path: "/v2/x", Params: []Param{{
		Name: "thing",
		In:   InBody,
		Schema: obj{
			"type":          "object",
			"x-meshy-union": "kind",
			"discriminator": obj{"propertyName": "kind"},
			"example":       obj{"kind": "a"},
			"properties": obj{
				"example": obj{"type": "string", "xml": obj{"name": "e"}},
				"x-label": obj{"type": "string"},
				"kind":    obj{"type": "string", "enum": []any{obj{"x-a": 1}}, "default": obj{"example": 2}},
			},
			"oneOf": []any{obj{"externalDocs": obj{"url": "u"}, "required": []any{"kind"}}},
		},
	}}}
	got, err := op.InputSchema(Projection{})
	if err != nil {
		t.Fatal(err)
	}
	want := obj{
		"type": "object",
		"properties": obj{
			"example": obj{"type": "string"},
			"x-label": obj{"type": "string"},
			"kind":    obj{"type": "string", "enum": []any{obj{"x-a": 1}}, "default": obj{"example": 2}},
		},
		"oneOf": []any{obj{"required": []any{"kind"}}},
	}
	if thing := got["properties"].(obj)["thing"]; !reflect.DeepEqual(thing, want) {
		t.Fatalf("thing\n%v\nwant\n%v", thing, want)
	}
	if _, ok := got["required"]; ok {
		t.Fatal("no required parameter, no required list")
	}
}
