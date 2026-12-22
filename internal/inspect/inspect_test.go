package inspect

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// glb is a binary glTF holding js as its JSON chunk.
func glb(js string) []byte {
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

func write(t *testing.T, name string, b []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func decode(t *testing.T, js string) any {
	t.Helper()
	v, ok := ParseJSON([]byte(js))
	if !ok {
		t.Fatalf("not JSON: %s", js)
	}
	return v
}

func TestJudgeCount(t *testing.T) {
	long := strings.Repeat("x", 41)
	cases := []struct {
		json    string // the value; "" for an absent key
		verdict string
		reason  string
		count   string
	}{
		{"", Unknown, "face_count missing", "null"},
		{"null", Unknown, "face_count is null", "null"},
		{`"1234"`, Unknown, `face_count is a string, not a number ("1234" is not parsed)`, "null"},
		{`"` + long + `"`, Unknown, `face_count is a string, not a number ("` + long[:40] + `…" is not parsed)`, "null"},
		{`"a<b&c\u2028"`, Unknown, "face_count is a string, not a number (\"a<b&c\u2028\" is not parsed)", "null"},
		{"true", Unknown, "face_count is not a number (got boolean)", "null"},
		{"[1]", Unknown, "face_count is not a number (got array)", "null"},
		{`{"n":1}`, Unknown, "face_count is not a number (got object)", "null"},
		{"1e400", Unknown, "face_count is not a finite number (got Infinity)", "null"},
		{"-1e400", Unknown, "face_count is not a finite number (got -Infinity)", "null"},
		{"1.5", Unknown, "face_count is not a non-negative integer (got 1.5)", "null"},
		{"-3", Unknown, "face_count is not a non-negative integer (got -3)", "null"},
		{"1e-7", Unknown, "face_count is not a non-negative integer (got 1e-7)", "null"},
		{"-0", Pass, "", "0"},
		{"0", Pass, "", "0"},
		{"100", Pass, "", "100"},
		{"100.0", Pass, "", "100"},
		{"101", Fail, "face_count 101 exceeds the limit 100 by 1", "101"},
		{"1e21", Fail, "face_count 1e+21 exceeds the limit 100 by 1e+21", "1e+21"},
	}
	for _, c := range cases {
		v := Value{}
		if c.json != "" {
			v = Value{Present: true, V: decode(t, c.json)}
		}
		got := JudgeCount(v, 100)
		reason := ""
		if got.Reason != nil {
			reason = *got.Reason
		}
		count, _ := json.Marshal(got.FaceCount)
		if got.Verdict != c.verdict || reason != c.reason || string(count) != c.count || got.Limit != 100 || got.Comparison != "lte" {
			t.Errorf("%s: got %s %q count %s; want %s %q count %s", c.json, got.Verdict, reason, count, c.verdict, c.reason, c.count)
		}
		if (got.Verdict == Pass) != (got.Reason == nil) {
			t.Errorf("%s: a pass has no reason and only a pass", c.json)
		}
	}
}

func TestJudgeTaskStillRunning(t *testing.T) {
	cases := []struct {
		task   string
		reason string
	}{
		{`{"id":"a","status":"IN_PROGRESS"}`, "task is IN_PROGRESS; no face count yet"},
		{`{"id":"a","status":"PENDING","face_count":null}`, "task is PENDING; no face count yet"},
		{`{"id":"a","status":"SUCCEEDED"}`, "face_count missing"},
		{`{"id":"a","status":"IN_PROGRESS","face_count":"9"}`, `face_count is a string, not a number ("9" is not parsed)`},
		{`{"id":"a","status":7}`, "face_count missing"},
	}
	for _, c := range cases {
		got := JudgeTask(decode(t, c.task).(map[string]any), 10)
		if got.Verdict != Unknown || *got.Reason != c.reason {
			t.Errorf("%s: got %s %q, want unknown %q", c.task, got.Verdict, *got.Reason, c.reason)
		}
	}
}

func TestJudgeTaskOutputCount(t *testing.T) {
	const tri = `"type":"image-to-3d","input":{"topology":"triangle"},`
	cases := []struct {
		task    string
		verdict string
		reason  string
		count   string
		unit    string
	}{
		// API v2 reports the count under output; a triangle mesh is judged as it is.
		{`{"status":"SUCCEEDED",` + tri + `"output":{"face_count":100}}`, Pass, "", "100", UnitTriangles},
		{`{"status":"SUCCEEDED",` + tri + `"output":{"face_count":101}}`, Fail, "face_count 101 exceeds the limit 100 by 1", "101", UnitTriangles},
		{`{"status":"SUCCEEDED","type":"multi-image-to-3d","input":{"topology":"triangle"},"output":{"face_count":100}}`, Pass, "", "100", UnitTriangles},
		{`{"status":"SUCCEEDED","type":"text-to-3d","input":{"topology":"triangle"},"output":{"face_count":100}}`, Pass, "", "100", UnitTriangles},
		{`{"status":"SUCCEEDED","type":"text-to-3d-preview","input":{"topology":"triangle"},"output":{"face_count":100}}`, Pass, "", "100", UnitTriangles},
		// A refine keeps its preview's mesh, which may be quads whatever its
		// own request says; a task that does not say its type is no surer.
		{`{"status":"SUCCEEDED","type":"text-to-3d-refine","input":{"mode":"refine","topology":"triangle"},"output":{"face_count":100}}`, Unknown,
			"face_count 100 may count quads (the task does not say its mesh is triangles): 100 to 200 triangles against the limit 100", "100", UnitQuadsOrTriangles},
		{`{"status":"SUCCEEDED","input":{"topology":"triangle"},"output":{"face_count":100}}`, Unknown,
			"face_count 100 may count quads (the task does not say its mesh is triangles): 100 to 200 triangles against the limit 100", "100", UnitQuadsOrTriangles},
		// Without "triangle" in the request the count may be of quads: n to 2n triangles.
		{`{"status":"SUCCEEDED","output":{"face_count":50}}`, Pass, "", "50", UnitQuadsOrTriangles},
		{`{"status":"SUCCEEDED","input":{"topology":"quad"},"output":{"face_count":50}}`, Pass, "", "50", UnitQuadsOrTriangles},
		{`{"status":"SUCCEEDED","input":{"topology":"quad"},"output":{"face_count":51}}`, Unknown,
			"face_count 51 may count quads (the task does not say its mesh is triangles): 51 to 102 triangles against the limit 100", "51", UnitQuadsOrTriangles},
		{`{"status":"SUCCEEDED","input":null,"output":{"face_count":100}}`, Unknown,
			"face_count 100 may count quads (the task does not say its mesh is triangles): 100 to 200 triangles against the limit 100", "100", UnitQuadsOrTriangles},
		{`{"status":"SUCCEEDED","type":"image-to-3d","input":{"topology":"TRIANGLE"},"output":{"face_count":101}}`, Fail, "face_count 101 exceeds the limit 100 by 1", "101", UnitQuadsOrTriangles},
		// A missing or malformed count is still unknown, never 0, with no unit.
		{`{"status":"SUCCEEDED","output":{}}`, Unknown, "face_count missing", "null", ""},
		{`{"status":"SUCCEEDED","output":null}`, Unknown, "face_count missing", "null", ""},
		{`{"status":"SUCCEEDED","output":{"face_count":null}}`, Unknown, "face_count is null", "null", ""},
		{`{"status":"SUCCEEDED",` + tri + `"output":{"face_count":"100"}}`, Unknown, `face_count is a string, not a number ("100" is not parsed)`, "null", ""},
		{`{"status":"IN_PROGRESS","output":null}`, Unknown, "task is IN_PROGRESS; no face count yet", "null", ""},
		{`{"status":"IN_PROGRESS","output":{"face_count":null}}`, Unknown, "task is IN_PROGRESS; no face count yet", "null", ""},
		// The low-poly model's count is not the model's.
		{`{"status":"SUCCEEDED","output":{"low_poly":{"face_count":10}}}`, Unknown, "face_count missing", "null", ""},
		// A top-level count is judged as before, ahead of output.
		{`{"status":"SUCCEEDED","face_count":100,"output":{"face_count":101}}`, Pass, "", "100", ""},
		{`{"status":"SUCCEEDED","face_count":null,"output":{"face_count":1}}`, Unknown, "face_count is null", "null", ""},
	}
	for _, c := range cases {
		got := JudgeTask(decode(t, c.task).(map[string]any), 100)
		reason := ""
		if got.Reason != nil {
			reason = *got.Reason
		}
		count, _ := json.Marshal(got.FaceCount)
		if got.Verdict != c.verdict || reason != c.reason || string(count) != c.count || got.FaceCountUnit != c.unit {
			t.Errorf("%s:\ngot  %s %q count %s unit %q\nwant %s %q count %s unit %q",
				c.task, got.Verdict, reason, count, got.FaceCountUnit, c.verdict, c.reason, c.count, c.unit)
		}
	}
}

func TestParseMaxFaces(t *testing.T) {
	for raw, want := range map[string]int64{"1": 1, "300000": 300000, " 40000 ": 40000, "\uFEFF7\n": 7, "007": 7, "9007199254740991": MaxSafeInteger} {
		if got, ok := ParseMaxFaces(raw); !ok || got != want {
			t.Errorf("%q: got %d %v, want %d", raw, got, ok, want)
		}
	}
	for _, raw := range []string{"", " ", "0", "-1", "+1", "3.5", "1e3", "abc", "0x10", "9007199254740992", "99999999999999999999999", "１２"} {
		if got, ok := ParseMaxFaces(raw); ok {
			t.Errorf("%q: accepted as %d", raw, got)
		}
	}
}

func TestDownloadRemeshSuggestion(t *testing.T) {
	for _, c := range []struct {
		task  string
		limit int64
		steps string
	}{
		{"0193ab-cd", 5000, "meshy download 0193ab-cd -o 0193ab-cd.glb (for a task without a GLB, make one instead, also billable: meshy convert create --input-task-id 0193ab-cd --target-formats glb --wait -o 0193ab-cd.glb); then: meshy remesh create --model-url 0193ab-cd.glb --target-polycount 5000"},
		{"0193ab-cd", 400000, "meshy download 0193ab-cd -o 0193ab-cd.glb (for a task without a GLB, make one instead, also billable: meshy convert create --input-task-id 0193ab-cd --target-formats glb --wait -o 0193ab-cd.glb); then: meshy remesh create --model-url 0193ab-cd.glb --target-polycount 300000"},
		{"a;rm", 50, "meshy download <task-id> -o <task-id>.glb (for a task without a GLB, make one instead, also billable: meshy convert create --input-task-id <task-id> --target-formats glb --wait -o <task-id>.glb); then: meshy remesh create --model-url <task-id>.glb --target-polycount 100"},
		{"../a", 50, "meshy download <task-id> -o <task-id>.glb (for a task without a GLB, make one instead, also billable: meshy convert create --input-task-id <task-id> --target-formats glb --wait -o <task-id>.glb); then: meshy remesh create --model-url <task-id>.glb --target-polycount 100"},
		{"a:b", 50, "meshy download <task-id> -o <task-id>.glb (for a task without a GLB, make one instead, also billable: meshy convert create --input-task-id <task-id> --target-formats glb --wait -o <task-id>.glb); then: meshy remesh create --model-url <task-id>.glb --target-polycount 100"},
		{"", 5000, "meshy download <task-id> -o <task-id>.glb (for a task without a GLB, make one instead, also billable: meshy convert create --input-task-id <task-id> --target-formats glb --wait -o <task-id>.glb); then: meshy remesh create --model-url <task-id>.glb --target-polycount 5000"},
	} {
		s := DownloadRemeshSuggestion(c.task, c.limit)
		if s.Executed || s.Command != nil || !strings.HasSuffix(s.Description, ": "+c.steps) {
			t.Errorf("%v: executed %v, command %v, description %q", c, s.Executed, s.Command, s.Description)
		}
	}
}

func TestRemeshSuggestion(t *testing.T) {
	cases := []struct {
		model   string
		isModel bool
		task    string
		limit   int64
		command string
		descEnd string
	}{
		{"out/car.glb", true, "", 50, "meshy remesh create --model-url out/car.glb --target-polycount 100", ""},
		{"", false, "0193ab-cd", 400000, "meshy remesh create --input-task-id 0193ab-cd --target-polycount 300000", ""},
		{"my car.glb", true, "", 5000, "", "the path contains characters that are not safe to echo into a command; run: meshy remesh create --model-url <file-or-url> --target-polycount 5000"},
		{"", false, "", 5000, "", "the source task id is unknown; run: meshy remesh create --model-url <file-or-url> --target-polycount 5000"},
		{"", false, "a;rm", 5000, "", "the task id contains characters"},
	}
	for _, c := range cases {
		s := RemeshSuggestion(c.model, c.isModel, c.task, c.limit)
		if s.Executed {
			t.Errorf("%v: a suggestion is never executed", c)
		}
		if c.command != "" {
			if s.Command == nil || *s.Command != c.command || !strings.HasSuffix(s.Description, c.command) {
				t.Errorf("%v: command %v, description %q", c, s.Command, s.Description)
			}
			continue
		}
		if s.Command != nil || !strings.Contains(s.Description, c.descEnd) {
			t.Errorf("%v: command %v, description %q", c, s.Command, s.Description)
		}
	}
}

func TestCountModelFaces(t *testing.T) {
	const two = `"accessors":[{"count":36},{"count":24}],"meshes":[{"primitives":[{"indices":0,"attributes":{"POSITION":1}}]}]`
	cases := []struct {
		name      string
		json      string
		triangles float64
		instances int
	}{
		{"indices", `{"scene":0,"scenes":[{"nodes":[0]}],"nodes":[{"mesh":0}],` + two + `}`, 12, 1},
		{"instanced twice", `{"scenes":[{"nodes":[0,1]}],"nodes":[{"mesh":0},{"mesh":0}],` + two + `}`, 24, 2},
		{"children", `{"scenes":[{"nodes":[0]}],"nodes":[{"children":[1,2]},{"mesh":0},{"children":[3]},{"mesh":0}],` + two + `}`, 24, 2},
		{"position when no indices", `{"scenes":[{"nodes":[0]}],"nodes":[{"mesh":0}],"accessors":[{"count":9}],"meshes":[{"primitives":[{"indices":null,"attributes":{"POSITION":0}}]}]}`, 3, 1},
		{"modes", `{"scenes":[{"nodes":[0]}],"nodes":[{"mesh":0}],"accessors":[{"count":10},{"count":1}],"meshes":[{"primitives":[` +
			`{"indices":0,"mode":0},{"indices":0,"mode":1},{"indices":0,"mode":2},{"indices":0,"mode":3},` +
			`{"indices":0,"mode":4},{"indices":0,"mode":5},{"indices":0,"mode":6},{"indices":1,"mode":5}]}]}`, 3 + 8 + 8, 1},
		{"no scene", `{"meshes":[{"primitives":[{"indices":0}]},{"primitives":[]}],"accessors":[{"count":6}]}`, 2, 2},
		{"scene out of range", `{"scene":3,"scenes":[{"nodes":[]}],"meshes":[{"primitives":[{"indices":0}]}],"accessors":[{"count":6}]}`, 2, 1},
		{"null scene", `{"scenes":[null],"meshes":[{"primitives":[{"indices":0}]}],"accessors":[{"count":6}]}`, 2, 1},
		{"empty scene", `{"scenes":[{}],"nodes":"never read","meshes":[{"primitives":[{"indices":0}]}],"accessors":[{"count":6}]}`, 0, 0},
		{"fractional count", `{"meshes":[{"primitives":[{"indices":0,"mode":5}]}],"accessors":[{"count":3.5}]}`, 1.5, 1},
		{"empty", `{}`, 0, 0},
	}
	for _, c := range cases {
		for _, file := range []struct {
			name string
			b    []byte
		}{{"m.glb", glb(c.json)}, {"m.gltf", []byte(c.json)}} {
			got, err := CountModelFaces(write(t, file.name, file.b), MaxModelJSON)
			if err != nil {
				t.Errorf("%s %s: %v", c.name, file.name, err)
				continue
			}
			wantFormat := strings.TrimPrefix(filepath.Ext(file.name), ".")
			if got.Triangles != c.triangles || got.MeshInstances != c.instances || got.Format != wantFormat || !filepath.IsAbs(got.Path) {
				t.Errorf("%s %s: got %+v, want %v triangles in %d instances", c.name, file.name, got, c.triangles, c.instances)
			}
		}
	}
}

func TestCountModelFacesRefuses(t *testing.T) {
	cases := []struct {
		name    string
		file    []byte
		message string
	}{
		{"cycle", glb(`{"scenes":[{"nodes":[0]}],"nodes":[{"children":[0]}]}`), "is malformed (node 0 is reached twice)"},
		{"missing node", glb(`{"scenes":[{"nodes":[4]}],"nodes":[]}`), "is malformed (scene references node 4, which does not exist)"},
		{"fractional node", glb(`{"scenes":[{"nodes":[0.5]}],"nodes":[{}]}`), "is malformed (scene references node 0.5, which does not exist)"},
		{"missing mesh", glb(`{"scenes":[{"nodes":[0]}],"nodes":[{"mesh":2}],"meshes":[]}`), "is malformed (node references mesh 2, which does not exist)"},
		{"null mesh", glb(`{"scenes":[{"nodes":[0]}],"nodes":[{"mesh":null}],"meshes":[]}`), "is malformed (node references mesh null, which does not exist)"},
		{"no accessor", glb(`{"meshes":[{"primitives":[{"attributes":{}}]}]}`), "is malformed (mesh 0 has a primitive without a counted accessor)"},
		{"uncounted accessor", glb(`{"meshes":[{"primitives":[{"indices":0}]}],"accessors":[{"count":"3"}]}`), "without a counted accessor"},
		{"string index", glb(`{"scenes":[{"nodes":["0"]}],"nodes":[{}]}`), "is malformed (a node reference is not a number)"},
		{"object nodes", glb(`{"scenes":[{"nodes":{"0":0}}]}`), "is malformed (the scene's nodes is not an array)"},
		{"null nodes", glb(`{"scenes":[{"nodes":null}]}`), "is malformed (the scene's nodes is not an array)"},
		{"null children", glb(`{"scenes":[{"nodes":[0]}],"nodes":[{"children":null}]}`), "is malformed (a node's children is not an array)"},
		{"null primitives", glb(`{"scenes":[{"nodes":[0]}],"nodes":[{"mesh":0}],"meshes":[{"primitives":null}]}`), "is malformed (a mesh's primitives is not an array)"},
		{"null meshes", glb(`{"meshes":null}`), "is malformed (the glTF JSON's meshes is not an array)"},
		{"string mode", glb(`{"meshes":[{"primitives":[{"indices":0,"mode":"4"}]}],"accessors":[{"count":3}]}`), "mode is not a number"},
		{"root not an object", glb(`[1]`), "is malformed (the glTF JSON is not an object)"},
		{"glTF 1", append([]byte("glTF\x01\x00\x00\x00"), make([]byte, 12)...), "is not a glTF 2.0 binary (bad header or first chunk)"},
		{"short header", []byte("glTF\x02\x00"), "is not a glTF 2.0 binary"},
		{"truncated", glb(`{"meshes":[]}`)[:24], "is truncated (JSON chunk)"},
		{"not JSON", []byte("v 0 0 0\n"), "is not a .glb or .gltf model"},
		{"byte order mark", append([]byte("\xef\xbb\xbf"), `{}`...), "is not a .glb or .gltf model"},
		{"two documents", []byte(`{} {}`), "is not a .glb or .gltf model"},
	}
	for _, c := range cases {
		_, err := CountModelFaces(write(t, "m.glb", c.file), MaxModelJSON)
		var e *output.Error
		if !errors.As(err, &e) || e.Code != output.CodeUsage || !strings.Contains(e.Message, c.message) || !strings.HasPrefix(e.Message, "--model: ") {
			t.Errorf("%s: got %v, want a usage error containing %q", c.name, err, c.message)
		}
	}
	dir := t.TempDir()
	if _, err := CountModelFaces(dir, MaxModelJSON); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("directory: %v", err)
	}
	if _, err := CountModelFaces(filepath.Join(dir, "none.glb"), MaxModelJSON); err == nil || !strings.Contains(err.Error(), "(ENOENT)") {
		t.Errorf("missing: %v", err)
	}
	big := write(t, "big.gltf", []byte(`{"meshes":[]}`+strings.Repeat(" ", 100)))
	if _, err := CountModelFaces(big, 64); err == nil || !strings.Contains(err.Error(), "above the 64-byte limit for a .gltf") {
		t.Errorf("large .gltf: %v", err)
	}
	if _, err := CountModelFaces(write(t, "big.glb", glb(`{"meshes":[]}`+strings.Repeat(" ", 100))), 64); err == nil || !strings.Contains(err.Error(), "-byte JSON chunk, above the 64-byte limit") {
		t.Errorf("large .glb chunk: %v", err)
	}
}

func TestExtractTask(t *testing.T) {
	cases := []struct {
		json  string
		shape string
		id    string
	}{
		{`{"id":"t1","status":"SUCCEEDED"}`, ShapeAPI, "t1"},
		{`{"task":{"id":"t2"},"saved_files":[]}`, ShapeMeta, "t2"},
		{`{"result":{"task":{"task_id":"t3","raw":{"id":"t3raw","status":"SUCCEEDED"}}}}`, ShapeV1Envelope, "t3raw"},
		{`{"result":{"task":{"task_id":"t4","status":"SUCCEEDED"}}}`, ShapeV1Result, "t4"},
		{`{"schema_version":"meshy.cli/v2","result":{"task":{"id":"t5","status":"SUCCEEDED"}}}`, ShapeV2Envelope, "t5"},
		{`{"id":"t6"}`, "", ""},
		{`{"task":{"task_id":"t7"}}`, "", ""},
		{`[{"id":"t8","status":"SUCCEEDED"}]`, "", ""},
		{`"t9"`, "", ""},
	}
	for _, c := range cases {
		task, shape, ok := ExtractTask(decode(t, c.json))
		if shape != c.shape || ok != (c.shape != "") {
			t.Errorf("%s: shape %q %v, want %q", c.json, shape, ok, c.shape)
			continue
		}
		if ok && task["id"] != c.id {
			t.Errorf("%s: id %v, want %s", c.json, task["id"], c.id)
		}
	}
}

func TestReadTaskJSON(t *testing.T) {
	p := write(t, "task.json", []byte(`{"id":"t1","status":"SUCCEEDED","face_count":5}`))
	got, err := ReadTaskJSON(p, MaxTaskJSON)
	if err != nil || got.Shape != ShapeAPI || got.Path != p || got.Task["id"] != "t1" {
		t.Fatalf("got %+v, %v", got, err)
	}
	if _, err := ReadTaskJSON(p, 10); err == nil || !strings.Contains(err.Error(), "exceeds 10 bytes (task JSON limit)") {
		t.Errorf("limit: %v", err)
	}
	for name, body := range map[string]string{"bad.json": "{", "none.json": `{"a":1}`} {
		if _, err := ReadTaskJSON(write(t, name, []byte(body)), MaxTaskJSON); err == nil || !strings.HasPrefix(err.Error(), "--task-json: ") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
