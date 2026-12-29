package cmd

import (
	"cmp"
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
	"github.com/meshy-dev/meshy-cli/internal/exec"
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

// anyBearerTaskAPI answers GET /v2/tasks/{id} with *task, and a create
// of text-to-3d with that task's id, to any bearer token, recording which
// one each request carried. onGet, when set, runs before a GET of the task
// is answered. It has no download operation (POST /v2/tasks/{id}/download),
// as an API older than the operation: gateAPI has one.
func anyBearerTaskAPI(t *testing.T, task *string, seen *[]string, onGet func()) *api {
	return newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		*seen = append(*seen, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/openapi/v2/tasks/"+fileTaskID:
			if onGet != nil {
				onGet()
			}
			io.WriteString(w, *task)
		case r.Method == http.MethodPost && r.URL.Path == "/openapi/v2/text-to-3d":
			w.WriteHeader(http.StatusAccepted)
			io.WriteString(w, `{"id":"`+fileTaskID+`","status":"PENDING"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/openapi/v2/tasks/"+fileTaskID+"/download":
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"type":"not_found","code":"route_not_found","message":"no such route"}`)
		default:
			w.WriteHeader(http.StatusTeapot)
		}
	})
}

// storeLogin stores an OAuth login under profile default whose access
// token is token, fresh enough to be sent without a refresh.
func storeLogin(t *testing.T, e authEnv, token string) {
	t.Helper()
	now := time.Now()
	if _, err := e.store(t).SaveProfile(t.Context(), "default", auth.Profile{Kind: auth.KindOAuth,
		AccessToken: token, RefreshToken: "rt-" + token[len(token)-12:], LoginID: "login-" + token[len(token)-12:],
		IssuedAt: now.UnixMilli(), ExpiresAt: now.Add(15 * time.Minute).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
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
// when its files are asked for in a directory, with or without --all, or by
// the name or path of a file left out (a preview asked for so is saved, see
// TestDownloadSavesAPreviewAskedFor); the error says why when the
// credential the task was read with tells.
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
			a := anyBearerTaskAPI(t, &task, &seen, nil)
			e := newAuthEnv(t)
			e["MESHY_BASE_URL_V2"] = a.srv.URL + "/openapi/v2"
			bearer := "Bearer msy_test_key"
			if c.token == "" {
				e["MESHY_API_KEY"] = "msy_test_key"
			} else {
				storeLogin(t, e, c.token)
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
				// The hint saves the same task's files with the command
				// that reads it again, with this run's credential.
				save := " save the files of task " + fileTaskID + " with: meshy " + args[0] + " "
				recovery, _ := errObj["recovery"].(map[string]any)
				hint, _ := errObj["hint"].(string)
				if c.wantCode == output.CodeAuth {
					// Another site than production's: no command to run as
					// it is, and the hint names the profile.
					if recovery["action"] != "login" || recovery["command"] != nil || !strings.Contains(msg, downloadScope) ||
						!strings.HasPrefix(hint, "Sign in again with meshy auth login --profile default, keeping MESHY_BASE_URL_V2 as it is and the permission to download files; then"+save) {
						t.Errorf("%q: the error does not say to sign in again and save the task's files: %v", args, errObj)
					}
				} else if recovery != nil || !strings.HasPrefix(hint, files.WithheldCauses+". Once the credential this command used can download them,"+save) {
					t.Errorf("%q: recovery %v, hint %q; want none, and the hint naming every cause", args, recovery, hint)
				}
			}
			// The task was read with the run's credential; no file was fetched.
			if len(seen) == 0 || !strings.HasSuffix(seen[0], " "+bearer) {
				t.Errorf("the API saw %q, want %q", seen, bearer)
			}
			// Only a login that may download files asks the download
			// operation for a link, which this API does not have.
			asks := 0
			for _, s := range seen {
				if strings.HasPrefix(s, "POST ") {
					asks++
				}
			}
			if mayAsk := c.token != "" && c.wantCode != output.CodeAuth; (asks > 0) != mayAsk {
				t.Errorf("the download operation was asked %d times; a credential that may ask: %v", asks, mayAsk)
			}
			if got := h.credentialsSeen(); len(got) > 0 {
				t.Errorf("the file host saw %q", got)
			}
		})
	}
}

