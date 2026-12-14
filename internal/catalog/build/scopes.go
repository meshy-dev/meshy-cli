package build

import (
	"fmt"
	"slices"
	"strings"
)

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
