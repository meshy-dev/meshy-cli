package slicer

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

// setOf is an Exists that knows only paths.
func setOf(paths ...string) func(string) bool {
	return func(p string) bool { return slices.Contains(paths, p) }
}

// dirs is a ReadDir over a fixed listing.
func dirs(listing map[string][]string) func(string) []string {
	return func(dir string) []string { return listing[dir] }
}

func noWhich(string) string { return "" }

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestDetectDarwinLooksInBothApplicationsFolders(t *testing.T) {
	env := Env{
		Platform: "darwin",
		Home:     "/Users/u",
		Exists: setOf(
			"/Users/u/Applications/OrcaSlicer.app",
			"/Applications/PrusaSlicer.app",
			"/Users/u/Applications/PrusaSlicer.app",
			"/Applications/UltiMaker Cura.app",
		),
		ReadDir: dirs(nil),
		Which:   noWhich,
	}
	// Registry order, keys in 0.8.8's order, /Applications before the
	// home folder.
	want := `{"platform":"darwin","slicers":[` +
		`{"id":"orca-slicer","name":"OrcaSlicer","path":"/Users/u/Applications/OrcaSlicer.app","multicolor":true,"platform":"darwin"},` +
		`{"id":"prusa-slicer","name":"PrusaSlicer","path":"/Applications/PrusaSlicer.app","multicolor":false,"platform":"darwin"},` +
		`{"id":"ultimaker-cura","name":"UltiMaker Cura","path":"/Applications/UltiMaker Cura.app","multicolor":false,"platform":"darwin"}` +
		`],"unsupported":[]}`
	if got := jsonOf(t, Detect(env)); got != want {
		t.Errorf("Detect:\n got %s\nwant %s", got, want)
	}

	p := probeSlicer(registry[1], env.withDefaults())
	if want := []string{"/Applications/BambuStudio.app", "/Users/u/Applications/BambuStudio.app"}; !slices.Equal(p.checked, want) || p.path != "" {
		t.Errorf("Bambu Studio probe = %+v, want nothing found after checking %q", p, want)
	}
}

func TestDetectEmptyIsAnAnswer(t *testing.T) {
	env := Env{Platform: "darwin", Home: "/h", Exists: setOf(), ReadDir: dirs(nil), Which: noWhich}
	if got, want := jsonOf(t, Detect(env)), `{"platform":"darwin","slicers":[],"unsupported":[]}`; got != want {
		t.Errorf("Detect = %s, want %s", got, want)
	}
}

func TestDetectWindowsPicksTheNewestVersionThatHoldsTheExecutable(t *testing.T) {
	env := Env{
		Platform: "win32",
		// Windows variables are case-insensitive.
		Vars: map[string]string{"PROGRAMFILES": `D:\Apps`, "programfiles(X86)": `E:/Apps86/`},
		Exists: setOf(
			`D:\Apps\Creality Print 9.2\CrealityPrint.exe`,
			`D:\Apps\Creality Print 5.1\CrealityPrint.exe`,
			`E:\Apps86\OrcaSlicer\orca-slicer.exe`,
			`E:\Apps86\UltiMaker Cura 5.7\UltiMaker-Cura.exe`,
		),
		ReadDir: dirs(map[string][]string{
			// 10.0 and 11.0 have no executable; 9.2 is the newest that does.
			`D:\Apps`:    {"Creality Print 10.0", "Creality Print 5.1", "Creality Print 9.2", "OrcaSlicer", "creality print 11.0", "UltiMaker Cura 5.7"},
			`E:/Apps86/`: {"UltiMaker Cura 5.10", "UltiMaker Cura 5.7"},
		}),
		Which: noWhich,
	}
	env = env.withDefaults()
	for _, tc := range []struct {
		id      string
		path    string
		checked []string
	}{
		{"creality-print", `D:\Apps\Creality Print 9.2\CrealityPrint.exe`, []string{
			`D:\Apps\creality print 11.0\CrealityPrint.exe`,
			`D:\Apps\Creality Print 10.0\CrealityPrint.exe`,
			`D:\Apps\Creality Print 9.2\CrealityPrint.exe`,
		}},
		{"orca-slicer", `E:\Apps86\OrcaSlicer\orca-slicer.exe`, []string{
			`D:\Apps\OrcaSlicer\orca-slicer.exe`,
			`E:\Apps86\OrcaSlicer\orca-slicer.exe`,
		}},
		// The directory listing of the first base has "UltiMaker Cura 5.7"
		// without the executable; the second base's 5.10 sorts above 5.7.
		{"ultimaker-cura", `E:\Apps86\UltiMaker Cura 5.7\UltiMaker-Cura.exe`, []string{
			`D:\Apps\UltiMaker Cura 5.7\UltiMaker-Cura.exe`,
			`E:\Apps86\UltiMaker Cura 5.10\UltiMaker-Cura.exe`,
			`E:\Apps86\UltiMaker Cura 5.7\UltiMaker-Cura.exe`,
		}},
		// No directory matches: the literal pattern is still listed.
		{"bambu-studio", "", []string{
			`D:\Apps\BambuStudio\bambu-studio.exe`,
			`E:\Apps86\BambuStudio\bambu-studio.exe`,
		}},
	} {
		s, _ := Find(tc.id)
		p := probeSlicer(s, env)
		if p.path != tc.path || !slices.Equal(p.checked, tc.checked) || p.unsupported != "" {
			t.Errorf("%s: probe = %+v\nwant path %q after %q", tc.id, p, tc.path, tc.checked)
		}
	}
	if got := Detect(env); len(got.Slicers) != 3 || got.Slicers[0].ID != "orca-slicer" || got.Platform != "win32" {
		t.Errorf("Detect = %+v", got)
	}
}

