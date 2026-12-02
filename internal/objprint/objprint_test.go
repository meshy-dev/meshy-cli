package objprint

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// tree writes files (slash-separated paths relative to dir) and returns dir.
func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func errCode(t *testing.T, err error) output.Code {
	t.Helper()
	if err == nil {
		t.Fatal("no error")
	}
	e, ok := errors.AsType[*output.Error](err)
	if !ok {
		t.Fatalf("not an *output.Error: %v", err)
	}
	return e.Code
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("cannot create a symbolic link here: %v", err)
		}
		t.Fatal(err)
	}
}

// entries lists every file and directory below dir, slash-separated.
func entries(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || p == dir {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		out = append(out, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

func TestPrepareTransform(t *testing.T) {
	// A box 4 wide (x), 2 tall (y) and 6 deep (z), Y up. Rotated, Z spans
	// y = 0..2, so a 100 mm target gives scale 50.
	dir := tree(t, map[string]string{"box.obj": "# box\r\n" +
		"o Box\r\n" +
		"v 1 0 -1 0.5 0.25 0.75\r\n" +
		"v 5 2 5\r\n" +
		"vt 0.5 0.5\r\n" +
		"vn 0.1 -0.2 +0.3 extra\r\n" +
		"vn 1 2 -0\r\n" +
		"f 1/1/1 2/1/2\r\n" +
		"\r\n" +
		"  \t\r\n" +
		"s off"})
	r, err := Prepare(filepath.Join(dir, "box.obj"), Options{HeightMM: 100})
	if err != nil {
		t.Fatal(err)
	}
	want := "# box\r\n" +
		"o Box\r\n" +
		// (1, 0, -1) rotates to (1, 1, 0): 50·(1, 1, 0) + (-150, 100, 0).
		"v -100 150 0 0.5 0.25 0.75\r\n" +
		"v 100 -150 100\r\n" +
		"vt 0.5 0.5\r\n" +
		"vn 0.1 -0.3 -0.2 extra\r\n" +
		"vn 1 0 2\r\n" +
		"f 1/1/1 2/1/2\r\n" +
		"\r\n" +
		"  \t\r\n" +
		"s off"
	if got := read(t, r.Output); got != want {
		t.Errorf("output:\n%q\nwant\n%q", got, want)
	}
	if r.Output != filepath.Join(dir, "box.print.obj") || r.Input != filepath.Join(dir, "box.obj") {
		t.Errorf("paths: %s → %s", r.Input, r.Output)
	}
	b, err := output.Marshal(r, output.NDJSON)
	if err != nil {
		t.Fatal(err)
	}
	wantJSON := `{"input":` + quote(r.Input) + `,"output":` + quote(r.Output) + `,"height_mm":100,"scale":50,` +
		`"rotation":"(x,y,z)->(x,-z,y)","translation":[-150,100,0],` +
		`"before_bbox":{"min":[1,0,-1],"max":[5,2,5]},"after_bbox":{"min":[-100,-150,0],"max":[100,150,100]},` +
		`"counts":{"vertices":2,"normals":2,"uvs":1,"faces":1,"lines_total":11},` +
		`"material":{"mtllib":[],"copied":[],"missing":[]},"in_place":false,"warnings":[]}`
	if string(b) != wantJSON+"\n" {
		t.Errorf("result:\n%s\nwant\n%s", b, wantJSON)
	}
}

func quote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestPrepareReadsAsJavaScriptDoes(t *testing.T) {
	// A BOM before the first vertex is whitespace; U+0085 is not, so that
	// line is no vertex and is copied as it is. Invalid UTF-8 comes back
	// as U+FFFD, one per maximal ill-formed subsequence.
	dir := tree(t, map[string]string{"m.obj": "\ufeffv 0 0 0\n" +
		"v\u00851 2 3\n" +
		"v\u00a01\t1  1\n" +
		"# caf\xe9 \xe2\x82!\n" +
		"v 0 1 0"})
	r, err := Prepare(filepath.Join(dir, "m.obj"), Options{HeightMM: 1})
	if err != nil {
		t.Fatal(err)
	}
	want := "v -0.5 0.5 0\n" +
		"v\u00851 2 3\n" +
		"v 0.5 -0.5 1\n" +
		"# caf\uFFFD \uFFFD!\n" +
		"v -0.5 0.5 1"
	if got := read(t, r.Output); got != want {
		t.Errorf("output:\n%q\nwant\n%q", got, want)
	}
	if r.Counts.Vertices != 3 || r.Counts.LinesTotal != 5 {
		t.Errorf("counts: %+v", r.Counts)
	}
}

func TestPrepareRefuses(t *testing.T) {
	for _, c := range []struct {
		name    string
		content string
		opts    Options
		code    output.Code
		msg     string
	}{
		{"empty", "", Options{HeightMM: 75}, output.CodeValidation, "input is empty"},
		{"no vertices", "# nothing\nf 1 2 3\n", Options{HeightMM: 75}, output.CodeValidation, "no vertex (v) lines"},
		{"flat", "v 0 1 0\nv 5 1 3\n", Options{HeightMM: 75}, output.CodeValidation, "degenerate model: rotated height is 0"},
		{"short v", "v 1 2\n", Options{HeightMM: 75}, output.CodeValidation, "v line 1 has 2 coordinate(s)"},
		{"bad v", "v 0 0 0\nv 1 abc 3\n", Options{HeightMM: 75}, output.CodeValidation, "'abc' in v line 2"},
		{"infinite v", "v 1e400 0 0\n", Options{HeightMM: 75}, output.CodeValidation, "'1e400' in v line 1"},
		{"bad vn", "v 0 0 0\nv 0 1 0\nvn 1 2\n", Options{HeightMM: 75}, output.CodeValidation, "vn line 3"},
		{"zero height", "v 0 0 0\nv 0 1 0\n", Options{}, output.CodeValidation, "--height-mm must be"},
		{"negative height", "v 0 0 0\nv 0 1 0\n", Options{HeightMM: -1}, output.CodeValidation, "(got -1)"},
		{"too large", "v 0 0 0\nv 0 1 0\n", Options{HeightMM: 75, MaxBytes: 10}, output.CodeLocalIO, "above the 10-byte limit"},
		{"both outputs", "v 0 0 0\nv 0 1 0\n", Options{HeightMM: 75, InPlace: true, Output: "x.obj"}, output.CodeUsage, "mutually exclusive"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := tree(t, map[string]string{"m.obj": c.content})
			_, err := Prepare(filepath.Join(dir, "m.obj"), c.opts)
			if code := errCode(t, err); code != c.code || !strings.Contains(err.Error(), c.msg) {
				t.Errorf("err = %s %v, want %s containing %q", code, err, c.code, c.msg)
			}
			if got := entries(t, dir); !reflect.DeepEqual(got, []string{"m.obj"}) {
				t.Errorf("files left: %v", got)
			}
		})
	}
	t.Run("missing", func(t *testing.T) {
		_, err := Prepare(filepath.Join(t.TempDir(), "nope.obj"), Options{HeightMM: 75})
		if code := errCode(t, err); code != output.CodeNotFound {
			t.Errorf("code = %s", code)
		}
	})
	t.Run("directory", func(t *testing.T) {
		_, err := Prepare(t.TempDir(), Options{HeightMM: 75})
		if code := errCode(t, err); code != output.CodeValidation {
			t.Errorf("code = %s", code)
		}
	})
}

func TestPrepareNeverOverwrites(t *testing.T) {
	dir := tree(t, map[string]string{"m.obj": "v 0 0 0\nv 0 1 0\n", "m.print.obj": "keep"})
	_, err := Prepare(filepath.Join(dir, "m.obj"), Options{HeightMM: 75})
	e, _ := errors.AsType[*output.Error](err)
	if e == nil || e.Code != output.CodeLocalIO || e.Recovery == nil || e.Recovery.Action != "choose_path" {
		t.Fatalf("err = %#v", err)
	}
	if read(t, filepath.Join(dir, "m.print.obj")) != "keep" {
		t.Error("the existing file changed")
	}
	if got := entries(t, dir); !reflect.DeepEqual(got, []string{"m.obj", "m.print.obj"}) {
		t.Errorf("files: %v", got)
	}
}

func TestPrepareOutputIntoDirectory(t *testing.T) {
	dir := tree(t, map[string]string{"in/.obj": "v 0 0 0\nv 0 1 0\n", "out/keep": ""})
	r, err := Prepare(filepath.Join(dir, "in", ".obj"), Options{HeightMM: 75, Output: filepath.Join(dir, "out")})
	if err != nil {
		t.Fatal(err)
	}
	// Node's extname finds no extension in ".obj".
	if want := filepath.Join(dir, "out", ".obj.print.obj"); r.Output != want {
		t.Errorf("output = %s, want %s", r.Output, want)
	}
}

func TestDefaultOutputPath(t *testing.T) {
	for in, want := range map[string]string{
		"a.obj": "a.print.obj", ".obj": ".obj.print.obj", "..obj": "..print.obj", "a.": "a.print.obj",
		"a.b.obj": "a.b.print.obj", "model": "model.print.obj",
	} {
		if got := filepath.Base(DefaultOutputPath(filepath.Join("d", in))); got != want {
			t.Errorf("DefaultOutputPath(%s) = %s, want %s", in, got, want)
		}
	}
}

func TestPrepareInPlace(t *testing.T) {
	dir := tree(t, map[string]string{"m.obj": "v 0 0 0\nv 0 2 0\n"})
	p := filepath.Join(dir, "m.obj")
	if err := os.Chmod(p, 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := Prepare(p, Options{HeightMM: 10, InPlace: true})
	if err != nil {
		t.Fatal(err)
	}
	if r.Output != p || !r.InPlace {
		t.Errorf("output = %s, in_place = %v", r.Output, r.InPlace)
	}
	if got := read(t, p); got != "v 0 0 0\nv 0 0 10\n" {
		t.Errorf("content = %q", got)
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
			t.Errorf("mode = %v, want 0600", fi.Mode().Perm())
		}
	}
	if got := entries(t, dir); !reflect.DeepEqual(got, []string{"m.obj"}) {
		t.Errorf("files: %v", got)
	}

	link := filepath.Join(dir, "link.obj")
	symlink(t, "m.obj", link)
	_, err = Prepare(link, Options{HeightMM: 10, InPlace: true})
	if code := errCode(t, err); code != output.CodeLocalIO || !strings.Contains(err.Error(), "symbolic link") {
		t.Errorf("in place through a link: %v", err)
	}
	if got := read(t, p); got != "v 0 0 0\nv 0 0 10\n" {
		t.Errorf("the link's target changed: %q", got)
	}
}

// model is an OBJ with an MTL that names textures in a subdirectory.
var model = map[string]string{
	"in/model.obj": "mtllib model.mtl\nmtllib model.mtl\nv 0 0 0\nv 1 1 1\nusemtl a\nf 1 2 1\n",
	"in/model.mtl": "\ufeffnewmtl a\r\n" +
		"MAP_KD textures/diffuse.png\r\n" +
		"map_Bump -bm 0.5 textures/normal.png\r\n" +
		"map_Ks textures/spec map.png\r\n" +
		"map_d textures\\alpha.png\r\n" +
		"# map_Ka textures/commented.png\r\n" +
		"map_Kd textures/diffuse.png\r\n",
	"in/textures/diffuse.png":  "d",
	"in/textures/normal.png":   "n",
	"in/textures/spec map.png": "s",
	"in/textures/alpha.png":    "a",
}

func with(base map[string]string, changes map[string]string) map[string]string {
	m := map[string]string{}
	for k, v := range base {
		m[k] = v
	}
	for k, v := range changes {
		if v == "\x00" {
			delete(m, k)
		} else {
			m[k] = v
		}
	}
	return m
}

func TestPrepareCopiesMaterials(t *testing.T) {
	dir := tree(t, model)
	if runtime.GOOS != "windows" {
		if err := os.Chmod(filepath.Join(dir, "in/textures/normal.png"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(dir, "out", "print", "m.obj")
	r, err := Prepare(filepath.Join(dir, "in", "model.obj"), Options{HeightMM: 75, Output: out})
	if err != nil {
		t.Fatal(err)
	}
	p := func(s string) string { return filepath.Join(dir, "out", "print", filepath.FromSlash(s)) }
	wantCopied := []string{p("model.mtl"), p("textures/diffuse.png"), p("textures/normal.png"), p("textures/spec map.png"), p("textures/alpha.png")}
	if !reflect.DeepEqual(r.Material.Copied, wantCopied) || len(r.Material.Missing) != 0 || len(r.Warnings) != 0 {
		t.Errorf("material = %+v, warnings %v", r.Material, r.Warnings)
	}
	if !reflect.DeepEqual(r.Material.Mtllib, []string{"model.mtl"}) {
		t.Errorf("mtllib = %v", r.Material.Mtllib)
	}
	for _, c := range wantCopied {
		rel, _ := filepath.Rel(filepath.Join(dir, "out", "print"), c)
		if read(t, c) != model["in/"+filepath.ToSlash(rel)] {
			t.Errorf("%s differs", c)
		}
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(p("textures/normal.png")); fi.Mode().Perm() != 0o600 {
			t.Errorf("copied mode = %v, want the source's 0600", fi.Mode().Perm())
		}
	}

	// Run again into another file of the same directory: the copies are
	// there with the same bytes, and are left alone.
	r, err = Prepare(filepath.Join(dir, "in", "model.obj"), Options{HeightMM: 75, Output: p("m2.obj")})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Material.Copied) != 0 || len(r.Warnings) != 5 || r.Warnings[0].Code != warnAlreadyThere {
		t.Errorf("second run: %+v %v", r.Material, r.Warnings)
	}

	// A different file in a copy's place is not replaced, and the output is
	// not written.
	if err := os.WriteFile(p("textures/diffuse.png"), []byte("other"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = Prepare(filepath.Join(dir, "in", "model.obj"), Options{HeightMM: 75, Output: p("m3.obj")})
	if code := errCode(t, err); code != output.CodeLocalIO || !strings.Contains(err.Error(), "a different file already exists") {
		t.Errorf("err = %v", err)
	}
	if _, err := os.Lstat(p("m3.obj")); err == nil {
		t.Error("m3.obj was written")
	}
}

func TestPrepareMaterialPlan(t *testing.T) {
	files := with(model, map[string]string{
		"in/model.obj": "mtllib model.mtl other.mtl\nmtllib my model.mtl\nmtllib gone.mtl\nv 0 0 0\nv 0 1 0\n",
		"in/other.mtl": "map_Kd https://example.com/a.png\n" +
			"map_Ka /etc/passwd\n" +
			"map_Ks C:\\x.png\n" +
			"map_Ns ../outside.png\n" +
			"map_d data:image/png;base64,AAAA\n" +
			"bump missing.png\n",
		"in/my model.mtl": "map_Kd textures/diffuse.png\n",
		"outside.png":     "o",
	})
	dir := tree(t, files)

	// Beside the input nothing is copied; every unresolved reference is a
	// warning.
	r, err := Prepare(filepath.Join(dir, "in", "model.obj"), Options{HeightMM: 75})
	if err != nil {
		t.Fatal(err)
	}
	wantMissing := []string{"https://example.com/a.png", "/etc/passwd", "C:\\x.png", "../outside.png", "data:image/png;base64,AAAA", "missing.png", "gone.mtl"}
	if !reflect.DeepEqual(r.Material.Missing, wantMissing) {
		t.Errorf("missing = %q", r.Material.Missing)
	}
	var codes []string
	for _, w := range r.Warnings {
		codes = append(codes, w.Code)
	}
	wantCodes := []string{warnOutside, warnOutside, warnOutside, warnOutside, warnOutside, warnMissing, warnMissing}
	if !reflect.DeepEqual(codes, wantCodes) {
		t.Errorf("warnings = %v", codes)
	}
	if !reflect.DeepEqual(r.Material.Mtllib, []string{"model.mtl other.mtl", "my model.mtl", "gone.mtl"}) {
		t.Errorf("mtllib = %q", r.Material.Mtllib)
	}

	// Elsewhere, a missing dependency refuses the run...
	out := filepath.Join(dir, "out", "m.obj")
	_, err = Prepare(filepath.Join(dir, "in", "model.obj"), Options{HeightMM: 75, Output: out})
	if code := errCode(t, err); code != output.CodeValidation {
		t.Errorf("err = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "out")); err == nil {
		t.Error("out/ was created")
	}
	// ...unless only the geometry is asked for.
	r, err = Prepare(filepath.Join(dir, "in", "model.obj"), Options{HeightMM: 75, Output: out, GeometryOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if last := r.Warnings[len(r.Warnings)-1]; last.Code != warnNotCopied || len(r.Material.Copied) != 0 {
		t.Errorf("geometry only: %v %v", r.Warnings, r.Material.Copied)
	}
	if got := entries(t, filepath.Join(dir, "out")); !reflect.DeepEqual(got, []string{"m.obj"}) {
		t.Errorf("out/: %v", got)
	}
}

func TestPrepareConfinesWritesToRoot(t *testing.T) {
	dir := tree(t, with(model, map[string]string{"ws/keep": "", "elsewhere/keep": ""}))
	input := filepath.Join(dir, "in", "model.obj")
	ws := filepath.Join(dir, "ws")

	_, err := Prepare(input, Options{HeightMM: 75, Output: filepath.Join(dir, "out.obj"), Root: ws})
	if code := errCode(t, err); code != output.CodeLocalIO || !strings.Contains(err.Error(), "output "+filepath.Join(dir, "out.obj")+" resolves outside") {
		t.Errorf("output outside the root: %v", err)
	}

	// A textures/ inside the target that links out of the root: no copy
	// may go through it, and nothing is written at all.
	if err := os.MkdirAll(filepath.Join(ws, "out"), 0o755); err != nil {
		t.Fatal(err)
	}
	symlink(t, filepath.Join("..", "..", "elsewhere"), filepath.Join(ws, "out", "textures"))
	_, err = Prepare(input, Options{HeightMM: 75, Output: filepath.Join(ws, "out", "m.obj"), Root: ws})
	if code := errCode(t, err); code != output.CodeLocalIO || !strings.Contains(err.Error(), "material dependency target for 'textures/diffuse.png'") {
		t.Errorf("copy through a link: %v", err)
	}
	if got := entries(t, filepath.Join(dir, "elsewhere")); !reflect.DeepEqual(got, []string{"keep"}) {
		t.Errorf("elsewhere/: %v", got)
	}
	if got := entries(t, filepath.Join(ws, "out")); !reflect.DeepEqual(got, []string{"textures"}) {
		t.Errorf("ws/out/: %v", got)
	}
}

// Fused, 9.3033·8.435 − 76.6367… rounds once to 1.8379865000000006
// (printed 1.837987); 0.8.8 rounds the product first, to 1.8379864999999995.
func TestPrepareRoundsEachProduct(t *testing.T) {
	dir := tree(t, map[string]string{"m.obj": "v 9.3033 0 0\nv 8.8675 1 0\n"})
	r, err := Prepare(filepath.Join(dir, "m.obj"), Options{HeightMM: 8.435})
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, r.Output); got != "v 1.837986 0 0\nv -1.837986 0 8.435\n" {
		t.Errorf("output = %q", got)
	}
	if r.AfterBbox.Min[0] != -1.8379864999999995 || r.AfterBbox.Max[0] != 1.8379864999999995 {
		t.Errorf("after_bbox x = %v .. %v", r.AfterBbox.Min[0], r.AfterBbox.Max[0])
	}
}