// A login without the download permission, on a site --base-url-v2 chose:
// the login the hint gives does not carry the flag, so the hint says to set
// MESHY_BASE_URL_V2 to that site first, also over a variable that names
// another one. Without it, the login would land in the production file and
// replace a profile of the same name there.
func TestWithheldLinksOnABaseTheFlagChose(t *testing.T) {
	for name, other := range map[string]string{
		"no MESHY_BASE_URL_V2":                  "",
		"MESHY_BASE_URL_V2 naming another site": "https://api.other.test/openapi/v2",
	} {
		t.Run(name, func(t *testing.T) {
			h := newFileHost(t)
			task := h.task("SUCCEEDED", "text-to-3d", withheldOutput)
			var seen []string
			a := anyBearerTaskAPI(t, &task, &seen, nil)
			base := a.srv.URL + "/openapi/v2"
			e := newAuthEnv(t)
			e["MESHY_BASE_URL_V2"] = base // where the login is stored: the file of a site off production
			storeLogin(t, e, accessToken(t, true, "openid task:task:read task:task:create"))
			e["MESHY_BASE_URL_V2"] = other
			out := filepath.Join(t.TempDir(), "out")
			r, env := e.run(t, "download", fileTaskID, "-o", out, "--base-url-v2", base)
			want := "With MESHY_BASE_URL_V2 set to " + base + ", sign in again with meshy auth login --profile default, keeping the permission to download files; " +
				"then save the files of task " + fileTaskID + " with: meshy download " + fileTaskID + " -o " + files.ShellWord(out) + " --base-url-v2 " + base + " --profile default"
			if hint, _ := field(env, "error.hint").(string); r.code != output.ExitAuth || hint != want || field(env, "error.recovery.command") != nil {
				t.Errorf("exit %d, hint %q, recovery %v; want %d, %q and no command", r.code, hint, field(env, "error.recovery"), output.ExitAuth, want)
			}
		})
	}
}

// A host app's login, handed over as DSH_MESHY_CREDENTIAL, is signed in
// again in the host app: a login made here would not replace the token it
// hands each call.
func TestWithheldLinksOfAHostCredential(t *testing.T) {
	h := newFileHost(t)
	task := h.task("SUCCEEDED", "text-to-3d", withheldOutput)
	var seen []string
	a := anyBearerTaskAPI(t, &task, &seen, nil)
	e := newAuthEnv(t)
	e["MESHY_BASE_URL_V2"] = a.srv.URL + "/openapi/v2"
	host := accessToken(t, true, "openid task:task:read task:task:create")
	e["DSH_MESHY_CREDENTIAL"] = host
	out := filepath.Join(t.TempDir(), "out")

	r, env := e.run(t, "download", fileTaskID, "-o", out)
	errObj, _ := env["error"].(map[string]any)
	recovery, _ := errObj["recovery"].(map[string]any)
	hint, _ := errObj["hint"].(string)
	if r.code != output.ExitAuth || errObj["code"] != string(output.CodeAuth) || recovery["action"] != "login" || recovery["command"] != nil ||
		!strings.HasPrefix(hint, "Sign in again in the host app that sets DSH_MESHY_CREDENTIAL, keeping the permission to download files; then, once it hands over the new credential, save the files of task "+fileTaskID+" with: meshy download "+fileTaskID+" -o ") ||
		strings.Contains(hint, "meshy auth login") {
		t.Errorf("exit %d, error %v; want exit 3, a login recovery without a command, and the host app to sign in again", r.code, errObj)
	}
	if len(seen) != 1 || !strings.HasSuffix(seen[0], " Bearer "+host) {
		t.Errorf("the API saw %q, want the host's token", seen)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("%s: %v, want nothing written", out, err)
	}
}

