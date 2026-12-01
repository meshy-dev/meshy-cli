package cmd

import (
	"io"
	"net/http"
	"testing"
)

// A credential limited to some permissions: a read and a create the API
// refuses with 403 scope_not_granted both exit 15, and the envelope names
// the missing permissions.
func TestScopeNotGrantedGolden(t *testing.T) {
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, `{"type":"permission_denied","code":"scope_not_granted","message":"This credential lacks the permissions the request needs: task:task:read","doc_url":null,"required_scopes":["task:task:read"]}`)
	})
	env := a.env(t)
	r := runEnv(t, env, "tasks", "get", "0193a1b2-0000-7000-8000-000000000001", "--format", "json")
	if r.code != 15 {
		t.Errorf("tasks get: exit %d, want 15\n%s", r.code, r.stderr)
	}
	golden(t, "scope-not-granted", r, env, a.srv.URL)

	r = runEnv(t, env, append(remesh, "--operation-id", "op-scope")...)
	if r.code != 15 {
		t.Errorf("remesh create: exit %d, want 15\n%s", r.code, r.stdout)
	}
	if n := len(a.requests()); n != 2 {
		t.Errorf("%d requests, want 2: one GET, one POST", n)
	}
}