func TestDetectWindowsDefaultsAndWildcards(t *testing.T) {
	env := Env{Platform: "win32", Exists: setOf(), ReadDir: dirs(nil), Which: noWhich}.withDefaults()
	s, _ := Find("creality-print")
	want := []string{
		`C:\Program Files\Creality Print*\CrealityPrint.exe`,
		`C:\Program Files (x86)\Creality Print*\CrealityPrint.exe`,
	}
	if p := probeSlicer(s, env); !slices.Equal(p.checked, want) || p.path != "" {
		t.Errorf("probe = %+v, want %q", p, want)
	}
}

func TestEnvValuePrefersTheExactName(t *testing.T) {
	vars := map[string]string{"ProgramFiles": `X:\exact`, "PROGRAMFILES": `Y:\other`, "path": "/p"}
	if v, _ := envValue(vars, "ProgramFiles"); v != `X:\exact` {
		t.Errorf("ProgramFiles = %q", v)
	}
	if v, ok := envValue(vars, "PATH"); v != "/p" || !ok {
		t.Errorf("PATH = %q, %v", v, ok)
	}
	if _, ok := envValue(vars, "PATHEXT"); ok {
		t.Error("PATHEXT found in a map without it")
	}
}

func TestDetectLinuxLooksOnPathForTheThreeWithAnExecutable(t *testing.T) {
	env := Env{
		Platform: "linux",
		Exists:   setOf(),
		ReadDir:  dirs(nil),
		Which: func(name string) string {
			if name == "orca-slicer" {
				return "/opt/bin/orca-slicer"
			}
			return ""
		},
	}
	want := `{"platform":"linux","slicers":[` +
		`{"id":"orca-slicer","name":"OrcaSlicer","path":"/opt/bin/orca-slicer","multicolor":true,"platform":"linux"}` +
		`],"unsupported":[` +
		`{"id":"creality-print","name":"Creality Print","reason":"no registered Linux executable"},` +
		`{"id":"elegoo-slicer","name":"Elegoo Slicer","reason":"no registered Linux executable"},` +
		`{"id":"anycubic-slicer-next","name":"Anycubic Slicer Next","reason":"no registered Linux executable"},` +
		`{"id":"ultimaker-cura","name":"UltiMaker Cura","reason":"no registered Linux executable"}]}`
	if got := jsonOf(t, Detect(env)); got != want {
		t.Errorf("Detect:\n got %s\nwant %s", got, want)
	}
	s, _ := Find("prusa-slicer")
	if p := probeSlicer(s, env.withDefaults()); !slices.Equal(p.checked, []string{"prusa-slicer on PATH"}) {
		t.Errorf("checked = %q", p.checked)
	}
}

