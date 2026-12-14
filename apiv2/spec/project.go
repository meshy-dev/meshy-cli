package spec

import (
	"fmt"
	"slices"
	"strings"
)

// Projection says how InputSchema turns an operation's parameters into the
// properties of one JSON object.
type Projection struct {
	// Params picks the parameters by wire name, in this order. Nil takes
	// every parameter in the operation's order.
	Params []string
	// Names gives a parameter, by wire name, another property name.
	Names map[string]string
	// Descriptions replaces a parameter's description, by wire name.
	Descriptions map[string]string
}

// openAPIOnly are the keywords an OpenAPI 3.1 schema may carry that are not
// JSON Schema 2020-12 vocabulary. InputSchema drops them, and every
// extension (x-…), at any depth.
var openAPIOnly = []string{"discriminator", "xml", "externalDocs", "example"}

// InputSchema is a JSON Schema (2020-12) of a JSON object whose properties
// are op's parameters as p picks and names them: each one's schema as the
// document gives it (type, enum, default, minimum, maximum, lengths,
// patterns, items, nested properties), its description, and whether it is
// required. The object admits no other property. Keywords that only OpenAPI
// defines, and extensions, are left out. The result is a new value the
// caller may change; it has no "$schema" keyword, so a caller whose consumer
// wants one adds it.
//
// It fails when p names a parameter op does not have, or when two
// parameters would have the same property name.
func (op *Operation) InputSchema(p Projection) (map[string]any, error) {
	params := op.Params
	if p.Params != nil {
		params = nil
		for _, name := range p.Params {
			i := slices.IndexFunc(op.Params, func(q Param) bool { return q.Name == name })
			if i < 0 {
				return nil, fmt.Errorf("%s %s has no parameter %s", op.Method, op.Path, name)
			}
			params = append(params, op.Params[i])
		}
	}
	for name := range p.Names {
		if !slices.ContainsFunc(params, func(q Param) bool { return q.Name == name }) {
			return nil, fmt.Errorf("%s %s: a name is given for %s, which is not projected", op.Method, op.Path, name)
		}
	}
	for name := range p.Descriptions {
		if !slices.ContainsFunc(params, func(q Param) bool { return q.Name == name }) {
			return nil, fmt.Errorf("%s %s: a description is given for %s, which is not projected", op.Method, op.Path, name)
		}
	}

	props := map[string]any{}
	required := []any{}
	from := map[string]Param{}
	for _, q := range params {
		name := q.Name
		if n, ok := p.Names[q.Name]; ok {
			name = n
		}
		if name == "" {
			return nil, fmt.Errorf("%s %s: %s %s is given an empty name", op.Method, op.Path, q.In, q.Name)
		}
		if prev, dup := from[name]; dup {
			return nil, fmt.Errorf("%s %s: %s %s and %s %s would both be the property %s", op.Method, op.Path, prev.In, prev.Name, q.In, q.Name, name)
		}
		from[name] = q
		s, _ := portable(q.Schema).(map[string]any)
		if s == nil {
			s = map[string]any{}
		}
		desc := q.Description
		if d, ok := p.Descriptions[q.Name]; ok {
			desc = d
		}
		if desc != "" {
			s["description"] = desc
		}
		props[name] = s
		if q.Required {
			required = append(required, name)
		}
	}
	out := map[string]any{
		"type":                 "object",
		"properties":           props,
		"additionalProperties": false,
	}
	if len(required) > 0 {
		out["required"] = required
	}
	return out, nil
}

// What a value inside a schema is, for portable.
const (
	inSchema = iota // a schema, or a list of them
	inNames         // a map from names to schemas (properties)
	inData          // an instance value (enum, const, default, examples)
)

// byName are the keywords whose value maps names to schemas; data are those
// whose value is instance data, copied as it is.
var (
	byName = []string{"properties", "patternProperties", "$defs", "dependentSchemas"}
	data   = []string{"enum", "const", "default", "examples"}
)

// portable is a deep copy of a schema without the keywords only OpenAPI
// defines and without extensions. A property named like one is kept, and
// instance data (an enum's values, a default) is copied as it is.
func portable(v any) any {
	return portableAt(v, inSchema)
}

func portableAt(v any, what int) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			next := inSchema
			switch {
			case what == inData:
				next = inData
			case what == inNames:
			case strings.HasPrefix(k, "x-"), slices.Contains(openAPIOnly, k):
				continue
			case slices.Contains(byName, k):
				next = inNames
			case slices.Contains(data, k):
				next = inData
			}
			out[k] = portableAt(e, next)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = portableAt(e, what)
		}
		return out
	}
	return v
}
