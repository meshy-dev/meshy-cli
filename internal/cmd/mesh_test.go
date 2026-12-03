package cmd

import (
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// meshCase is one mesh prepare-print run: a directory tree and the
// arguments, run with that directory as the working directory.
type meshCase struct {
	name  string
	files map[string]string // slash-separated path → content
	dirs  []string
	// links are symbolic links (path → target, both slash-separated);
	// where none can be made the case is skipped.
	links map[string]string
	args  []string
}

// meshModel is a Meshy-shaped export: an OBJ with UVs, normals, groups and
// a material, and an MTL whose textures sit in a subdirectory, one of them
// named with a space, one behind options and one with a backslash.
var meshModel = map[string]string{
	"model.obj": "# Meshy export\n" +
		"mtllib model.mtl\n" +
		"o Mesh_0\n" +
		"v 1.000000 2.000000 3.000000\n" +
		"v -1.5 0.25 4e-1\n" +
		"v 0.33333333 -2.75 1.125 0.5 0.25 0.75\n" +
		"v -0.0078125 0.5 0.0390625\n" +
		"vt 0.5 0.5\n" +
		"vt 0.25 0.75\n" +
		"vn 0.000000 1.000000 0.000000\n" +
		"vn -0.57735 0.57735 -0.57735\n" +
		"usemtl Material_0\n" +
		"s off\n" +
		"f 1/1/1 2/2/2 3/1/1\n" +
		"g second\n" +
		"f 1 3 4\n",
	"model.mtl": "newmtl Material_0\n" +
		"Ka 1 1 1\n" +
		"Kd 0.8 0.8 0.8\n" +
		"map_Kd textures/diffuse.png\n" +
		"map_Bump -bm 0.5 textures/normal.png\n" +
		"map_Ks textures/spec map.png\n" +
		"map_d textures\\alpha.png\n",
	"textures/diffuse.png":  "diffuse",
	"textures/normal.png":   "normal",
	"textures/spec map.png": "specular",
	"textures/alpha.png":    "alpha",
}

// under moves every file of m below dir.
func under(dir string, m map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		out[dir+"/"+k] = v
	}
	return out
}

// plus is m with changes applied; a "\x00" value deletes the file.
func plus(m map[string]string, changes map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		out[k] = v
	}
	for k, v := range changes {
		if v == "\x00" {
			delete(out, k)
		} else {
			out[k] = v
		}
	}
	return out
}

func obj(s string) map[string]string { return map[string]string{"m.obj": s} }

const printCube = "v 0 0 0\nv 1 0 0\nv 0 1 0\nv 0 0 1\nv 1 1 1\nf 1 2 3\n"

// randomOBJ writes vertices and normals with coordinates in every spelling
// a number may take, of every magnitude, ties included.
func randomOBJ(seed uint64) string {
	r := rand.New(rand.NewPCG(seed, seed+1))
	num := func() string {
		x := r.NormFloat64() * []float64{1e-3, 0.5, 1, 7, 100, 1e5}[r.IntN(6)]
		switch r.IntN(7) {
		case 0:
			return strconv.FormatFloat(x, 'f', r.IntN(9), 64)
		case 1:
			return strconv.FormatFloat(x, 'e', r.IntN(6), 64)
		case 2:
			return strconv.Itoa(r.IntN(2001) - 1000)
		case 3:
			return strconv.FormatFloat(float64(r.IntN(4001)-2000)/128, 'f', -1, 64)
		case 4:
			return "+" + strconv.FormatFloat(-x, 'f', -1, 64)
		case 5:
			return strings.Replace(strconv.FormatFloat(x, 'f', 4, 64), "0.", ".", 1)
		}
		return strconv.FormatFloat(x, 'g', -1, 64)
	}
	var b strings.Builder
	for i := range 3000 {
		fmt.Fprintf(&b, "v %s %s %s\n", num(), num(), num())
		if i%3 == 0 {
			fmt.Fprintf(&b, "vn %s %s %s\n", num(), num(), num())
		}
	}
	b.WriteString("f 1 2 3")
	return b.String()
}

