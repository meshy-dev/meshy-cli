package output

import (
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
	exitList   = regexp.MustCompile(`\(([0-9, ]+)\)`)
)

// codes are every error code, with the exit code ExitCode gives it.
func codes() map[Code]int {
	m := map[Code]int{}
	for c := range exitCodes {
		m[c] = ExitCode(c)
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
// error code, in a row of its own that names the code and its exit code.
func TestSkillRecoveries(t *testing.T) {
	listed := map[Code]int{}
	for _, row := range tableRow.FindAllStringSubmatch(readSkill(t, "troubleshooting.md"), -1) {
		names := backticked.FindAllStringSubmatch(row[1], -1)
		exits := exitList.FindStringSubmatch(row[1])
		if len(names) == 0 || exits == nil {
			continue
		}
		var nums []int
		for _, f := range strings.Split(exits[1], ",") {
			n, _ := strconv.Atoi(strings.TrimSpace(f))
			nums = append(nums, n)
		}
		for _, m := range names {
			c := Code(m[1])
			if _, dup := listed[c]; dup {
				t.Errorf("troubleshooting.md: %s has two rows", c)
			}
			// The row names the exit codes of its codes, in order.
			listed[c] = -1
			if want := ExitCode(c); slices.Contains(nums, want) {
				listed[c] = want
			}
		}
	}
	compareCodes(t, "troubleshooting.md's table", listed)
}

func compareCodes(t *testing.T, where string, listed map[Code]int) {
	t.Helper()
	all := codes()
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
// fields lists exactly the JSON fields of each object.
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
		for _, m := range backticked.FindAllStringSubmatch(row, -1) {
			doc = append(doc, m[1])
		}
		var code []string
		typ := reflect.TypeOf(v)
		for i := range typ.NumField() {
			if tag, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ","); tag != "" && tag != "-" {
				code = append(code, tag)
			}
		}
		slices.Sort(doc)
		slices.Sort(code)
		if !slices.Equal(doc, code) {
			t.Errorf("output.md: lists the fields of %s as %v; the JSON has %v", name, doc, code)
		}
	}
}
