package cmd

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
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

// The hint's next step replaces the credential the run used, wherever it
// came from: after doing what it says, the same command sends the new key.
func TestScopeHintReplacesTheCredentialInUse(t *testing.T) {
	cases := []struct {
		name string
		// setup puts msy_limited where the case reads it from and returns
		// the extra arguments of the command.
		setup func(t *testing.T, env map[string]string) []string
		hint  string
		// recover does what the hint says, with msy_full.
		recover func(t *testing.T, env map[string]string, hint string)
	}{
		{
			name: "MESHY_API_KEY",
			setup: func(t *testing.T, env map[string]string) []string {
				env["MESHY_API_KEY"] = "msy_limited"
				return nil
			},
			hint: "The credential is limited to some permissions, and this request needs task:task:read. " +
				"Set MESHY_API_KEY to a key that has them; it takes precedence over a stored login.",
			recover: func(t *testing.T, env map[string]string, _ string) { env["MESHY_API_KEY"] = "msy_full" },
		},
		{
			name: "--api-key-file",
			setup: func(t *testing.T, env map[string]string) []string {
				file := filepath.Join(env["MESHY_CONFIG_DIR"], "meshy.env")
				writeFile(t, file, "MESHY_API_KEY=msy_limited\n")
				return []string{"--api-key-file", file}
			},
			hint: "The credential is limited to some permissions, and this request needs task:task:read. " +
				"Set MESHY_API_KEY in the --api-key-file to a key that has them.",
			recover: func(t *testing.T, env map[string]string, _ string) {
				writeFile(t, filepath.Join(env["MESHY_CONFIG_DIR"], "meshy.env"), "MESHY_API_KEY=msy_full\n")
			},
		},
		{
			name: "host credential",
			setup: func(t *testing.T, env map[string]string) []string {
				env["DSH_MESHY_CREDENTIAL"] = "msy_limited"
				return nil
			},
			hint: "The credential is limited to some permissions, and this request needs task:task:read. " +
				"The key comes from DSH_MESHY_CREDENTIAL, which the app running meshy sets: give that app a key that has them.",
			recover: func(t *testing.T, env map[string]string, _ string) { env["DSH_MESHY_CREDENTIAL"] = "msy_full" },
		},
		{
			name: "active stored profile",
			setup: func(t *testing.T, env map[string]string) []string {
				login(t, env, "auth", "login", "--with-key", "msy_limited")
				return nil
			},
			hint: "The credential is limited to some permissions, and this request needs task:task:read. " +
				"Sign in again with a key that has them: meshy auth login --with-key msy_... (or export MESHY_API_KEY).",
			recover: runHintLogin,
		},
		{
			name: "stored profile named by --profile",
			setup: func(t *testing.T, env map[string]string) []string {
				login(t, env, "auth", "login", "--with-key", "msy_full")
				login(t, env, "auth", "login", "--with-key", "msy_limited", "--profile", "work")
				return []string{"--profile", "work"}
			},
			hint: "The credential is limited to some permissions, and this request needs task:task:read. " +
				"Sign in again with a key that has them: meshy auth login --with-key msy_... --profile work (or export MESHY_API_KEY).",
			recover: runHintLogin,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := scopeAPI(t)
			env := a.env(t)
			delete(env, "MESHY_API_KEY")
			args := append(append([]string{}, getTask...), tc.setup(t, env)...)
			r := runEnv(t, env, args...)
			if r.code != 15 {
				t.Fatalf("exit %d, want 15\n%s%s", r.code, r.stdout, r.stderr)
			}
			hint := hintOf(t, r)
			const paused = " If the API's message says credentials limited to some permissions are not accepted at the moment, retry later or use a key with full access."
			if hint != tc.hint+paused {
				t.Errorf("hint %q\nwant %q", hint, tc.hint+paused)
			}
			tc.recover(t, env, hint)
			if r := runEnv(t, env, args...); r.code != 0 {
				t.Errorf("after doing what the hint says: exit %d, want 0\n%s", r.code, r.stdout)
			}
		})
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func login(t *testing.T, env map[string]string, args ...string) {
	t.Helper()
	if r := runEnv(t, env, args...); r.code != 0 {
		t.Fatalf("%v: exit %d\n%s%s", args, r.code, r.stdout, r.stderr)
	}
}

// runHintLogin runs the login command the hint prints, as printed, with
// msy_full for the key.
func runHintLogin(t *testing.T, env map[string]string, hint string) {
	t.Helper()
	_, cmd, ok := strings.Cut(hint, ": meshy ")
	cmd, _, _ = strings.Cut(cmd, " (or export")
	if !ok {
		t.Fatalf("hint %q prints no meshy command", hint)
	}
	login(t, env, strings.Fields(strings.ReplaceAll(cmd, "msy_...", "msy_full"))...)
}