func TestDetectUnknownPlatform(t *testing.T) {
	d := Detect(Env{Platform: "freebsd", Exists: setOf(), ReadDir: dirs(nil), Which: noWhich})
	if len(d.Slicers) != 0 || len(d.Unsupported) != len(registry) {
		t.Fatalf("Detect = %+v", d)
	}
	for i, u := range d.Unsupported {
		if u.ID != registry[i].ID || u.Reason != "no detection rule for platform 'freebsd'" {
			t.Errorf("unsupported[%d] = %+v", i, u)
		}
	}
}

func TestWhichFromPath(t *testing.T) {
	for _, tc := range []struct {
		name     string
		platform string
		vars     map[string]string
		exe      string
		exec     []string
		want     string
		tried    []string
	}{
		{"posix order, empty entries skipped", "linux", map[string]string{"PATH": "/a::/b:/c"}, "orca-slicer",
			[]string{"/b/orca-slicer", "/c/orca-slicer"}, "/b/orca-slicer", []string{"/a/orca-slicer", "/b/orca-slicer"}},
		{"posix dot entry", "linux", map[string]string{"PATH": ".:/b/"}, "orca-slicer",
			[]string{"orca-slicer"}, "orca-slicer", []string{"orca-slicer"}},
		{"posix unset PATH", "linux", nil, "orca-slicer", nil, "", nil},
		{"win32 PATHEXT order", "win32", map[string]string{"Path": `C:\x;;C:/y/`, "PathExt": ".COM;.EXE"}, "orca-slicer",
			[]string{`C:\y\orca-slicer.EXE`}, `C:\y\orca-slicer.EXE`,
			[]string{`C:\x\orca-slicer.COM`, `C:\x\orca-slicer.EXE`, `C:\y\orca-slicer.COM`, `C:\y\orca-slicer.EXE`}},
		{"win32 default PATHEXT, name already has the extension", "win32", map[string]string{"PATH": `C:\x`}, "tool.exe",
			nil, "", []string{`C:\x\tool.exe`, `C:\x\tool.exe.CMD`, `C:\x\tool.exe.BAT`, `C:\x\tool.exe.COM`}},
		{"win32 empty PATHEXT tries nothing", "win32", map[string]string{"PATH": `C:\x`, "PATHEXT": ""}, "tool", nil, "", nil},
	} {
		var tried []string
		which := whichFromPath(tc.vars, tc.platform, func(path, platform string) bool {
			if platform != tc.platform {
				t.Errorf("%s: checked with platform %q", tc.name, platform)
			}
			tried = append(tried, path)
			return slices.Contains(tc.exec, path)
		})
		if got := which(tc.exe); got != tc.want || !slices.Equal(tried, tc.tried) {
			t.Errorf("%s: which = %q after %q, want %q after %q", tc.name, got, tried, tc.want, tc.tried)
		}
	}
}

func TestIsExecutableFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows files have no execute permission")
	}
	dir := t.TempDir()
	write := func(name string, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	plain, script := write("plain", 0o644), write("script", 0o755)
	for _, tc := range []struct {
		path, platform string
		want           bool
	}{
		{plain, "linux", false},
		{script, "linux", true},
		{dir, "linux", false},
		{filepath.Join(dir, "missing"), "linux", false},
		// 0.8.8 skipped the permission check for win32.
		{plain, "win32", true},
	} {
		if got := isExecutableFile(tc.path, tc.platform); got != tc.want {
			t.Errorf("isExecutableFile(%s, %s) = %v, want %v", filepath.Base(tc.path), tc.platform, got, tc.want)
		}
	}

	// On PATH, a file without the execute bit is passed over.
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	for _, d := range []string{a, b} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("a/orca-slicer", 0o644)
	want := write("b/orca-slicer", 0o755)
	env := Env{Platform: "linux", Vars: map[string]string{"PATH": a + ":" + b}}.withDefaults()
	if got := env.Which("orca-slicer"); got != want {
		t.Errorf("Which = %q, want %q", got, want)
	}
}

