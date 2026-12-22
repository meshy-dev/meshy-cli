package cmd

import (
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// glbOf is a binary glTF with js as its JSON chunk.
func glbOf(js string) []byte {
	for len(js)%4 != 0 {
		js += " "
	}
	b := make([]byte, 20, 20+len(js))
	copy(b, "glTF")
	binary.LittleEndian.PutUint32(b[4:], 2)
	binary.LittleEndian.PutUint32(b[8:], uint32(20+len(js)))
	binary.LittleEndian.PutUint32(b[12:], uint32(len(js)))
	copy(b[16:], "JSON")
	return append(b, js...)
}

// cube is a glTF of one mesh of 12 triangles drawn twice.
const cube = `{"asset":{"version":"2.0"},"scene":0,"scenes":[{"nodes":[0,1]}],"nodes":[{"mesh":0},{"mesh":0}],` +
	`"accessors":[{"count":36},{"count":24}],"meshes":[{"primitives":[{"indices":0,"attributes":{"POSITION":1}}]}]}`

// facesDir is a real directory (no symbolic link in its path, so this
// CLI's and 0.8.8's absolute paths agree) with the files the inspect faces
// tests read.
func facesDir(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"cube.glb":          string(glbOf(cube)),
		"cube.gltf":         cube,
		"cycle.glb":         string(glbOf(`{"scenes":[{"nodes":[0]}],"nodes":[{"children":[0]}]}`)),
		"no-accessor.glb":   string(glbOf(`{"meshes":[{"primitives":[{"attributes":{}}]}]}`)),
		"short.glb":         string(glbOf(cube)[:30]),
		"points.obj":        "v 0 0 0\n",
		"task.json":         `{"id":"t-1","status":"SUCCEEDED","face_count":5000}`,
		"task-string.json":  `{"id":"t-1","status":"SUCCEEDED","face_count":"5000"}`,
		"task-none.json":    `{"id":"t-1","status":"SUCCEEDED"}`,
		"task-running.json": `{"id":"t-1","status":"IN_PROGRESS","face_count":null}`,
		"task-huge.json":    `{"id":"t-1","status":"SUCCEEDED","face_count":1e400}`,
		"task-frac.json":    `{"id":"t-1","status":"SUCCEEDED","face_count":12.5}`,
		"meta.json":         `{"task":{"id":"t-2","status":"SUCCEEDED","face_count":70000}}`,
		"v1-envelope.json":  `{"ok":true,"result":{"task":{"task_id":"t-3","raw":{"id":"t-3","status":"SUCCEEDED","face_count":10}}}}`,
		"v1-result.json":    `{"ok":true,"result":{"task":{"task_id":"t-4","status":"SUCCEEDED","face_count":400001}}}`,
		"no-task.json":      `{"hello":"world"}`,
		"bad.json":          `{"id":`,
		"no-id.json":        `{"status":"SUCCEEDED","face_count":1}`,
	} {
		if err := os.WriteFile(filepath.Join(d, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

// inspectCases are command lines both CLIs run in facesDir.
var inspectCases = [][]string{
	{"--model", "cube.glb", "--max-faces", "24"},
	{"--model", "cube.glb", "--max-faces", "23"},
	{"--model", "cube.gltf", "--max-faces", " 100 "},
	{"--model", "cube.glb", "--max-faces", "1"},
	{"--model", "cycle.glb", "--max-faces", "100"},
	{"--model", "no-accessor.glb", "--max-faces", "100"},
	{"--model", "short.glb", "--max-faces", "100"},
	{"--model", "points.obj", "--max-faces", "100"},
	{"--model", "none.glb", "--max-faces", "100"},
	{"--model", ".", "--max-faces", "100"},
	{"--task-json", "task.json", "--max-faces", "5000"},
	{"--task-json", "task.json", "--max-faces", "4999"},
	{"--task-json", "task-string.json", "--max-faces", "100"},
	{"--task-json", "task-none.json", "--max-faces", "100"},
	{"--task-json", "task-running.json", "--max-faces", "100"},
	{"--task-json", "task-huge.json", "--max-faces", "100"},
	{"--task-json", "task-frac.json", "--max-faces", "100"},
	{"--task-json", "meta.json", "--max-faces", "40000"},
	{"--task-json", "v1-envelope.json", "--max-faces", "10"},
	{"--task-json", "v1-result.json", "--max-faces", "300000"},
	{"--task-json", "no-task.json", "--max-faces", "100"},
	{"--task-json", "bad.json", "--max-faces", "100"},
	{"--task-json", "no-id.json", "--max-faces", "100"},
	{"--task-json", "none.json", "--max-faces", "100"},
	{"--model", "cube.glb"},
	{"--model", "cube.glb", "--max-faces", "0"},
	{"--model", "cube.glb", "--max-faces", "1e3"},
	{"--model", "cube.glb", "--max-faces", "9007199254740992"},
	{"--model", "cube.glb", "--task-json", "task.json", "--max-faces", "10"},
	{"--max-faces", "10"},
	{"--model", "cube.glb", "--max-faces", "10", "--save-json", "x.json"},
	{"--model", "cube.glb", "--max-faces", "10", "-o", "x.json"},
	{"--model", "cube.glb", "--max-faces", "10", "extra"},
}

func TestInspectFacesMatches088(t *testing.T) {
	ts088(t)
	d := facesDir(t)
	for _, args := range inspectCases {
		args = append([]string{"inspect", "faces"}, args...)
		name := strings.Join(args, " ")
		sameOutcome(t, name, runGo(t, d, args...), runTS(t, d, nil, args...))
	}
}

func TestInspectFacesModel(t *testing.T) {
	d := facesDir(t)
	t.Chdir(d)
	env := map[string]string{"MESHY_CONFIG_DIR": t.TempDir(), "MESHY_KEYRING": "file"}

	r := runEnv(t, env, "inspect", "faces", "--model", "cube.glb", "--max-faces", "24", "--format", "json")
	want := `{"face_count":24,"limit":24,"comparison":"lte","verdict":"pass","reason":null,` +
		`"source":{"kind":"model","path":` + jsonOf(filepath.Join(d, "cube.glb")) + `,"format":"glb","mesh_instances":2},` +
		`"task_id":null,"status":null,"suggestion":null,"saved_json":null}`
	if r.code != 0 || !strings.Contains(compact(t, r.stdout), `"result":`+want) {
		t.Errorf("pass: exit %d\n%s\nwant result %s", r.code, r.stdout, want)
	}

	r = runEnv(t, env, "inspect", "faces", "--model", "cube.glb", "--max-faces", "23", "--format", "json")
	env1 := decodeEnvelope(t, r.stdout)
	if r.code != 12 || field(env1, "error.code") != "check_failed" || field(env1, "result.verdict") != "fail" ||
		field(env1, "result.suggestion.command") != "meshy remesh create --model-url cube.glb --target-polycount 100" ||
		field(env1, "result.suggestion.executed") != false {
		t.Errorf("fail: exit %d\n%s", r.code, r.stdout)
	}

	// A structure written as null is not counted as empty: 0 faces would pass.
	if err := os.WriteFile("null.gltf", []byte(`{"scenes":[{"nodes":null}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	r = runEnv(t, env, "inspect", "faces", "--model", "null.gltf", "--max-faces", "24", "--format", "json")
	if e := decodeEnvelope(t, r.stdout); r.code != 2 || field(e, "error.code") != "usage" {
		t.Errorf("null nodes: exit %d\n%s", r.code, r.stdout)
	}
}

func TestInspectFacesTaskID(t *testing.T) {
	task := `{"id":"` + fileTaskID + `","status":"SUCCEEDED","face_count":350000,"model_urls":{}}`
	a := taskAPI(t, &task)
	env := a.env(t)
	ws, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	saved := filepath.Join(ws, "runs", "task.json") // runs/ does not exist yet

	r := runEnv(t, env, "inspect", "faces", "--task-id", " "+fileTaskID+" ", "--max-faces", "300000", "--save-json", saved, "--workspace", ws, "--format", "json")
	e := decodeEnvelope(t, r.stdout)
	if r.code != 12 || field(e, "result.source.kind") != "api" || field(e, "result.source.endpoint") != "/v2/tasks/"+fileTaskID ||
		field(e, "result.source.requests_made") != 1.0 || field(e, "result.task_id") != fileTaskID ||
		field(e, "result.suggestion.command") != "meshy remesh create --input-task-id "+fileTaskID+" --target-polycount 300000" ||
		field(e, "result.saved_json.path") != saved {
		t.Errorf("exit %d\n%s", r.code, r.stdout)
	}
	if got := a.requests(); len(got) != 1 || got[0] != "GET /openapi/v2/tasks/"+fileTaskID {
		t.Errorf("requests %v, want exactly one GET", got)
	}
	b, err := os.ReadFile(saved)
	if err != nil || !strings.HasPrefix(string(b), "{\n  \"id\": ") || !strings.HasSuffix(string(b), "\n") {
		t.Errorf("saved %q, %v", b, err)
	}

	// Never over an existing file, never outside --workspace.
	r = runEnv(t, env, "inspect", "faces", "--task-id", fileTaskID, "--max-faces", "300000", "--save-json", saved, "--format", "json")
	if e := decodeEnvelope(t, r.stdout); r.code != 11 || field(e, "error.code") != "local_io" {
		t.Errorf("existing file: exit %d\n%s", r.code, r.stdout)
	}
	outside := filepath.Join(t.TempDir(), "task.json")
	r = runEnv(t, env, "inspect", "faces", "--task-id", fileTaskID, "--max-faces", "300000", "--save-json", outside, "--workspace", ws, "--format", "json")
	if r.code == 0 || r.code == 12 {
		t.Errorf("outside the workspace: exit %d\n%s", r.code, r.stdout)
	}
	if _, err := os.Stat(outside); !os.IsNotExist(err) {
		t.Errorf("a file was written outside the workspace: %v", err)
	}

	// A task without a count: unknown, with a hint to measure.
	task = `{"id":"` + fileTaskID + `","status":"SUCCEEDED"}`
	r = runEnv(t, env, "inspect", "faces", "--task-id", fileTaskID, "--max-faces", "40000", "--format", "json")
	e = decodeEnvelope(t, r.stdout)
	if r.code != 13 || field(e, "error.code") != "check_unknown" || field(e, "result.reason") != "face_count missing" ||
		!strings.Contains(field(e, "error.hint").(string), "meshy inspect faces --model <file.glb> --max-faces 40000") {
		t.Errorf("unknown: exit %d\n%s", r.code, r.stdout)
	}

	// API v2 reports the count under output. A triangle mesh is judged as it
	// is, and the result says what the count counts.
	task = `{"id":"` + fileTaskID + `","type":"image-to-3d","status":"SUCCEEDED","input":{"topology":"triangle"},"output":{"face_count":7999}}`
	r = runEnv(t, env, "inspect", "faces", "--task-id", fileTaskID, "--max-faces", "8000", "--format", "json")
	e = decodeEnvelope(t, r.stdout)
	if r.code != 0 || field(e, "result.verdict") != "pass" || field(e, "result.face_count") != 7999.0 ||
		field(e, "result.face_count_unit") != "triangles" {
		t.Errorf("output count: exit %d\n%s", r.code, r.stdout)
	}

	// A count that may be of quads, within the limit only as quads: unknown,
	// with the count kept and a hint to count the triangles.
	task = `{"id":"` + fileTaskID + `","status":"SUCCEEDED","output":{"face_count":7999}}`
	r = runEnv(t, env, "inspect", "faces", "--task-id", fileTaskID, "--max-faces", "8000", "--format", "json")
	e = decodeEnvelope(t, r.stdout)
	if r.code != 13 || field(e, "result.verdict") != "unknown" || field(e, "result.face_count") != 7999.0 ||
		field(e, "result.face_count_unit") != "quads_or_triangles" ||
		!strings.HasPrefix(field(e, "error.hint").(string), "the task's face_count may count quads; ") {
		t.Errorf("quads: exit %d\n%s", r.code, r.stdout)
	}
	r = runEnv(t, env, "inspect", "faces", "--task-id", fileTaskID, "--max-faces", "16000", "--format", "json")
	if e := decodeEnvelope(t, r.stdout); r.code != 0 || field(e, "result.verdict") != "pass" {
		t.Errorf("quads within the limit: exit %d\n%s", r.code, r.stdout)
	}

	// Over the limit: remesh refuses some of these tasks by id (Meshy T3
	// Preview's), so the suggestion goes through the downloaded file.
	r = runEnv(t, env, "inspect", "faces", "--task-id", fileTaskID, "--max-faces", "5000", "--format", "json")
	e = decodeEnvelope(t, r.stdout)
	if r.code != 12 || field(e, "result.verdict") != "fail" ||
		!strings.Contains(compact(t, r.stdout), `"command":null,"executed":false`) || // null, not left out
		!strings.Contains(field(e, "result.suggestion.description").(string), "meshy download "+fileTaskID+" -o "+fileTaskID+".glb") ||
		!strings.HasSuffix(field(e, "result.suggestion.description").(string),
			"; then: meshy remesh create --model-url "+fileTaskID+".glb --target-polycount 5000") {
		t.Errorf("output count over the limit: exit %d\n%s", r.code, r.stdout)
	}

	for _, body := range []string{`not json`, `[1,2]`} {
		task = body
		r = runEnv(t, env, "inspect", "faces", "--task-id", fileTaskID, "--max-faces", "40000", "--format", "json")
		if e := decodeEnvelope(t, r.stdout); r.code != 1 || field(e, "error.code") != "protocol" {
			t.Errorf("%s: exit %d\n%s", body, r.code, r.stdout)
		}
	}
	r = runEnv(t, env, "inspect", "faces", "--task-id", " ", "--max-faces", "40000", "--format", "json")
	if r.code != 2 {
		t.Errorf("empty id: exit %d\n%s", r.code, r.stdout)
	}
}

func TestInspectFacesTaskIDNotFound(t *testing.T) {
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"message":"Task not found"}`)
	})
	r := runEnv(t, a.env(t), "inspect", "faces", "--task-id", "nope", "--max-faces", "10", "--format", "json")
	if e := decodeEnvelope(t, r.stdout); r.code != 5 || field(e, "error.code") != "not_found" {
		t.Errorf("exit %d\n%s", r.code, r.stdout)
	}
}

func jsonOf(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func compact(t *testing.T, s string) string {
	t.Helper()
	var b strings.Builder
	dec := json.NewDecoder(strings.NewReader(s))
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, s)
	}
	out, _ := json.Marshal(raw)
	b.Write(out)
	return b.String()
}

func decodeEnvelope(t *testing.T, s string) map[string]any {
	t.Helper()
	var env map[string]any
	if err := json.Unmarshal([]byte(s), &env); err != nil {
		t.Fatalf("not one JSON envelope: %v\n%s", err, s)
	}
	return env
}