// chunkedOBJ puts characters, a CRLF and broken UTF-8 across the 256 KiB
// boundaries where 0.8.8 read its chunks.
func chunkedOBJ() string {
	const p = 256 * 1024
	b := []byte("v 0 0 0\nv 1 2 3\n")
	pad := func(to int) {
		b = append(b, '#')
		b = append(b, strings.Repeat("x", to-len(b)-1)...)
		b = append(b, '\n')
	}
	pad(p - 3)
	b = append(b, "# \u00e9 split\n"...)
	pad(2*p - 4)
	b = append(b, "# \U0001F600\n"...)
	pad(3*p - 7)
	b = append(b, "g name\r\n"...)
	pad(4*p - 4)
	b = append(b, "# \xe2\x82A\n"...)
	pad(5*p - 5)
	b = append(b, "# \xf0\x9f\x98\n"...)
	b = append(b, "v 0 5 0\xe2\x82"...)
	return string(b)
}

func meshCases() []meshCase {
	outside := plus(meshModel, map[string]string{
		"model.mtl": "map_Kd ../outside.png\n" +
			"map_Ka https://example.com/a.png\n" +
			"map_Ks /etc/passwd\n" +
			"map_Ns C:\\textures\\x.png\n" +
			"map_d data:image/png;base64,AAAA\n" +
			"disp textures/diffuse.png\n" +
			"bump\n" +
			"# map_Kd commented.png\n" +
			"MAP_KD textures/normal.png\n",
	})
	return []meshCase{
		{name: "beside the input", files: meshModel, args: []string{"model.obj"}},
		{name: "into a new directory", files: meshModel, args: []string{"model.obj", "-o", "print/model.obj", "--height-mm", "120.5"}},
		{name: "into an existing directory", files: meshModel, dirs: []string{"out"}, args: []string{"model.obj", "-o", "out"}},
		{name: "a path ending in a slash", files: meshModel, args: []string{"model.obj", "-o", "out/"}},
		{name: "an empty -o", files: meshModel, args: []string{"model.obj", "-o", ""}},
		{name: "in place", files: meshModel, args: []string{"model.obj", "--in-place", "--height-mm", "10"}},
		{name: "geometry only", files: meshModel, args: []string{"model.obj", "-o", "out/m.obj", "--geometry-only"}},
		{name: "missing texture beside", files: plus(meshModel, map[string]string{"textures/normal.png": "\x00"}), args: []string{"model.obj"}},
		{name: "missing texture elsewhere", files: plus(meshModel, map[string]string{"textures/normal.png": "\x00"}), args: []string{"model.obj", "-o", "out/m.obj"}},
		{name: "missing texture geometry only", files: plus(meshModel, map[string]string{"textures/normal.png": "\x00"}), args: []string{"model.obj", "-o", "out/m.obj", "--geometry-only"}},
		{name: "references that escape", files: plus(outside, map[string]string{"outside.png": "o"}), args: []string{"model.obj"}},
		{name: "references that escape, elsewhere", files: plus(outside, map[string]string{"outside.png": "o"}), args: []string{"model.obj", "-o", "out/m.obj"}},
		{name: "several mtllib", files: plus(meshModel, map[string]string{
			"model.obj":    "mtllib model.mtl other.mtl\nmtllib my model.mtl\nmtllib model.mtl other.mtl\nmtllib gone.mtl\n" + printCube,
			"other.mtl":    "map_Kd textures/diffuse.png\n",
			"my model.mtl": "newmtl x\r\nmap_Kd textures/spec map.png\r\n",
		}), args: []string{"model.obj", "-o", "out/m.obj", "--geometry-only"}},
		{name: "several mtllib copied", files: plus(meshModel, map[string]string{
			"model.obj":    "mtllib model.mtl other.mtl\nmtllib my model.mtl\n" + printCube,
			"other.mtl":    "map_Kd textures/diffuse.png\n",
			"my model.mtl": "\ufeffmap_Kd textures/spec map.png\r\n",
		}), args: []string{"model.obj", "-o", "out/m.obj"}},
		{name: "dependency already there", files: plus(meshModel, map[string]string{"out/textures/diffuse.png": "diffuse"}), args: []string{"model.obj", "-o", "out/m.obj"}},
		{name: "dependency differs", files: plus(meshModel, map[string]string{"out/textures/diffuse.png": "other"}), args: []string{"model.obj", "-o", "out/m.obj"}},
		{name: "existing output", files: plus(meshModel, map[string]string{"model.print.obj": "keep"}), args: []string{"model.obj"}},
		{name: "existing output in a directory", files: plus(meshModel, map[string]string{"out/model.print.obj": "keep"}), args: []string{"model.obj", "-o", "out"}},
		{name: "workspace", files: under("ws", meshModel), args: []string{"ws/model.obj", "-o", "ws/out/m.obj", "--workspace", "ws"}},
		{name: "workspace default output", files: under("ws", meshModel), args: []string{"ws/model.obj", "--workspace", "ws"}},
		{name: "workspace refuses the output", files: under("ws", meshModel), args: []string{"ws/model.obj", "-o", "m.obj", "--workspace", "ws"}},
		{name: "workspace refuses the input", files: meshModel, dirs: []string{"ws"}, args: []string{"model.obj", "-o", "ws/m.obj", "--workspace", "ws"}},
		{name: "workspace refuses a copy", files: plus(meshModel, map[string]string{"ws/keep": ""}), args: []string{"model.obj", "-o", "ws/m.obj", "--workspace", "."}},
		{name: "ties", files: obj("v 0.0078125 0 -0.0078125\nv -0.0078125 1 0.0390625\nv 1.0078125 0.5 -0.0390625\nv -3.9921875 0.25 0.0234375\n"), args: []string{"m.obj", "--height-mm", "1"}},
		{name: "huge", files: obj(printCube), args: []string{"m.obj", "--height-mm", "1.5e30"}},
		{name: "huge 1e22", files: obj(printCube), args: []string{"m.obj", "--height-mm", "1e22"}},
		{name: "overflowing", files: obj("v -1e308 0 1e308\nv 1e308 1 -1e308\n"), args: []string{"m.obj", "--height-mm", "1e300"}},
		{name: "products rounded before the sum", files: obj("v 9.3033 0 0\nv 8.8675 1 0\n"), args: []string{"m.obj", "--height-mm", "8.435"}},
		{name: "tiny", files: obj(printCube), args: []string{"m.obj", "--height-mm", "3e-7"}},
		{name: "random 1", files: obj(randomOBJ(1)), args: []string{"m.obj", "--height-mm", "123.456"}},
		{name: "random 2", files: obj(randomOBJ(2)), args: []string{"m.obj", "--height-mm", "0.1"}},
		{name: "chunk boundaries", files: obj(chunkedOBJ()), args: []string{"m.obj"}},
		{name: "byte order mark", files: obj("\ufeffv 1 2 3\nv 0 0 0\n"), args: []string{"m.obj"}},
		{name: "byte order mark on a comment", files: obj("\ufeff# c\nv 1 2 3\nv 0 0 0\n"), args: []string{"m.obj"}},
		{name: "CRLF", files: obj("# c\r\nv 1 2 3\r\nv 0 0 0\r\ng a\rb\r\n\r\nf 1 2 1\r\n"), args: []string{"m.obj"}},
		{name: "no final newline", files: obj("v 1 2 3\nv 0 0 0\nf 1 2 1"), args: []string{"m.obj"}},
		{name: "invalid UTF-8", files: obj("# \xff\xfe \xe2\x82A \xf0\x9f\x98B \xed\xa0\x80 \xc0\x80\ng caf\xc3\xa9\nv 1 2 3\nv 0 0 0\n# end \xe2\x82"), args: []string{"m.obj"}},
		{name: "whitespace", files: obj("v\t1\u00a02  3\n  v 0 0 0  \nv\u00851 9 9\nv\u20021 1 1 # c\nV 5 5 5\nvn\u30000 1 0\n\u3000\n"), args: []string{"m.obj"}},
		{name: "normals", files: obj(printCube + "vn 1 2 -0\nvn +1 .5 0.0\nvn 5. -2 1e-400\nvn 1 2 3 4\n"), args: []string{"m.obj"}},
		{name: "a dot file", files: map[string]string{".obj": printCube}, args: []string{".obj"}},
		{name: "height in hex", files: obj(printCube), args: []string{"m.obj", "--height-mm", "0x10"}},
		{name: "height with spaces", files: obj(printCube), args: []string{"m.obj", "--height-mm", " 12 "}},
		{name: "height empty", files: obj(printCube), args: []string{"m.obj", "--height-mm", ""}},
		{name: "height zero", files: obj(printCube), args: []string{"m.obj", "--height-mm", "0"}},
		{name: "height negative", files: obj(printCube), args: []string{"m.obj", "--height-mm", "-1"}},
		{name: "height underflow", files: obj(printCube), args: []string{"m.obj", "--height-mm", "1e-400"}},
		{name: "height not a number", files: obj(printCube), args: []string{"m.obj", "--height-mm", "abc"}},
		{name: "height infinite", files: obj(printCube), args: []string{"m.obj", "--height-mm", "1e400"}},
		{name: "height Infinity", files: obj(printCube), args: []string{"m.obj", "--height-mm", "Infinity"}},
		{name: "height with an underscore", files: obj(printCube), args: []string{"m.obj", "--height-mm", "1_0"}},
		{name: "output and in place", files: obj(printCube), args: []string{"m.obj", "-o", "x.obj", "--in-place"}},
		{name: "no input", files: obj(printCube), args: []string{}},
		{name: "two inputs", files: obj(printCube), args: []string{"m.obj", "m.obj"}},
		{name: "missing input", files: obj(printCube), args: []string{"nope.obj"}},
		{name: "missing directory", files: obj(printCube), args: []string{"nope/m.obj"}},
		{name: "a directory", files: obj(printCube), dirs: []string{"d"}, args: []string{"d"}},
		{name: "empty input", files: obj(""), args: []string{"m.obj"}},
		{name: "no vertices", files: obj("# nothing\nf 1 2 3\n"), args: []string{"m.obj"}},
		{name: "flat", files: obj("v 0 1 0\nv 5 1 3\n"), args: []string{"m.obj"}},
		{name: "bad coordinate", files: obj("v 0 0 0\nv 1 abc 3\n"), args: []string{"m.obj"}},
		{name: "short vertex", files: obj("v 1 2\n"), args: []string{"m.obj"}},
		{name: "infinite coordinate", files: obj("v 1e400 0 0\nv 0 1 0\n"), args: []string{"m.obj"}},
		{name: "short normal", files: obj(printCube + "vn 1 2\n"), args: []string{"m.obj"}},
		{name: "symlinked input", files: under("sub", meshModel), links: map[string]string{"link.obj": "sub/model.obj"}, args: []string{"link.obj"}},
		{name: "symlinked input elsewhere", files: under("sub", meshModel), links: map[string]string{"link.obj": "sub/model.obj"}, args: []string{"link.obj", "-o", "out/m.obj"}},
		{name: "symlinked input outside its directory", files: plus(under("b", meshModel), map[string]string{"a/keep": ""}), links: map[string]string{"a/link.obj": "../b/model.obj"}, args: []string{"a/link.obj"}},
		{name: "symlinked input in place", files: obj(printCube), links: map[string]string{"link.obj": "m.obj"}, args: []string{"link.obj", "--in-place"}},
		{name: "symlinked output", files: obj(printCube), links: map[string]string{"x.obj": "y.obj"}, args: []string{"m.obj", "-o", "x.obj"}},
		{name: "symlinked texture directory in the target", files: plus(under("ws", meshModel), map[string]string{"ws/out/keep": "", "elsewhere/keep": ""}),
			links: map[string]string{"ws/out/textures": "../../elsewhere"}, args: []string{"ws/model.obj", "-o", "ws/out/m.obj", "--workspace", "ws"}},
		{name: "symlinked texture inside", files: plus(meshModel, map[string]string{"real/diffuse.png": "diffuse", "textures/diffuse.png": "\x00"}),
			links: map[string]string{"textures/diffuse.png": "../real/diffuse.png"}, args: []string{"model.obj", "-o", "out/m.obj"}},
	}
}

