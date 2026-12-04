package build

import (
	"slices"
	"strings"
	"testing"
)

// registryFixture is the fixture with a security scheme listing every scope
// a credential can be limited to, one of them (widget:admin) used by
// nothing the CLI does.
func registryFixture() obj {
	s := fixture()
	s["security"] = []any{obj{"BearerAuth": []any{}}}
	s["components"].(obj)["securitySchemes"] = obj{"BearerAuth": obj{
		"type": "http", "scheme": "bearer",
		"x-meshy-scopes": []any{"widget:admin", "widget:create", "widget:file:download", "widget:read"},
	}}
	return s
}

const responseScopesOverlay = fixtureOverlay + `
response_scopes:
  - name: widget:file:download
    why: widgets come back without their file links otherwise
`

// The catalog's response scopes are the overlay's, checked against the
// spec; a scope the spec lists that neither an operation nor the overlay
// names is asked for by no one.
func TestBuildResponseScopes(t *testing.T) {
	cat := build(t, inputs(t, registryFixture(), responseScopesOverlay))
	if !slices.Equal(cat.ResponseScopes, []string{"widget:file:download"}) {
		t.Errorf("ResponseScopes = %q", cat.ResponseScopes)
	}
	if !slices.Equal(cat.Scopes, []string{"widget:create", "widget:read"}) {
		t.Errorf("Scopes = %q", cat.Scopes)
	}
	if slices.Contains(slices.Concat(cat.Scopes, cat.ResponseScopes), "widget:admin") {
		t.Errorf("a scope nothing names is in the catalog: %q, %q", cat.Scopes, cat.ResponseScopes)
	}
	// Without response_scopes there are none, as an empty list.
	if cat := build(t, inputs(t, registryFixture(), fixtureOverlay)); cat.ResponseScopes == nil || len(cat.ResponseScopes) != 0 {
		t.Errorf("ResponseScopes without any = %#v", cat.ResponseScopes)
	}
}

func TestBuildRejectsResponseScopes(t *testing.T) {
	cases := []struct {
		name    string
		spec    func(s obj)
		overlay string
		want    string
	}{
		{name: "not a scope of the spec", overlay: strings.Replace(responseScopesOverlay, "name: widget:file:download", "name: widget:file:share", 1),
			want: "widget:file:share is not a scope the spec's security scheme lists"},
		{name: "declared by an operation", overlay: strings.Replace(responseScopesOverlay, "name: widget:file:download", "name: widget:read", 1),
			want: "an operation declares widget:read already"},
		{name: "no why", overlay: strings.Replace(responseScopesOverlay, "    why: widgets come back without their file links otherwise\n", "", 1),
			want: "widget:file:download needs a why"},
		{name: "listed twice", overlay: responseScopesOverlay + "  - name: widget:file:download\n    why: again\n",
			want: "widget:file:download is listed twice"},
		{name: "a spec without the list", spec: func(s obj) {
			delete(s["components"].(obj)["securitySchemes"].(obj)["BearerAuth"].(obj), "x-meshy-scopes")
		}, overlay: responseScopesOverlay, want: "lists no scopes (x-meshy-scopes) to check them against"},
		{name: "an operation's scope the list leaves out", spec: func(s obj) {
			create(s)["x-meshy-scopes"] = []any{"widget:make"}
		}, overlay: responseScopesOverlay, want: "an operation declares the scope widget:make, which the security scheme's x-meshy-scopes does not list"},
		{name: "a list that is not one", spec: func(s obj) {
			s["components"].(obj)["securitySchemes"].(obj)["BearerAuth"].(obj)["x-meshy-scopes"] = "widget:read"
		}, overlay: responseScopesOverlay, want: "x-meshy-scopes is not a list"},
		{name: "a name with a space", spec: func(s obj) {
			s["components"].(obj)["securitySchemes"].(obj)["BearerAuth"].(obj)["x-meshy-scopes"] = []any{"widget:read widget:create"}
		}, overlay: fixtureOverlay, want: "not a scope name"},
		{name: "a requirement without a scheme", spec: func(s obj) {
			s["security"] = []any{obj{"KeyAuth": []any{}}}
		}, overlay: fixtureOverlay, want: "spec security: KeyAuth is not a security scheme"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := registryFixture()
			if c.spec != nil {
				c.spec(s)
			}
			_, err := Build(inputs(t, s, c.overlay))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("Build error = %v, want one containing %q", err, c.want)
			}
		})
	}
}
