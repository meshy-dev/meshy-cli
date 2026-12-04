package cmd

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/auth"
	"github.com/meshy-dev/meshy-cli/internal/catalog"
	"github.com/meshy-dev/meshy-cli/internal/files"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

// withheldOutput is a text-to-3d task's output as the API sends it to a
// credential without the permission to download files: the previews, and
// the file fields with no link.
const withheldOutput = `{"model_urls":{},"thumbnail_url":"https://f.test/f/preview.png","alpha_thumbnail_url":null,` +
	`"texture_urls":[{"base_color":null,"metallic":null}]}`

// accessToken is an access token whose claims say what the API holds it to,
// as the server's JWTs carry them: msy_restricted and scope, when given.
func accessToken(t *testing.T, restricted bool, scope string) string {
	t.Helper()
	claims := map[string]any{"iss": "https://api.example.test", "jti": "at-1"}
	if restricted {
		claims["msy_restricted"] = true
	}
	if scope != "" {
		claims["scope"] = scope
	}
	b, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"RS256","typ":"at+jwt"}`)) + "." + enc(b) + ".sig"
}

// anyBearerTaskAPI answers GET /v2/tasks/{id} with *task to any bearer
// token, and records which one each request carried.
func anyBearerTaskAPI(t *testing.T, task *string, seen *[]string) *api {
	return newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		*seen = append(*seen, r.Header.Get("Authorization"))
		if r.Method == http.MethodGet && r.URL.Path == "/openapi/v2/tasks/"+fileTaskID {
			io.WriteString(w, *task)
			return
		}
		w.WriteHeader(http.StatusTeapot)
	})
}

// A login asks for the scope that brings a task's file links, which no
// operation declares, from the catalog's response scopes.
func TestLoginAsksForTheDownloadScope(t *testing.T) {
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(cat.ResponseScopes, downloadScope) {
		t.Fatalf("the catalog's response scopes %q leave out %s", cat.ResponseScopes, downloadScope)
	}
	if slices.Contains(cat.Scopes, downloadScope) {
		t.Errorf("an operation declares %s; it is meant to come from response_scopes", downloadScope)
	}
	asked := strings.Fields(loginScope(cat))
	want := slices.Concat([]string{"openid", "profile", "email"}, cat.Scopes, cat.ResponseScopes)
	if !slices.Equal(asked, want) {
		t.Errorf("loginScope = %q, want %q", asked, want)
	}
}

// A task whose file links the API left out is refused, with nothing saved,
// however its files are asked for; the error says why when this run's
// credential tells.
func TestDownloadOfATaskWhoseLinksWereLeftOut(t *testing.T) {
	cases := map[string]struct {
		// token is the stored login's access token; "" uses an API key.
		token    string
		wantCode output.Code
		wantExit int
	}{
		"an API key": {"", output.CodeServer, output.ExitGeneric},
		"a login held to permissions without the download one": {
			accessToken(t, true, "openid task:task:read task:task:create"), output.CodeAuth, output.ExitAuth},
		"a login held to permissions with the download one": {
			accessToken(t, true, "openid task:task:read asset:file:download"), output.CodeServer, output.ExitGeneric},
		"a login with full access": {accessToken(t, false, "openid profile email"), output.CodeServer, output.ExitGeneric},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			h := newFileHost(t)
			task := h.task("SUCCEEDED", "text-to-3d", withheldOutput)
			var seen []string
			a := anyBearerTaskAPI(t, &task, &seen)
			e := newAuthEnv(t)
			e["MESHY_BASE_URL_V2"] = a.srv.URL + "/openapi/v2"
			bearer := "Bearer msy_test_key"
			if c.token == "" {
				e["MESHY_API_KEY"] = "msy_test_key"
			} else {
				now := time.Now()
				if _, err := e.store(t).SaveProfile(t.Context(), "default", auth.Profile{Kind: auth.KindOAuth,
					AccessToken: c.token, RefreshToken: "rt-1", LoginID: "login-1",
					IssuedAt: now.UnixMilli(), ExpiresAt: now.Add(15 * time.Minute).UnixMilli()}); err != nil {
					t.Fatal(err)
				}
				bearer = "Bearer " + c.token
			}

			for _, args := range [][]string{
				{"download", fileTaskID, "-o", "out"},
				{"download", fileTaskID, "-o", "out", "--all"},
				{"download", fileTaskID, "-o", "out", "--asset", "model_urls.glb"},
				{"download", fileTaskID, "-o", "chest.glb"},
				{"tasks", "get", fileTaskID, "-o", "out"},
			} {
				root := t.TempDir()
				for i := range args {
					if i > 0 && args[i-1] == "-o" {
						args[i] = filepath.Join(root, args[i])
					}
				}
				r, env := e.run(t, args...)
				errObj, _ := env["error"].(map[string]any)
				msg, _ := errObj["message"].(string)
				if r.code != c.wantExit || errObj["code"] != string(c.wantCode) || !strings.Contains(msg, "no link to the files of task "+fileTaskID) {
					t.Errorf("%q: exit %d, error %v; want exit %d, code %s", args, r.code, errObj, c.wantExit, c.wantCode)
					continue
				}
				if entries, _ := os.ReadDir(root); len(entries) > 0 {
					t.Errorf("%q: wrote %v", args, entries)
				}
				recovery, _ := errObj["recovery"].(map[string]any)
				hint, _ := errObj["hint"].(string)
				if c.wantCode == output.CodeAuth {
					if recovery["action"] != "login" || !strings.Contains(msg, downloadScope) ||
						!strings.Contains(hint, "keep the permission to download files") || !strings.Contains(hint, "meshy auth login") {
						t.Errorf("%q: the error does not say to sign in again: %v", args, errObj)
					}
				} else if recovery != nil || hint != files.WithheldHint {
					t.Errorf("%q: recovery %v, hint %q; want none, and the hint naming every cause", args, recovery, hint)
				}
			}
			// The task was read with the run's credential; no file was fetched.
			if len(seen) == 0 || seen[0] != bearer {
				t.Errorf("the API saw %q, want %q", seen, bearer)
			}
			if got := h.credentialsSeen(); len(got) > 0 {
				t.Errorf("the file host saw %q", got)
			}
		})
	}
}

// make -o, which promises a model, fails without one.
func TestMakeWithoutTheModelLinkFails(t *testing.T) {
	s := newMakeServer(t)
	s.mu.Lock()
	s.tasks[textTaskID] = `{"id":"` + textTaskID + `","type":"text-to-3d","status":"SUCCEEDED","progress":100,` +
		`"input":{"target_formats":["glb"]},"output":` + strings.ReplaceAll(withheldOutput, "https://f.test", s.files.srv.URL) + `}`
	s.mu.Unlock()
	dir := outDir(t)
	r := runEnv(t, s.env(t), "make", "a low-poly fox", "-o", dir, "--format", "json")
	env := r.envelope(t)
	msg, _ := field(env, "error.message").(string)
	if r.code != output.ExitGeneric || field(env, "error.code") != "server" ||
		!strings.Contains(msg, "SUCCEEDED, but saving its files failed: the API sent no link to the files of task "+textTaskID) {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
	// The task is in the result, to download once the cause is fixed.
	if field(env, "result.task_id") != textTaskID {
		t.Errorf("result %v", field(env, "result"))
	}
	if _, err := os.Stat(dir); err == nil {
		t.Errorf("created %s", dir)
	}
}

// A task without a format it was asked to produce fails the default
// download; --all and --asset still save what it has.
func TestDownloadOfATaskWithoutAFormatItWasAskedFor(t *testing.T) {
	h := newFileHost(t)
	task := `{"id":"` + fileTaskID + `","type":"image-to-3d","status":"SUCCEEDED","progress":100,"input":{"target_formats":["glb","OBJ"]},` +
		`"output":` + strings.ReplaceAll(modelOutput, "https://f.test", h.srv.URL) + `}`
	a := taskAPI(t, &task)
	env := a.env(t)

	dir := outDir(t)
	r := runEnv(t, env, "download", fileTaskID, "-o", dir, "--format", "json")
	e := r.envelope(t)
	if r.code != output.ExitGeneric || field(e, "error.code") != "server" ||
		field(e, "error.message") != "the API sent no link to the obj that task "+fileTaskID+" was asked to produce (nothing was downloaded)" {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Errorf("created %s", dir)
	}
	// A file path is refused when it asks for that format, and saves the
	// format it names otherwise.
	root := t.TempDir()
	r = runEnv(t, env, "download", fileTaskID, "-o", filepath.Join(root, "m.OBJ"), "--format", "json")
	if e := r.envelope(t); r.code != output.ExitGeneric ||
		field(e, "error.message") != "the API sent no link to the obj that task "+fileTaskID+" was asked to produce (nothing was downloaded)" {
		t.Errorf("-o m.OBJ: exit %d\n%s", r.code, r.stdout)
	}
	if entries, _ := os.ReadDir(root); len(entries) > 0 {
		t.Errorf("-o m.OBJ wrote %v", entries)
	}
	for _, more := range [][]string{{"-o", outDir(t), "--all"}, {"-o", outDir(t), "--asset", "model_urls.glb"}, {"-o", filepath.Join(t.TempDir(), "m.glb")}} {
		r = runEnv(t, env, slices.Concat([]string{"download", fileTaskID, "--format", "json"}, more)...)
		if r.code != 0 {
			t.Errorf("%q: exit %d\n%s", more, r.code, r.stdout)
		}
	}
}