// The error goes by the login the task was read with, even when another
// one replaced it on disk before the error was made.
func TestWithheldLinksGoByTheLoginThatReadTheTask(t *testing.T) {
	h := newFileHost(t)
	task := h.task("SUCCEEDED", "text-to-3d", withheldOutput)
	var seen []string
	e := newAuthEnv(t)
	without := accessToken(t, true, "openid task:task:read")
	replaced := false
	a := anyBearerTaskAPI(t, &task, &seen, func() {
		if !replaced {
			replaced = true
			storeLogin(t, e, accessToken(t, false, "openid profile email full"))
		}
	})
	e["MESHY_BASE_URL_V2"] = a.srv.URL + "/openapi/v2"
	storeLogin(t, e, without)

	r, env := e.run(t, "download", fileTaskID, "-o", filepath.Join(t.TempDir(), "out"))
	if r.code != output.ExitAuth || field(env, "error.code") != "auth" || !replaced {
		t.Fatalf("exit %d, replaced %v\n%s", r.code, replaced, r.stdout)
	}
	if len(seen) != 1 || !strings.HasSuffix(seen[0], " Bearer "+without) {
		t.Errorf("requests %q", seen)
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
	r := runEnv(t, s.env(t), "make", "a lovely baby husky", "-o", dir, "--format", "json")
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

// After make has paid for a task, a login without the download permission
// is told to sign in again and save that task's files, never to run make
// again.
func TestMakeWithALoginWithoutTheDownloadScope(t *testing.T) {
	h := newFileHost(t)
	task := h.task("SUCCEEDED", "text-to-3d", withheldOutput)
	var seen []string
	a := anyBearerTaskAPI(t, &task, &seen, nil)
	e := newAuthEnv(t)
	e["MESHY_BASE_URL_V2"] = a.srv.URL + "/openapi/v2"
	storeLogin(t, e, accessToken(t, true, "openid task:task:read task:task:create"))

	dir := outDir(t)
	r, env := e.run(t, "make", "a lovely baby husky", "-o", dir)
	hint, _ := field(env, "error.hint").(string)
	if r.code != output.ExitAuth || field(env, "error.recovery.action") != "login" || field(env, "result.task_id") != fileTaskID {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
	if !strings.Contains(hint, "; then save the files of task "+fileTaskID+" with: meshy tasks get "+fileTaskID+" -o ") || strings.Contains(hint, "meshy make") {
		t.Errorf("hint %q", hint)
	}
	posts := 0
	for _, l := range seen {
		if strings.HasPrefix(l, "POST ") {
			posts++
		}
	}
	if posts != 1 {
		t.Errorf("%d creates, want 1: %q", posts, seen)
	}
}

// A relief asked for its depth map alone keeps the target formats of its
// request, which it does not produce; its depth map is saved.
func TestDownloadOfADepthMapRelief(t *testing.T) {
	h := newFileHost(t)
	task := `{"id":"` + fileTaskID + `","type":"relief","status":"SUCCEEDED","progress":100,"input":{"target_formats":["glb"]},` +
		`"output":{"model_urls":{},"depth_map_url":"` + h.srv.URL + `/f/preview.png","thumbnail_url":"` + h.srv.URL + `/f/preview.png"}}`
	a := taskAPI(t, &task)
	r := runEnv(t, a.env(t), "download", fileTaskID, "-o", outDir(t), "--format", "json")
	if got := savedNames(t, r.envelope(t)); r.code != 0 || !slices.Equal(got, []string{"depth_map.png", "thumbnail.png"}) {
		t.Errorf("exit %d, saved %q\n%s", r.code, got, r.stdout)
	}
}

// The login to sign in again is the profile that answered, on the site that
// answered: its region comes from that site, never from the credentials
// file, which another login may hold by then.
func TestSignInAgainGoesByTheSiteThatAnswered(t *testing.T) {
	env := map[string]string{"MESHY_CONFIG_DIR": t.TempDir(), "MESHY_KEYRING": "file", "MESHY_KEYRING_SERVICE": "meshy-cli-test-cmd"}
	getenv := func(k string) string { return env[k] }
	path, err := auth.CredentialsPath(getenv, "")
	if err != nil {
		t.Fatal(err)
	}
	store := &auth.Store{Path: path, Keyring: &auth.Keyring{Getenv: getenv}}
	for _, name := range []string{"work", "my work"} {
		if _, err := store.SaveProfile(t.Context(), name, auth.Profile{Kind: auth.KindOAuth, AccessToken: "at", RefreshToken: "rt", LoginID: "l", Region: "cn"}); err != nil {
			t.Fatal(err)
		}
	}
	for region, want := range map[auth.Region]string{auth.RegionGlobal: "meshy auth login --profile work --region global", auth.RegionCN: "meshy auth login --profile work --region cn"} {
		x := &exec.Executor{Base: func() (string, error) { return auth.RegionBaseURL(region), nil }}
		if command, login := signInAgain(&Invocation{Getenv: getenv}, x, "work"); command != want || login != want {
			t.Errorf("%s: %q, %q; want %q", region, command, login, want)
		}
	}
	// Where there is no command to run as it is, the one to copy is still a
	// command alone, with the region of the site that answered on a
	// production site: a name the shell needs quoted, a credentials file of
	// one's own, MESHY_BASE_URL_V2 set to a production or another site.
	for _, c := range []struct {
		profile, base string
		env           map[string]string
		want          string
	}{
		{"my work", auth.RegionBaseURL(auth.RegionGlobal), nil, "meshy auth login --profile 'my work' --region global"},
		{"my work", auth.RegionBaseURL(auth.RegionCN), nil, "meshy auth login --profile 'my work' --region cn"},
		{"work", auth.RegionBaseURL(auth.RegionCN), map[string]string{"MESHY_CREDENTIALS_PATH": filepath.Join(t.TempDir(), "c.json")},
			"meshy auth login --profile work --region cn"},
		{"work", auth.RegionBaseURL(auth.RegionCN), map[string]string{"MESHY_BASE_URL_V2": auth.RegionBaseURL(auth.RegionCN)},
			"meshy auth login --profile work --region cn"},
		{"work", "https://api.test/openapi/v2", map[string]string{"MESHY_BASE_URL_V2": "https://api.test/openapi/v2"},
			"meshy auth login --profile work"},
	} {
		x := &exec.Executor{Base: func() (string, error) { return c.base, nil }}
		get := func(k string) string { return cmp.Or(c.env[k], env[k]) }
		if command, login := signInAgain(&Invocation{Getenv: get}, x, c.profile); command != "" || login != c.want {
			t.Errorf("%s on %s, %v: %q, %q; want %q", c.profile, c.base, c.env, command, login, c.want)
		}
	}
}
