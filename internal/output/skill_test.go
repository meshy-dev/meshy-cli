package output

import (
	"encoding/json"
	"go/ast"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The meshy-cli agent skill teaches agents this package's contract: the
// envelope's fields, the error codes and the exit codes. These tests compare
// the two both ways, so adding, removing or renaming a field, an error code
// or an exit code fails here until the skill says the same.

const skillDir = "../../skills/meshy-cli/references"

func readSkill(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(skillDir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

var (
	tableRow   = regexp.MustCompile(`(?m)^\| ([^|]*) \| ([^|]*) \|`)
	backticked = regexp.MustCompile("`([a-z_]+)`")
	spans      = regexp.MustCompile("`([^`]+)`")
	exitList   = regexp.MustCompile(`\(([0-9, ]+)\)`)
)

// codes are every error code this package declares: each package-level
// constant whose type is Code, however it is written, found by type-checking
// the package's own files. Each comes with the exit code ExitCode gives it;
// one missing from exitCodes fails, since ExitCode would give it 1 unseen.
func codes(t *testing.T) map[Code]int {
	t.Helper()
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	conf := types.Config{Importer: importer.ForCompiler(fset, "source", nil)}
	pkg, err := conf.Check("output", fset, files, nil)
	if err != nil {
		t.Fatal(err)
	}
	code := pkg.Scope().Lookup("Code").Type()
	m := map[Code]int{}
	for _, name := range pkg.Scope().Names() {
		k, ok := pkg.Scope().Lookup(name).(*types.Const)
		if !ok || !types.Identical(k.Type(), code) {
			continue
		}
		c := Code(constant.StringVal(k.Val()))
		if _, ok := exitCodes[c]; !ok {
			t.Errorf("error code %s (%s) has no entry in exitCodes", c, name)
		}
		m[c] = ExitCode(c)
	}
	if len(m) < len(exitCodes) {
		t.Fatalf("found %d Code constants for %d exitCodes entries; the scan is broken", len(m), len(exitCodes))
	}
	return m
}

// TestSkillExitCodes: output.md's exit code table lists every error code at
// the exit code it gives, and no other code.
func TestSkillExitCodes(t *testing.T) {
	listed := map[Code]int{}
	for _, row := range tableRow.FindAllStringSubmatch(readSkill(t, "output.md"), -1) {
		exit, err := strconv.Atoi(strings.TrimSpace(row[1]))
		if err != nil {
			continue
		}
		for _, m := range backticked.FindAllStringSubmatch(row[2], -1) {
			if _, dup := listed[Code(m[1])]; dup {
				t.Errorf("output.md: lists %s twice", m[1])
			}
			listed[Code(m[1])] = exit
		}
	}
	compareCodes(t, "output.md's exit code table", listed)
}

// TestSkillRecoveries: troubleshooting.md's table says what to do for each
// error code, in a row of its own that names its codes and, in the same
// order, their exit codes ("`a`, `b` (12, 13)"); codes with one exit code
// can share it ("`a`, `b` (1)").
func TestSkillRecoveries(t *testing.T) {
	listed := map[Code]int{}
	for _, row := range tableRow.FindAllStringSubmatch(readSkill(t, "troubleshooting.md"), -1) {
		names := backticked.FindAllStringSubmatch(row[1], -1)
		exits := exitList.FindStringSubmatch(row[1])
		if len(names) == 0 || exits == nil {
			continue
		}
		var got []int
		for _, f := range strings.Split(exits[1], ",") {
			n, _ := strconv.Atoi(strings.TrimSpace(f))
			got = append(got, n)
		}
		var want []int
		for _, m := range names {
			want = append(want, ExitCode(Code(m[1])))
		}
		shared := !slices.ContainsFunc(want, func(n int) bool { return n != want[0] })
		ok := slices.Equal(got, want) || shared && slices.Equal(got, want[:1])
		if !ok {
			t.Errorf("troubleshooting.md: the row %q gives the exit codes %v; its codes exit %v", strings.TrimSpace(row[1]), got, want)
		}
		for i, m := range names {
			c := Code(m[1])
			if _, dup := listed[c]; dup {
				t.Errorf("troubleshooting.md: %s has two rows", c)
			}
			listed[c] = -1
			if ok {
				listed[c] = want[i]
			}
		}
	}
	compareCodes(t, "troubleshooting.md's table", listed)
}

func compareCodes(t *testing.T, where string, listed map[Code]int) {
	t.Helper()
	all := codes(t)
	for code, exit := range all {
		got, ok := listed[code]
		switch {
		case !ok:
			t.Errorf("skills/meshy-cli: %s does not list %s (exit %d)", where, code, exit)
		case got != exit:
			t.Errorf("skills/meshy-cli: %s does not give %s its exit code, %d", where, code, exit)
		}
	}
	for code := range listed {
		if _, ok := all[code]; !ok {
			t.Errorf("skills/meshy-cli: %s lists %s, which is not an error code", where, code)
		}
	}
}

// TestSkillEnvelope: output.md names the schema version, and its table of
// fields lists exactly the names each object has in the JSON the CLI
// prints.
func TestSkillEnvelope(t *testing.T) {
	text := readSkill(t, "output.md")
	if !strings.Contains(text, "`"+SchemaVersion+"`") {
		t.Errorf("skills/meshy-cli/references/output.md: does not name %s", SchemaVersion)
	}
	objects := map[string]any{
		"the envelope":          Envelope{},
		"`error`":               ErrorBody{},
		"`error.recovery`":      Recovery{},
		"an item of `warnings`": Warning{},
	}
	rows := map[string]string{}
	for _, row := range tableRow.FindAllStringSubmatch(text, -1) {
		rows[strings.TrimSpace(row[1])] = row[2]
	}
	for name, v := range objects {
		row, ok := rows[name]
		if !ok {
			t.Errorf("output.md: the table of fields has no row for %s", name)
			continue
		}
		var doc []string
		for _, m := range spans.FindAllStringSubmatch(row, -1) {
			doc = append(doc, m[1])
		}
		slices.Sort(doc)
		if code := encodedNames(t, v); !slices.Equal(doc, code) {
			t.Errorf("output.md: lists the fields of %s as %v; the JSON has %v", name, doc, code)
		}
	}
}

// encodedNames are the keys of v's JSON with every field set, so that none
// is left out as empty.
func encodedNames(t *testing.T, v any) []string {
	t.Helper()
	p := reflect.New(reflect.TypeOf(v))
	fill(p.Elem(), 0)
	b, err := json.Marshal(p.Interface())
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return slices.Sorted(maps.Keys(m))
}

func fill(v reflect.Value, depth int) {
	if depth > 4 {
		return
	}
	switch v.Kind() {
	case reflect.Struct:
		for i := range v.NumField() {
			if f := v.Field(i); f.CanSet() {
				fill(f, depth+1)
			}
		}
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fill(v.Elem(), depth+1)
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fill(v.Index(0), depth+1)
	case reflect.Map:
		k, e := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		fill(k, depth+1)
		fill(e, depth+1)
		v.Set(reflect.MakeMap(v.Type()))
		v.SetMapIndex(k, e)
	case reflect.Interface:
		v.Set(reflect.ValueOf("x"))
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(1)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(1)
	case reflect.Float32, reflect.Float64:
		v.SetFloat(1)
	}
}
