package spec

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Scopes is every scope the document says a credential can be limited to:
// the x-meshy-scopes of the security schemes its top-level security
// requirement names, sorted. A document without one names no scope. The
// problems name a requirement that is not a security scheme and a list that
// is not one of scope names; the scopes found are returned anyway.
func (d *Document) Scopes() ([]string, []string) {
	var problems []string
	schemes, _ := d.get("components", "securitySchemes").(map[string]any)
	reqs, _ := d.root["security"].([]any)
	var registry []string
	for _, r := range reqs {
		req, _ := r.(map[string]any)
		for _, name := range sortedKeys(req) {
			scheme, ok := schemes[name].(map[string]any)
			if !ok {
				problems = append(problems, fmt.Sprintf("spec security: %s is not a security scheme", name))
				continue
			}
			raw, ok := scheme[ExtScopes]
			if !ok {
				continue
			}
			names, isList := raw.([]any)
			if !isList {
				problems = append(problems, fmt.Sprintf("spec security scheme %s: %s is not a list", name, ExtScopes))
				continue
			}
			for _, n := range names {
				sc, _ := n.(string)
				if strings.TrimSpace(sc) == "" || strings.ContainsAny(sc, " \t\r\n") {
					problems = append(problems, fmt.Sprintf("spec security scheme %s: %s holds %v, not a scope name", name, ExtScopes, n))
					continue
				}
				if !slices.Contains(registry, sc) {
					registry = append(registry, sc)
				}
			}
		}
	}
	slices.Sort(registry)
	return registry, problems
}

// scopeName is what a scope may look like: one word of printable ASCII, as
// OAuth requires.
var scopeName = regexp.MustCompile(`^[\x21\x23-\x5b\x5d-\x7e]{1,100}$`)

// CheckScopes returns a problem for each of an operation's scopes that is
// not a scope name OAuth allows, which a credential could not ask for.
func CheckScopes(scopes []string) []string {
	var problems []string
	for _, sc := range scopes {
		if !scopeName.MatchString(sc) {
			problems = append(problems, fmt.Sprintf("%s holds %q, not a scope name", ExtScopes, sc))
		}
	}
	return problems
}