// meshDir builds c's tree in a new directory and returns its real path.
func meshDir(t *testing.T, c meshCase) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range c.dirs {
		if err := os.MkdirAll(filepath.Join(dir, filepath.FromSlash(d)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, content := range c.files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range c.links {
		p := filepath.Join(dir, filepath.FromSlash(link))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.FromSlash(target), p); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("cannot create a symbolic link here: %v", err)
			}
			t.Fatal(err)
		}
	}
	return dir
}

// snapshot is every entry below dir: a file's content, "<dir>" for a
// directory, "-> target" for a symbolic link.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == dir {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			out[rel] = "-> " + filepath.ToSlash(target)
		case d.IsDir():
			out[rel] = "<dir>"
		default:
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			out[rel] = string(b)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// relative replaces dir in every string of v, so results from two
// directories compare.
func relative(v any, dir string) any {
	switch x := v.(type) {
	case string:
		return strings.ReplaceAll(x, dir, "<dir>")
	case []any:
		for i := range x {
			x[i] = relative(x[i], dir)
		}
	case map[string]any:
		for k, e := range x {
			x[k] = relative(e, dir)
		}
	}
	return v
}

// TestPreparePrintMatches088 runs each case through 0.8.8 and this CLI, in
// two copies of the same tree, and compares the outcomes and every file
// each left behind, byte for byte.
func TestPreparePrintMatches088(t *testing.T) {
	ts088(t)
	for _, c := range meshCases() {
		t.Run(c.name, func(t *testing.T) {
			tsDir, goDir := meshDir(t, c), meshDir(t, c)
			args := append([]string{"mesh", "prepare-print"}, c.args...)
			want := runTS(t, tsDir, nil, args...)
			got := runGo(t, goDir, args...)
			want.Result, got.Result = relative(want.Result, tsDir), relative(got.Result, goDir)
			if runtime.GOOS == "windows" && c.name == "in place" && !want.OK && want.ErrorCode == "local_io" &&
				strings.Contains(fmt.Sprint(want.message), "fsync") {
				// 0.8.8 cannot replace its input on Windows: it flushes a
				// handle opened read-only, which Windows refuses. This CLI
				// can; TestPrepareInPlace checks what it writes.
				t.Logf("0.8.8 failed: %v", want.message)
				if !got.OK {
					t.Errorf("in place: exit %d, %v", got.Code, got.message)
				}
				return
			}
			sameOutcome(t, c.name, got, want)
			tsFiles, goFiles := snapshot(t, tsDir), snapshot(t, goDir)
			var names []string
			for name := range tsFiles {
				names = append(names, name)
			}
			for name := range goFiles {
				if _, ok := tsFiles[name]; !ok {
					names = append(names, name)
				}
			}
			slices.Sort(names)
			for _, name := range names {
				w, inTS := tsFiles[name]
				g, inGo := goFiles[name]
				switch {
				case !inTS:
					t.Errorf("%s: only this CLI left %s", c.name, name)
				case !inGo:
					t.Errorf("%s: only 0.8.8 left %s", c.name, name)
				case g != w:
					t.Errorf("%s: %s differs at byte %d", c.name, name, firstDiff(g, w))
				}
			}
		})
	}
}

