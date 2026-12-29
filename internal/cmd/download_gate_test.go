package cmd

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

const downloadOp = "POST /openapi/v2/tasks/" + fileTaskID + "/download"

// withheldRigOutput is a rigging task's output with its links left out.
const withheldRigOutput = `{"rigged_character_glb_url":null,"rigged_character_fbx_url":null,"basic_animations":{"walking_glb_url":null,"running_glb_url":null}}`

// gateAPI answers GET /v2/tasks/{id} with *task and the download operation
// with answer's status and body, to any bearer token.
func gateAPI(t *testing.T, task *string, answer func() (int, string)) *api {
	return newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/openapi/v2/tasks/"+fileTaskID:
			io.WriteString(w, *task)
		case r.Method == http.MethodPost && r.URL.Path == "/openapi/v2/tasks/"+fileTaskID+"/download":
			status, body := answer()
			w.WriteHeader(status)
			io.WriteString(w, body)
		default:
			w.WriteHeader(http.StatusTeapot)
		}
	})
}

// asks are the bodies the download operation was sent.
func asks(a *api) []string {
	var out []string
	for _, line := range a.requests() {
		if body, ok := strings.CutPrefix(line, downloadOp+" "); ok {
			out = append(out, body)
		}
	}
	return out
}

// A login reads a task whose file links the API left out, and saves its
// files through the download operation: one call per file, with the login's
// token, for the format the path or --asset names, else the GLB. The file
// host sees no credential.
func TestDownloadThroughTheDownloadOperation(t *testing.T) {
	for name, c := range map[string]struct {
		output string
		args   []string
		link   string
		asks   []string
		saved  []string
	}{
		"a directory":         {withheldOutput, []string{"download", fileTaskID, "-o", "out"}, "/f/model.glb", []string{`{"format":"glb","no_zip":true}`}, []string{"meta.json", "model.glb", "thumbnail.png"}},
		"tasks get -o":        {withheldOutput, []string{"tasks", "get", fileTaskID, "-o", "out"}, "/f/model.glb", []string{`{"format":"glb","no_zip":true}`}, []string{"meta.json", "model.glb", "thumbnail.png"}},
		"a file path":         {withheldOutput, []string{"download", fileTaskID, "-o", "chest.glb"}, "/f/model.glb", []string{`{"format":"glb","no_zip":true}`}, []string{"chest.glb", "chest_meta.json"}},
		"a rig as FBX":        {withheldRigOutput, []string{"download", fileTaskID, "-o", "hero.fbx"}, "/f/rigged.fbx", []string{`{"format":"fbx","no_zip":true}`}, []string{"hero.fbx", "hero_meta.json"}},
		"a clip of a rig":     {withheldRigOutput, []string{"download", fileTaskID, "-o", "out", "--asset", "basic_animations.walking_glb_url"}, "/f/rigged.glb", []string{`{"animation":"walking","format":"glb","no_zip":true}`}, []string{"meta.json", "walking.glb"}},
		"a rig in directory":  {withheldRigOutput, []string{"download", fileTaskID, "-o", "out"}, "/f/rigged.glb", []string{`{"format":"glb","no_zip":true}`}, []string{"meta.json", "rigged_character.glb"}},
		"a rig held to scope": {withheldRigOutput, []string{"download", fileTaskID, "-o", "out", "--profile", "default"}, "/f/rigged.glb", []string{`{"format":"glb","no_zip":true}`}, []string{"meta.json", "rigged_character.glb"}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newFileHost(t)
			task := h.task("SUCCEEDED", "image-to-3d", c.output)
			a := gateAPI(t, &task, func() (int, string) { return http.StatusOK, `{"url":"` + h.srv.URL + c.link + `"}` })
			e := newAuthEnv(t)
			e["MESHY_BASE_URL_V2"] = a.srv.URL + "/openapi/v2"
			token := accessToken(t, false, "openid profile email")
			if name == "a rig held to scope" {
				token = accessToken(t, true, "openid task:task:read asset:file:download")
			}
			storeLogin(t, e, token)

			root := t.TempDir()
			args := slices.Clone(c.args)
			for i := range args {
				if i > 0 && args[i-1] == "-o" {
					args[i] = filepath.Join(root, args[i])
				}
			}
			r, env := e.run(t, args...)
			if r.code != output.ExitOK || env["ok"] != true {
				t.Fatalf("exit %d: %s", r.code, r.stdout)
			}
			if got := asks(a); !slices.Equal(got, c.asks) {
				t.Errorf("the download operation was asked %q, want %q", got, c.asks)
			}
			dir := root
			if _, err := os.Stat(filepath.Join(root, "out")); err == nil {
				dir = filepath.Join(root, "out")
			}
			var saved []string
			entries, _ := os.ReadDir(dir)
			for _, f := range entries {
				saved = append(saved, f.Name())
			}
			if !slices.Equal(saved, c.saved) {
				t.Errorf("saved %q, want %q", saved, c.saved)
			}
			if got := h.credentialsSeen(); len(got) > 0 {
				t.Errorf("the file host saw %q", got)
			}
		})
	}
}

