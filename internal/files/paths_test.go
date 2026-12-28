package files

import (
	"runtime"
	"testing"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

func TestLooksLikeFile(t *testing.T) {
	cases := map[string]bool{
		"car.glb":                      true,
		"out/hero.fbx":                 true,
		`C:\Users\me\模型 文件\car.glb`:    true,
		`D:\renders\thumb.jpeg`:        true,
		"out":                          false,
		"out dir/模型":                   false,
		`C:\Users\me\Desktop\out dir`:  false,
		`C:\Users\me\Desktop\out.glb\`: false,
		"out.glb/":                     false,
		"v1.0":                         false,
		"./":                           false,
	}
	for p, want := range cases {
		if got := LooksLikeFile(p); got != want {
			t.Errorf("LooksLikeFile(%q) = %v, want %v", p, got, want)
		}
	}
}

// extOf and stripExt read the extension as Node's path.extname, as 0.8.8's
// download and file input did.
func TestExtOfAndStripExt(t *testing.T) {
	for name, want := range map[string][2]string{
		"car.glb":      {"glb", "car"},
		"Car.GLB":      {"glb", "Car"},
		".glb":         {"", ".glb"},
		"..glb":        {"glb", "."},
		"a.tar.gz":     {"gz", "a.tar"},
		"report":       {"", "report"},
		"x.toolongext": {"", "x"},
		"x.p-g":        {"", "x"},
		"out/.png":     {"", "out/.png"},
	} {
		if got := [2]string{extOf(name), stripExt(name)}; got != want {
			t.Errorf("%q: extOf, stripExt = %q, want %q", name, got, want)
		}
	}
}

// A file path whose name is only a dot and an extension names no format;
// a directory, or a name with an extension, passes.
func TestCheckFileName(t *testing.T) {
	for path, refused := range map[string]bool{
		"out/.glb":  true,
		".png":      true,
		"out/.json": true,
		"car.glb":   false,
		"out/..glb": false,
		"out":       false,
		"out/.png/": false,
		".cache/":   false,
	} {
		err := CheckFileName(path)
		if (err != nil) != refused || (err != nil && codeOf(err) != output.CodeUsage) {
			t.Errorf("%q: %v, want refused=%v", path, err, refused)
		}
	}
	err := CheckFileName("out/.glb")
	if want := "-o out/.glb: the file name .glb is only an extension; give a name such as model.glb, or a directory"; err == nil || err.Error() != want {
		t.Errorf("message %q, want %q", err, want)
	}
}

func TestShellWord(t *testing.T) {
	type pair struct{ in, posix, windows string }
	cases := []pair{
		{"/tmp/out", "/tmp/out", "/tmp/out"},
		{"model_urls.glb", "model_urls.glb", "model_urls.glb"},
		{"/tmp/out dir/模型", "'/tmp/out dir/模型'", "'/tmp/out dir/模型'"},
		{`C:\Users\me\out`, `'C:\Users\me\out'`, `C:\Users\me\out`},
		{`C:\Users\me\out dir`, `'C:\Users\me\out dir'`, `'C:\Users\me\out dir'`},
		{`C:\$Recycle\a,b`, `'C:\$Recycle\a,b'`, `'C:\$Recycle\a,b'`},
		{"it's", `'it'\''s'`, `'it''s'`},
		{"C:\\Client\u2019s files", "'C:\\Client\u2019s files'", "'C:\\Client\u2019\u2019s files'"},
		{`say "hi"`, `'say "hi"'`, `'say "hi"'`},
	}
	for _, c := range cases {
		want := c.posix
		if runtime.GOOS == "windows" {
			want = c.windows
		}
		if got := ShellWord(c.in); got != want {
			t.Errorf("ShellWord(%q) = %s, want %s", c.in, got, want)
		}
	}
}

func TestInside(t *testing.T) {
	type c struct {
		root, path string
		want       bool
	}
	cases := []c{
		{"/ws", "/ws", true},
		{"/ws", "/ws/a/b.glb", true},
		{"/ws", "/ws2/b.glb", false},
		{"/ws", "/ws/../etc", false},
		{"/ws", "/", false},
		{"/ws", "/ws/..b/c", true},
	}
	if runtime.GOOS == "windows" {
		cases = []c{
			{`C:\ws`, `C:\ws\模型\a.glb`, true},
			{`C:\ws`, `D:\ws\a.glb`, false},
			{`C:\ws`, `C:\ws2\a.glb`, false},
			{`C:\ws`, `C:\`, false},
			{`C:\ws`, `C:\WS`, false},
			{`C:\ws`, `C:\WS\a.glb`, false},
			{`\\srv\share`, `\\srv\share`, true},
			{`\\srv\share`, `\\srv\share\a.glb`, true},
			{`\\srv\share`, `\\srv\share\`, true},
			{`\\srv\share\`, `\\srv\share`, true},
			{`\\srv\share\`, `\\srv\share\a.glb`, true},
			{`\\srv\share`, `\\SRV\share\`, false},
		}
	}
	for _, c := range cases {
		// filepath.Rel can loop forever on two spellings of a share root.
		done := make(chan bool, 1)
		go func() { done <- inside(c.root, c.path) }()
		select {
		case got := <-done:
			if got != c.want {
				t.Errorf("inside(%q, %q) = %v, want %v", c.root, c.path, got, c.want)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("inside(%q, %q) did not return", c.root, c.path)
		}
	}
}

func TestSafeName(t *testing.T) {
	cases := map[string]string{
		"front":        "front",
		"../etc/x":     "_etc_x",
		"con":          "_con",
		"NUL.txt":      "_NUL.txt",
		"模型":           "_",
		"...":          "fallback",
		"walk ing.glb": "walk_ing.glb",
	}
	for in, want := range cases {
		if got := safeName(in, "fallback"); got != want {
			t.Errorf("safeName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFormatBaseWord(t *testing.T) {
	cases := []struct {
		name    string
		base    string
		windows bool
		want    string
	}{
		{"windows ipv6 bare", "http://[::1]:8080/openapi/v2", true, "http://[::1]:8080/openapi/v2"},
		{"windows percent escape bare", "http://[::1]:8080/proxy/QA%20team%2C1/openapi/v2", true, "http://[::1]:8080/proxy/QA%20team%2C1/openapi/v2"},
		{"windows ampersand double quoted", "http://[::1]:8080/proxy/R&D's,1/openapi/v2", true, `"http://[::1]:8080/proxy/R&D's,1/openapi/v2"`},
		{"windows cmd var single quoted", "http://[::1]:8080/proxy/%CD%81/openapi/v2", true, "'http://[::1]:8080/proxy/%CD%81/openapi/v2'"},
		{"windows typographic quote single quoted", "http://[::1]:8080/proxy/\u201cteam\u201d/openapi/v2", true, "'http://[::1]:8080/proxy/\u201cteam\u201d/openapi/v2'"},
		{"posix ipv6 single quoted", "http://[::1]:8080/openapi/v2", false, "'http://[::1]:8080/openapi/v2'"},
		{"posix plain bare", "https://api.meshy.cn/openapi/v2", false, "https://api.meshy.cn/openapi/v2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatBaseWord(tc.base, tc.windows); got != tc.want {
				t.Errorf("formatBaseWord(%q, windows=%v) = %q, want %q", tc.base, tc.windows, got, tc.want)
			}
		})
	}
}
