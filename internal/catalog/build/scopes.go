package build

import (
	"fmt"
	"slices"
	"strings"
)

// scopeRegistry is every scope the spec says a credential can be limited
// to: the x-meshy-scopes of the security schemes its top-level security
// requirement names, sorted. A spec without one names no scope.
func (s *spec) scopeRegistry() ([]string, []string) {
	var problems []string
	schemes, _ := s.get("components", "securitySchemes").(map[string]any)
	reqs, _ := s.root["security"].([]any)
	var registry []string
	for _, r := range reqs {
		req, _ := r.(map[string]any)
		for _, name := range sortedKeys(req) {
			scheme, ok := schemes[name].(map[string]any)
			if !ok {
				problems = append(problems, fmt.Sprintf("spec security: %s is not a security scheme", name))
				continue
			}
			raw, ok := scheme["x-meshy-scopes"]
			if !ok {
				continue
			}
			names, isList := raw.([]any)
			if !isList {
				problems = append(problems, fmt.Sprintf("spec security scheme %s: x-meshy-scopes is not a list", name))
				continue
			}
			for _, n := range names {
				sc, _ := n.(string)
				if strings.TrimSpace(sc) == "" || strings.ContainsAny(sc, " \t\r\n") {
					problems = append(problems, fmt.Sprintf("spec security scheme %s: x-meshy-scopes holds %v, not a scope name", name, n))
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

// responseScopes checks the overlay's response_scopes against the spec and
// returns their names, sorted. Each must be a scope the spec's security
// scheme lists, and none an operation declares: a login asks for those
// already. Every scope an operation declares must be in the list too, so
// the list the overlay is checked against is the whole one.
func responseScopes(o *overlay, registry, operationScopes []string) ([]string, []string) {
	var problems []string
	if len(registry) == 0 && len(o.ResponseScopes) > 0 {
		problems = append(problems, "overlay response_scopes: the spec's security scheme lists no scopes (x-meshy-scopes) to check them against")
	}
	if len(registry) > 0 {
		for _, sc := range operationScopes {
			if !slices.Contains(registry, sc) {
				problems = append(problems, fmt.Sprintf("spec: an operation declares the scope %s, which the security scheme's x-meshy-scopes does not list", sc))
			}
		}
	}
	out := []string{}
	for _, r := range o.ResponseScopes {
		switch {
		case slices.Contains(out, r.Name):
			problems = append(problems, fmt.Sprintf("overlay response_scopes: %s is listed twice", r.Name))
		case strings.TrimSpace(r.Why) == "":
			problems = append(problems, fmt.Sprintf("overlay response_scopes: %s needs a why", r.Name))
		case len(registry) > 0 && !slices.Contains(registry, r.Name):
			problems = append(problems, fmt.Sprintf("overlay response_scopes: %s is not a scope the spec's security scheme lists (x-meshy-scopes)", r.Name))
		case slices.Contains(operationScopes, r.Name):
			problems = append(problems, fmt.Sprintf("overlay response_scopes: an operation declares %s already", r.Name))
		}
		if !slices.Contains(out, r.Name) {
			out = append(out, r.Name)
		}
	}
	slices.Sort(out)
	return out, problems
}
