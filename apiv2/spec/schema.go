package spec

import (
	"fmt"
	"slices"
	"strings"
)

// ref follows one local JSON pointer. A reference to another document is an
// error: a document is read on its own.
func (d *Document) ref(r string) (any, error) {
	rest, ok := strings.CutPrefix(r, "#/")
	if !ok {
		return nil, fmt.Errorf("$ref %q is not a local reference", r)
	}
	var cur any = d.root
	for _, p := range strings.Split(rest, "/") {
		p = strings.ReplaceAll(strings.ReplaceAll(p, "~1", "/"), "~0", "~")
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("$ref %q does not resolve", r)
		}
		if cur, ok = m[p]; !ok {
			return nil, fmt.Errorf("$ref %q does not resolve", r)
		}
	}
	return cur, nil
}

// resolve follows $ref until it reaches an object without one. Sibling keys
// of a $ref (OpenAPI 3.1 allows description and summary there) are laid
// over the target.
func (d *Document) resolve(n any) (map[string]any, error) {
	m, _ := n.(map[string]any)
	var over []map[string]any
	seen := map[string]bool{}
	for m != nil {
		r, ok := m["$ref"].(string)
		if !ok {
			break
		}
		if seen[r] {
			return nil, fmt.Errorf("$ref cycle at %s", r)
		}
		seen[r] = true
		over = append(over, m)
		t, err := d.ref(r)
		if err != nil {
			return nil, err
		}
		m, _ = t.(map[string]any)
	}
	if len(over) == 0 || m == nil {
		return m, nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	for i := len(over) - 1; i >= 0; i-- {
		for k, v := range over[i] {
			if k != "$ref" {
				out[k] = v
			}
		}
	}
	return out, nil
}

// inline returns a deep copy of n with every $ref replaced by its target. A
// schema that refers to itself is an error: it has no finite copy.
func (d *Document) inline(n any) (any, error) {
	return d.inlineSeen(n, nil)
}

func (d *Document) inlineSeen(n any, stack []string) (any, error) {
	if d.limited {
		if d.budget--; d.budget < 0 {
			return nil, fmt.Errorf("schemas expand too far")
		}
	}
	switch x := n.(type) {
	case map[string]any:
		if r, ok := x["$ref"].(string); ok {
			if slices.Contains(stack, r) {
				return nil, fmt.Errorf("recursive schema at %s", r)
			}
			m, err := d.resolve(x)
			if err != nil {
				return nil, err
			}
			return d.inlineSeen(m, append(slices.Clone(stack), r))
		}
		out := make(map[string]any, len(x))
		for k, v := range x {
			c, err := d.inlineSeen(v, stack)
			if err != nil {
				return nil, err
			}
			out[k] = c
		}
		return out, nil
	case []any:
		out := make([]any, len(x))
		for i, v := range x {
			c, err := d.inlineSeen(v, stack)
			if err != nil {
				return nil, err
			}
			out[i] = c
		}
		return out, nil
	}
	return n, nil
}

// refName is the component name a schema node points at ("RigTask"), or "".
func refName(n any) string {
	m, _ := n.(map[string]any)
	r, _ := m["$ref"].(string)
	name, ok := strings.CutPrefix(r, "#/components/schemas/")
	if !ok {
		return ""
	}
	return name
}

// Types are the JSON types a schema's type keyword allows, without "null",
// in the order it lists them. A schema without a type allows any value and
// has none.
func Types(s map[string]any) []string {
	var out []string
	switch t := s["type"].(type) {
	case string:
		if t != "null" {
			out = append(out, t)
		}
	case []any:
		for _, x := range t {
			if x, ok := x.(string); ok && x != "null" {
				out = append(out, x)
			}
		}
	}
	return out
}

// Nullable reports whether a schema's type keyword allows null.
func Nullable(s map[string]any) bool {
	switch t := s["type"].(type) {
	case string:
		return t == "null"
	case []any:
		for _, x := range t {
			if x == "null" {
				return true
			}
		}
	}
	return false
}