func TestCompareNaturalMatchesNodeLocaleCompare(t *testing.T) {
	// The input and the order Node 24 gives it with
	// a.localeCompare(b, "en", {numeric: true}) in a stable sort.
	in := []string{"Creality Print", "Creality Print 5.1", "Creality Print 10.0", "Creality Print 6.0.2", "creality print 7",
		"Creality Print-Beta", "Creality Print_old", "Creality Print 5.1 (x64)", "Creality Print 05.1", "Creality Print 5.01",
		"Creality Print V6", "Creality Print v5", "Creality PrintX", "Creality Print 1.0.0-beta", "Creality Print 1.0.0",
		"Creality Print 5.10", "Creality Print 5.9", "CREALITY PRINT 5.9", "Creality  Print", "Creality Print 007", "Creality Print 7"}
	want := []string{"Creality  Print", "Creality Print", "Creality Print 1.0.0", "Creality Print 1.0.0-beta", "Creality Print 5.1",
		"Creality Print 05.1", "Creality Print 5.01", "Creality Print 5.1 (x64)", "Creality Print 5.9", "CREALITY PRINT 5.9",
		"Creality Print 5.10", "Creality Print 6.0.2", "creality print 7", "Creality Print 007", "Creality Print 7",
		"Creality Print 10.0", "Creality Print v5", "Creality Print V6", "Creality Print_old", "Creality Print-Beta", "Creality PrintX"}
	got := slices.Clone(in)
	slices.SortStableFunc(got, compareNatural)
	if !slices.Equal(got, want) {
		t.Errorf("order:\n got %q\nwant %q", got, want)
	}

	// The printable ASCII characters, one by one, in Node's order.
	const ascii = " _-,;:!?.'\"()[]{}@*/\\&#%`^+<=>|~$0123456789aAbBcCdDeEfFgGhHiIjJkKlLmMnNoOpPqQrRsStTuUvVwWxXyYzZ"
	for i := 0; i+1 < len(ascii); i++ {
		a, b := ascii[i:i+1], ascii[i+1:i+2]
		if a >= "0" && a <= "9" && b >= "0" && b <= "9" {
			continue
		}
		if compareNatural(a, b) >= 0 {
			t.Errorf("compareNatural(%q, %q) >= 0", a, b)
		}
	}
	for _, tc := range []struct {
		a, b string
		want int
	}{
		{"a01", "a1", 0}, {"x", "X", -1}, {"X", "x", 1}, {"a b", "ab", -1}, {"a-b", "ab", -1}, {"a.b", "a b", 1},
		{"1", "a", -1}, {"a\tb", "a b", -1}, {"a", "a1", -1}, {"9", "10", -1}, {"x9", "x10", -1}, {"x 9", "x10", -1},
	} {
		if got := compareNatural(tc.a, tc.b); got != tc.want {
			t.Errorf("compareNatural(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestJoinsMatchNode(t *testing.T) {
	// Outputs of Node 24's path.win32.join and path.posix.join.
	for _, tc := range []struct {
		parts []string
		want  string
	}{
		{[]string{`C:\Program Files`, "OrcaSlicer", "orca-slicer.exe"}, `C:\Program Files\OrcaSlicer\orca-slicer.exe`},
		{[]string{"D:/Apps/", "Creality Print*", "CrealityPrint.exe"}, `D:\Apps\Creality Print*\CrealityPrint.exe`},
		{[]string{`C:\a\\b`, "..", "c.exe"}, `C:\a\c.exe`},
		{[]string{`C:\a\.\b\`, "x"}, `C:\a\b\x`},
		{[]string{`\\server\share`, "dir", "x.exe"}, `\\server\share\dir\x.exe`},
		{[]string{"//server/share/", "dir"}, `\\server\share\dir`},
		{[]string{"///x", "y"}, `\x\y`},
		{[]string{`\\x`, "y"}, `\\x\y\`},
		{[]string{"", ""}, "."},
		{[]string{"", "a"}, "a"},
		{[]string{"C:", "x"}, `C:\x`},
		{[]string{`C:\`, ".."}, `C:\`},
		{[]string{`relative\p`, `..\..\..\q`}, `..\q`},
		{[]string{"a", "..", ".."}, ".."},
		{[]string{`\\server`}, `\server`},
		{[]string{`\\server\share`}, `\\server\share\`},
		{[]string{`C:\a`, `b\`}, `C:\a\b\`},
		{[]string{"/", "x"}, `\x`},
		{[]string{"c:/x/../../y", "z"}, `c:\y\z`},
	} {
		if got := win32Join(tc.parts...); got != tc.want {
			t.Errorf("win32Join(%q) = %q, want %q", tc.parts, got, tc.want)
		}
	}
	for _, tc := range []struct {
		parts []string
		want  string
	}{
		{[]string{"/Applications", "OrcaSlicer.app"}, "/Applications/OrcaSlicer.app"},
		{[]string{"/Users/u/", "Applications", "X.app"}, "/Users/u/Applications/X.app"},
		{[]string{"", "Applications", "X.app"}, "Applications/X.app"},
		{[]string{"bin", "orca-slicer"}, "bin/orca-slicer"},
		{[]string{".", "orca-slicer"}, "orca-slicer"},
		{[]string{"./", "x"}, "x"},
		{[]string{"/a//b/./c/..", "d"}, "/a/b/d"},
		{[]string{"a", "..", ".."}, ".."},
		{[]string{"/", "..", "x"}, "/x"},
		{[]string{"", ""}, "."},
		{[]string{"a/", "/b/"}, "a/b/"},
		{[]string{"//x", "y"}, "/x/y"},
		{[]string{"../a", "b"}, "../a/b"},
	} {
		if got := posixJoin(tc.parts...); got != tc.want {
			t.Errorf("posixJoin(%q) = %q, want %q", tc.parts, got, tc.want)
		}
	}
}

func TestExtensionMatchesNodeExtname(t *testing.T) {
	sep := string(filepath.Separator)
	for name, want := range map[string]string{
		"b.stl": "stl", ".stl": "", "..stl": "stl", "...stl": "stl", "a.": "", "a..": "", "..": "", "b.tar.STL": "stl", "b": "",
	} {
		if got := extension(sep + "a" + sep + name); got != want {
			t.Errorf("extension(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestFind(t *testing.T) {
	for q, want := range map[string]string{
		"orca-slicer":            "orca-slicer",
		" OrcaSlicer\t":          "orca-slicer",
		"BAMBU STUDIO":           "bambu-studio",
		"\u00a0UltiMaker Cura\n": "ultimaker-cura",
		"Anycubic-Slicer-Next":   "anycubic-slicer-next",
		"bambu":                  "",
		"":                       "",
		"BambuStudio":            "",
	} {
		s, ok := Find(q)
		if s.ID != want || ok != (want != "") {
			t.Errorf("Find(%q) = %q, %v; want %q", q, s.ID, ok, want)
		}
	}
}

func TestNodePlatform(t *testing.T) {
	for goos, want := range map[string]string{"windows": "win32", "darwin": "darwin", "linux": "linux", "freebsd": "freebsd", "illumos": "sunos"} {
		if got := NodePlatform(goos); got != want {
			t.Errorf("NodePlatform(%s) = %s, want %s", goos, got, want)
		}
	}
}

func TestHostEnvReadsTheNamedVariables(t *testing.T) {
	vars := map[string]string{"PATH": "/bin", "PATHEXT": "", "ProgramFiles": `C:\PF`, "HOME": "/home/u", "USERPROFILE": `C:\Users\u`, "OTHER": "x"}
	env := HostEnv(func(k string) string { return vars[k] })
	if got, want := jsonOf(t, env.Vars), `{"PATH":"/bin","ProgramFiles":"C:\\PF"}`; got != want {
		t.Errorf("Vars = %s, want %s", got, want)
	}
	wantHome := "/home/u"
	if runtime.GOOS == "windows" {
		wantHome = `C:\Users\u`
	}
	if env.Home != wantHome || env.Platform != NodePlatform(runtime.GOOS) {
		t.Errorf("HostEnv = %+v", env)
	}
}
