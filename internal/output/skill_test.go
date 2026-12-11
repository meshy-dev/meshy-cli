package output

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The meshy-cli agent skill teaches agents this package's contract: the
// envelope's fields, the error codes and the exit codes. These tests pair the
// two, so a change to the contract fails here until the skill says the same.

const skillDir = "../../skills/meshy-cli/references"

func readSkill(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(skillDir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

var exitRow = regexp.MustCompile(`(?m)^\| (\d+) \| ([^|]*) \|`)
var backticked = regexp.MustCompile("`([a-z_]+)`")

// TestSkillExitCodes: output.md's exit code table lists every error code at
// its exit code, and nothing else.
func TestSkillExitCodes(t *testing.T) {
	listed := map[Code]int{}
	for _, row := range exitRow.FindAllStringSubmatch(readSkill(t, "output.md"), -1) {
		exit, _ := strconv.Atoi(row[1])
		for _, m := range backticked.FindAllStringSubmatch(row[2], -1) {
			listed[Code(m[1])] = exit
		}
	}
	for code, exit := range exitCodes {
		got, ok := listed[code]
		switch {
		case !ok:
			t.Errorf("skills/meshy-cli/references/output.md: the exit code table does not list %s (exit %d)", code, exit)
		case got != exit:
			t.Errorf("skills/meshy-cli/references/output.md: lists %s at exit %d; it exits %d", code, got, exit)
		}
	}
	for code, exit := range listed {
		if _, ok := exitCodes[code]; !ok {
			t.Errorf("skills/meshy-cli/references/output.md: lists %s (exit %d), which is not an error code", code, exit)
		}
	}
}

// TestSkillRecoveries: troubleshooting.md says what to do for every error
// code.
func TestSkillRecoveries(t *testing.T) {
	text := readSkill(t, "troubleshooting.md")
	for code := range exitCodes {
		if !strings.Contains(text, "`"+string(code)+"`") {
			t.Errorf("skills/meshy-cli/references/troubleshooting.md: says nothing about %s", code)
		}
	}
}

// TestSkillEnvelope: output.md names the schema version and every field of
// the envelope, its error and its recovery.
func TestSkillEnvelope(t *testing.T) {
	text := readSkill(t, "output.md")
	if !strings.Contains(text, "`"+SchemaVersion+"`") {
		t.Errorf("skills/meshy-cli/references/output.md: does not name %s", SchemaVersion)
	}
	for _, v := range []any{Envelope{}, ErrorBody{}, Recovery{}, Warning{}} {
		typ := reflect.TypeOf(v)
		for i := range typ.NumField() {
			name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
			if name == "" || name == "-" {
				continue
			}
			// As a code span (`retryable`, `error.recovery.command`) or a key in
			// the example JSON.
			span := regexp.MustCompile("`(?:[a-z_]+\\.)*" + name + "(?:\\.[a-z_]+)*`")
			if !span.MatchString(text) && !strings.Contains(text, `"`+name+`":`) {
				t.Errorf("skills/meshy-cli/references/output.md: does not name %s.%s", typ.Name(), name)
			}
		}
	}
}