func firstDiff(a, b string) int {
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] {
			return i
		}
	}
	return min(len(a), len(b))
}

func TestPreparePrint(t *testing.T) {
	dir := meshDir(t, meshCase{files: meshModel})
	t.Chdir(dir)
	r := runCLI(t, false, []string{"mesh", "prepare-print", "model.obj", "-o", "out/m.obj", "--height-mm", "50", "--format", "json"}, builtins()...)
	if r.code != 0 {
		t.Fatalf("exit %d: %s%s", r.code, r.stdout, r.stderr)
	}
	env := r.envelope(t)
	result, _ := env["result"].(map[string]any)
	if env["command"] != "mesh.prepare-print" || result["output"] != filepath.Join(dir, "out", "m.obj") || result["height_mm"] != 50.0 {
		t.Errorf("envelope: %v", env)
	}
	copied, _ := result["material"].(map[string]any)["copied"].([]any)
	if len(copied) != 5 {
		t.Errorf("copied: %v", copied)
	}
	for _, name := range []string{"m.obj", "model.mtl", "textures/diffuse.png", "textures/normal.png", "textures/spec map.png", "textures/alpha.png"} {
		if _, err := os.Stat(filepath.Join(dir, "out", filepath.FromSlash(name))); err != nil {
			t.Error(err)
		}
	}

	// The envelope's warnings are the result's.
	r = runCLI(t, false, []string{"mesh", "prepare-print", "model.obj", "-o", "out/m2.obj", "--format", "json"}, builtins()...)
	env = r.envelope(t)
	result, _ = env["result"].(map[string]any)
	if ws, _ := env["warnings"].([]any); r.code != 0 || len(ws) != 5 || !reflect.DeepEqual(ws, result["warnings"]) {
		t.Errorf("exit %d, warnings %v, result warnings %v", r.code, env["warnings"], result["warnings"])
	}
}