// What the download operation refuses: for the plan, a credit error that
// keeps the task and offers no top-up; a format the task does not download
// as, a validation error that names the formats; a task or an API it does
// not serve, the error of links left out. Nothing is written.
func TestDownloadOperationRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		status   int
		body     string
		wantCode output.Code
		wantExit int
		hint     string
	}{
		"the plan": {http.StatusForbidden, `{"type":"forbidden","code":"plan_upgrade_required","message":"Please upgrade plan to download models"}`,
			output.CodeCredit, output.ExitCredit, "Once the plan allows, save its files with: meshy download " + fileTaskID + " -o "},
		"a format the task has not": {http.StatusBadRequest, `{"type":"invalid_request","code":"parameter_invalid_value","message":"The task does not download in this format"}`,
			output.CodeValidation, output.ExitValidation, "name the format with -o <name>.<format>"},
		"a task whose links are its own": {http.StatusBadRequest, `{"type":"invalid_request","code":"input_task_unsupported","message":"This task's file links are in the task object"}`,
			output.CodeServer, output.ExitGeneric, "save the files of task " + fileTaskID + " with: meshy download "},
		"a task it does not find": {http.StatusNotFound, `{"type":"not_found","code":"task_not_found","message":"Task not found"}`,
			output.CodeServer, output.ExitGeneric, "save the files of task " + fileTaskID + " with: meshy download "},
		"moderation": {http.StatusForbidden, `{"type":"forbidden","code":"moderation_blocked","message":"This content can't be downloaded"}`,
			output.CodeValidation, output.ExitValidation, "Content moderation withholds the files of task " + fileTaskID},
		"a missing permission": {http.StatusForbidden, `{"type":"permission_denied","code":"scope_not_granted","message":"This credential lacks the permissions the request needs: asset:file:download","required_scopes":["asset:file:download"]}`,
			output.CodeAuth, output.ExitAuth, " Then save the files of task " + fileTaskID + " with: meshy download " + fileTaskID + " -o "},
		"files not ready yet": {http.StatusConflict, `{"type":"conflict","code":"task_in_progress","message":"The task has not finished"}`,
			output.CodeConflict, output.ExitConflict, "run the same command again in a moment: meshy download " + fileTaskID + " -o "},
		"an outage": {http.StatusServiceUnavailable, `{"type":"api_error","code":"service_unavailable","message":"try again shortly"}`,
			output.CodeServer, output.ExitGeneric, ""},
	} {
		t.Run(name, func(t *testing.T) {
			h := newFileHost(t)
			task := h.task("SUCCEEDED", "image-to-3d", withheldOutput)
			a := gateAPI(t, &task, func() (int, string) { return c.status, c.body })
			e := newAuthEnv(t)
			e["MESHY_BASE_URL_V2"] = a.srv.URL + "/openapi/v2"
			storeLogin(t, e, accessToken(t, false, "openid profile email"))

			root := t.TempDir()
			r, env := e.run(t, "download", fileTaskID, "-o", filepath.Join(root, "out"))
			errObj, _ := env["error"].(map[string]any)
			hint, _ := errObj["hint"].(string)
			if r.code != c.wantExit || errObj["code"] != string(c.wantCode) || !strings.Contains(hint, c.hint) {
				t.Errorf("exit %d, error %v; want exit %d, code %s, a hint with %q", r.code, errObj, c.wantExit, c.wantCode, c.hint)
			}
			details, _ := errObj["details"].(map[string]any)
			if name == "the plan" && (errObj["recovery"] != nil || !strings.Contains(hint, "credits do not lift that") || details["code"] != "plan_upgrade_required") {
				t.Errorf("a refusal for the plan offers %v, hint %q, details %v; want no recovery, no top-up, and the API's code", errObj["recovery"], hint, details)
			}
			// Sent once, also when the API was out: a link it issued counts.
			if got := asks(a); len(got) != 1 {
				t.Errorf("the download operation was asked %q, want once", got)
			}
			if entries, _ := os.ReadDir(root); len(entries) > 0 {
				t.Errorf("wrote %v", entries)
			}
			if got := h.credentialsSeen(); len(got) > 0 {
				t.Errorf("the file host saw %q", got)
			}
		})
	}
}

// An API key is not sent to the download operation, which takes a login
// alone; neither is a login held to permissions without the download one.
func TestDownloadOperationTakesALoginThatMayDownload(t *testing.T) {
	for name, token := range map[string]string{
		"an API key": "",
		"a login without the download permission": accessToken(t, true, "openid task:task:read task:task:create"),
	} {
		t.Run(name, func(t *testing.T) {
			h := newFileHost(t)
			task := h.task("SUCCEEDED", "image-to-3d", withheldOutput)
			a := gateAPI(t, &task, func() (int, string) { return http.StatusOK, `{"url":"` + h.srv.URL + `/f/model.glb"}` })
			e := newAuthEnv(t)
			e["MESHY_BASE_URL_V2"] = a.srv.URL + "/openapi/v2"
			if token == "" {
				e["MESHY_API_KEY"] = "msy_test_key"
			} else {
				storeLogin(t, e, token)
			}
			root := t.TempDir()
			r, env := e.run(t, "download", fileTaskID, "-o", filepath.Join(root, "out"))
			errObj, _ := env["error"].(map[string]any)
			msg, _ := errObj["message"].(string)
			if r.code == output.ExitOK || !strings.Contains(msg, "no link to the files of task "+fileTaskID) || len(asks(a)) != 0 {
				t.Errorf("exit %d, error %v, asked %q; want the error of links left out, and no ask", r.code, errObj, asks(a))
			}
			if entries, _ := os.ReadDir(root); len(entries) > 0 {
				t.Errorf("wrote %v", entries)
			}
		})
	}
}
