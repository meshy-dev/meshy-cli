package cmd

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

// scopeAPI refuses every key but msy_full with 403 scope_not_granted,
// naming the permission of the request's method, and answers msy_full with
// a task.
func scopeAPI(t *testing.T) *api {
	return newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer msy_full" {
			io.WriteString(w, createdTask)
			return
		}
		scope := "task:task:read"
		if r.Method == http.MethodPost {
			scope = "task:task:create"
		}
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, `{"type":"permission_denied","code":"scope_not_granted","message":"This credential lacks the permissions the request needs: `+scope+`","doc_url":null,"required_scopes":["`+scope+`"]}`)
	})
}

var getTask = []string{"tasks", "get", "0193a1b2-0000-7000-8000-000000000001", "--format", "json"}

func hintOf(t *testing.T, r run) string {
	t.Helper()
	var env struct {
		Error struct {
			Hint string `json:"hint"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &env); err != nil {
		t.Fatalf("stdout is not an envelope: %v\n%s", err, r.stdout)
	}
	return env.Error.Hint
}

// A read and a create the API refuses with 403 scope_not_granted both exit
// 15, and the envelope names the missing permission.
func TestScopeNotGrantedGolden(t *testing.T) {
	a := scopeAPI(t)
	env := a.env(t)
	r := runEnv(t, env, getTask...)
	if r.code != 15 {
		t.Errorf("tasks get: exit %d, want 15\n%s", r.code, r.stderr)
	}
	golden(t, "scope-not-granted", r, env, a.srv.URL)

	r = runEnv(t, env, append(remesh, "--operation-id", "op-scope")...)
	if r.code != 15 {
		t.Errorf("remesh create: exit %d, want 15\n%s", r.code, r.stdout)
	}
	if h, want := hintOf(t, r), "this request needs task:task:create."; !strings.Contains(h, want) {
		t.Errorf("remesh create hint %q, want it to contain %q", h, want)
	}
	if n := len(a.requests()); n != 2 {
		t.Errorf("%d requests, want 2: one GET, one POST", n)
	}
}

// For a stored profile named by --profile, the login the hint prints, run
// as printed with a key that has the permission, replaces that profile's
// key: the same command then succeeds. The default profile holds msy_full,
// so a login without --profile would leave the refused key in use.
func TestScopeHintLoginReplacesTheProfileInUse(t *testing.T) {
	a := scopeAPI(t)
	env := a.env(t)
	delete(env, "MESHY_API_KEY")
	run := func(args ...string) run {
		t.Helper()
		r := runEnv(t, env, args...)
		if r.code != 0 && r.code != 15 {
			t.Fatalf("%v: exit %d\n%s%s", args, r.code, r.stdout, r.stderr)
		}
		return r
	}
	run("auth", "login", "--with-key", "msy_full")
	run("auth", "login", "--with-key", "msy_limited", "--profile", "work")
	get := append(append([]string{}, getTask...), "--profile", "work")
	r := run(get...)
	if r.code != 15 {
		t.Fatalf("exit %d, want 15\n%s", r.code, r.stdout)
	}
	_, login, _ := strings.Cut(hintOf(t, r), ": meshy ")
	login, _, ok := strings.Cut(login, ". If the API")
	if !ok || !strings.Contains(login, "--profile work") {
		t.Fatalf("hint %q prints no login under --profile work", hintOf(t, r))
	}
	run(strings.Fields(strings.ReplaceAll(login, "msy_...", "msy_full"))...)
	if r := run(get...); r.code != 0 {
		t.Errorf("after the printed login: exit %d, want 0\n%s", r.code, r.stdout)
	}
}