func TestPreparePrintRefuses(t *testing.T) {
	for _, c := range []struct {
		name  string
		links map[string]string
		args  []string
		code  output.Code
		exit  int
	}{
		{"height not a number", nil, []string{"m.obj", "--height-mm", "abc"}, output.CodeUsage, output.ExitUsage},
		{"height zero", nil, []string{"m.obj", "--height-mm", "0"}, output.CodeValidation, output.ExitValidation},
		{"output and in place", nil, []string{"m.obj", "-o", "x.obj", "--in-place"}, output.CodeUsage, output.ExitUsage},
		{"no input", nil, []string{}, output.CodeUsage, output.ExitUsage},
		{"missing input", nil, []string{"nope.obj"}, output.CodeNotFound, output.ExitNotFound},
		{"input outside the workspace", nil, []string{"m.obj", "--workspace", "ws"}, output.CodeLocalIO, output.ExitLocalIO},
		{"output outside the workspace", nil, []string{"ws/m.obj", "-o", "x.obj", "--workspace", "ws"}, output.CodeLocalIO, output.ExitLocalIO},
		{"existing output", nil, []string{"m.obj", "-o", "ws/m.obj"}, output.CodeLocalIO, output.ExitLocalIO},
		{"link out of the input's directory", map[string]string{"a/link.obj": "../m.obj"}, []string{"a/link.obj"}, output.CodeLocalIO, output.ExitLocalIO},
		{"link in place", map[string]string{"link.obj": "m.obj"}, []string{"link.obj", "--in-place"}, output.CodeLocalIO, output.ExitLocalIO},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := meshDir(t, meshCase{files: map[string]string{"m.obj": printCube, "ws/m.obj": printCube}, links: c.links})
			before := snapshot(t, dir)
			t.Chdir(dir)
			r := runCLI(t, false, append([]string{"mesh", "prepare-print", "--format", "json"}, c.args...), builtins()...)
			e, _ := r.envelope(t)["error"].(map[string]any)
			if r.code != c.exit || e == nil || e["code"] != string(c.code) {
				t.Errorf("exit %d, error %v; want %d %s", r.code, e, c.exit, c.code)
			}
			if after := snapshot(t, dir); !reflect.DeepEqual(after, before) {
				t.Errorf("files changed: %v", after)
			}
		})
	}
}

// In a directory entered through a symbolic link, ../m.obj is the parent
// the kernel opens (and 0.8.8 resolved), not the link's parent that $PWD
// spells: --in-place must replace that one, and -o and --workspace resolve
// the same way.
func TestPreparePrintResolvesAgainstThePhysicalDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory links need privileges on Windows")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	physical, logical := filepath.Join(base, "real"), filepath.Join(base, "via")
	for path, body := range map[string]string{
		filepath.Join(physical, "m.obj"): "v 0 0 0\nv 0 1 0\n",
		filepath.Join(logical, "m.obj"):  "v 0 0 0\nv 0 2 0\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(physical, "work"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(physical, "work"), filepath.Join(logical, "work")); err != nil {
		t.Fatal(err)
	}
	t.Chdir(filepath.Join(logical, "work")) // $PWD is now the link's path

	r := runCLI(t, false, []string{"mesh", "prepare-print", "../m.obj", "-o", "../out.obj", "--workspace", "..", "--format", "json"}, builtins()...)
	if e := r.envelope(t); r.code != 0 || field(e, "result.input") != filepath.Join(physical, "m.obj") || field(e, "result.output") != filepath.Join(physical, "out.obj") {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
	r = runCLI(t, false, []string{"mesh", "prepare-print", "../m.obj", "--in-place", "--height-mm", "10", "--format", "json"}, builtins()...)
	if r.code != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
	if b, _ := os.ReadFile(filepath.Join(physical, "m.obj")); string(b) == "v 0 0 0\nv 0 1 0\n" {
		t.Error("the physical parent's m.obj was not replaced")
	}
	if b, _ := os.ReadFile(filepath.Join(logical, "m.obj")); string(b) != "v 0 0 0\nv 0 2 0\n" {
		t.Errorf("the link's parent's m.obj changed: %q", b)
	}
}
