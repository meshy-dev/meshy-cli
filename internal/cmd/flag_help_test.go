package cmd

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/catalog"
)

// flagSection is a help text's flags of the command itself, without the
// global ones.
func flagSection(t *testing.T, help string) string {
	t.Helper()
	_, flags, ok := strings.Cut(help, "\nFlags:\n")
	flags, _, ok2 := strings.Cut(flags, "\nGlobal Flags:\n")
	if !ok || !ok2 {
		t.Fatalf("no flags in the help:\n%s", help)
	}
	return flags
}

// The flags of a create, of a list with more values than help shows, and of
// Creative Lab commands, which are not in meshy schema.
func TestFlagHelpGolden(t *testing.T) {
	for _, words := range []string{
		"image-to-3d create", "tasks list",
		"creative-lab lamp prototype create", "creative-lab lamp build create", "creative-lab lamp build list",
	} {
		t.Run(words, func(t *testing.T) {
			r := runEnv(t, map[string]string{}, append(strings.Fields(words), "--help")...)
			if r.code != 0 {
				t.Fatalf("exit %d\n%s", r.code, r.stderr)
			}
			path := filepath.Join("testdata", "help", strings.ReplaceAll(words, " ", "-")+".txt")
			if d := goldenDiff(t, path, flagSection(t, r.stdout)); d != "" {
				t.Error(d)
			}
		})
	}
}

// The help of every API command renders, and gives each flag one line with
// its allowed values and default, which take no more than a few terminal
// lines. How long the description before them is, is up to the API reference.
func TestFlagHelpOfEveryCommand(t *testing.T) {
	const maxNotes = 400
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	for i := range cat.Commands {
		c := &cat.Commands[i]
		t.Run(c.Name(), func(t *testing.T) {
			r := runEnv(t, map[string]string{}, append(slices.Clone(c.Path), "--help")...)
			if r.code != 0 {
				t.Fatalf("exit %d\n%s", r.code, r.stderr)
			}
			lines := strings.Split(flagSection(t, r.stdout), "\n")
			for _, p := range c.Params {
				n := slices.IndexFunc(lines, func(l string) bool {
					rest, ok := strings.CutPrefix(l, "      --"+p.Name)
					return ok && (strings.HasPrefix(rest, " ") || strings.HasPrefix(rest, "["))
				})
				if n < 0 {
					t.Errorf("no line for --%s", p.Name)
					continue
				}
				line := lines[n]
				notes := flagNotes(c, &p)
				if !strings.HasSuffix(line, notes) {
					t.Errorf("--%s: help does not end with%s:\n%s", p.Name, notes, line)
				}
				if len(notes) > maxNotes {
					t.Errorf("--%s: %d characters of values and default, more than %d:\n%s", p.Name, len(notes), maxNotes, notes)
				}
				if p.Required && !strings.Contains(line, "(required") {
					t.Errorf("--%s is required, and help does not say so:\n%s", p.Name, line)
				}
				scope := defaultScope(p.Description)
				enumQual, otherModeNote := enumScope(c, &p, scope, nil)
				if d, ok := p.Schema["default"]; ok && d != nil {
					if _, isList := d.([]any); !isList {
						wantDef := formatDefaultNote([]string{fmt.Sprint(d)}, scope)
						if otherModeNote != "" {
							if !strings.Contains(line, wantDef+"; "+otherModeNote+")") {
								t.Errorf("--%s: help lacks %q and %q:\n%s", p.Name, wantDef, otherModeNote, line)
							}
						} else if !strings.HasSuffix(line, wantDef+")") {
							t.Errorf("--%s: help lacks %q:\n%s", p.Name, wantDef, line)
						}
					}
				}
				enum, _ := p.Schema["enum"].([]any)
				if items, ok := p.Schema["items"].(map[string]any); ok {
					enum, _ = items["enum"].([]any)
				}
				if len(enum) == 0 {
					continue
				}
				sep := " of: "
				if enumQual != "" {
					sep = " of (for " + enumQual + "): "
				}
				_, listed, ok := strings.Cut(line, sep)
				listed, _, _ = strings.Cut(strings.TrimSuffix(listed, ")"), "; default ")
				listed, _, _ = strings.Cut(listed, "; for --mode ")
				listed, _, capped := strings.Cut(listed, " more in meshy schema ")
				if !ok || capped != (len(enum) > maxListed) {
					t.Errorf("--%s: %d values, capped %v:\n%s", p.Name, len(enum), capped, line)
				}
				if !capped {
					for _, v := range enum {
						if v != nil && !slices.Contains(strings.Split(listed, ", "), fmt.Sprint(v)) {
							t.Errorf("--%s: help lacks the value %v:\n%s", p.Name, v, line)
						}
					}
				}
			}
		})
	}
}

func TestFlagNotes(t *testing.T) {
	many := func(n int) []any {
		var vs []any
		for i := range n {
			vs = append(vs, fmt.Sprintf("v%d", i+1))
		}
		return vs
	}
	listed := "v1, v2, v3, v4, v5, v6, v7, v8, v9, v10, v11, v12, v13, v14, v15"
	api := &catalog.Command{OperationID: "createGadgetTask", Path: []string{"gadgets", "create"}}
	lab := &catalog.Command{Path: []string{"creative-lab", "gadget", "create"}}
	for name, tc := range map[string]struct {
		c        *catalog.Command
		required bool
		schema   map[string]any
		want     string
	}{
		"nothing fixed":                 {api, false, map[string]any{"type": "string"}, ""},
		"required":                      {api, true, map[string]any{"type": "string"}, " (required)"},
		"values":                        {api, false, map[string]any{"enum": []any{"a", "b"}}, " (one of: a, b)"},
		"all three":                     {api, true, map[string]any{"enum": []any{"a", "b"}, "default": "b"}, " (required; one of: a, b; default b)"},
		"numbers, as JSON decodes them": {api, false, map[string]any{"enum": []any{512.0, 1024.0}, "default": 300000.0}, " (one of: 512, 1024; default 300000)"},
		"null is no value":              {api, false, map[string]any{"enum": []any{"a", nil}, "default": nil}, " (one of: a)"},
		"an empty value":                {api, false, map[string]any{"default": ""}, ` (default "")`},
		"a boolean":                     {api, false, map[string]any{"type": "boolean", "default": false}, " (default false)"},
		"a list": {api, false, map[string]any{"type": "array", "items": map[string]any{"enum": []any{"glb", "obj"}},
			"default": []any{"glb", "obj"}}, " (any of: glb, obj; default glb, obj)"},
		"a range stays in the description": {api, false, map[string]any{"minimum": 0.0, "maximum": 10.0}, ""},
		"backquotes":                       {api, false, map[string]any{"default": "`a`"}, " (default a)"},
		"the most listed":                  {api, false, map[string]any{"enum": many(15)}, " (one of: " + listed + ")"},
		"too many": {api, false, map[string]any{"enum": many(16), "default": "v12"},
			" (one of: v1, v2, v3, v4, v5, v6, v7, v8 and 8 more in meshy schema gadgets create; default v12)"},
		"too many, not in meshy schema": {lab, false, map[string]any{"enum": many(16)}, " (one of: " + listed + ", v16)"},
	} {
		if got := flagNotes(tc.c, &catalog.Param{Required: tc.required, Schema: tc.schema}); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
	if got := flagNotes(api, &catalog.Param{Schema: map[string]any{"enum": many(16)}}, "--profile", "cn"); !strings.Contains(got, "and 8 more in meshy --profile cn schema gadgets create") {
		t.Errorf("flagNotes with site flags = %q", got)
	}
}

// Generic API help notes that flag enums and defaults come from the API
// schema and may depend on mode or other flags, points to meshy schema with
// the same site flags, and leaves request serialization and enum handling
// unchanged (omitted flags stay omitted; refine-only models still send).
func TestHelpClarifiesSchemaScopeAndKeepsSite(t *testing.T) {
	for _, words := range []string{"resize create", "text-to-3d create"} {
		r := runEnv(t, map[string]string{"MESHY_CATALOG": "embedded", "MESHY_CONFIG_DIR": t.TempDir()}, append(strings.Fields(words), "--help")...)
		if r.code != 0 {
			t.Fatalf("%s --help: exit %d\n%s", words, r.code, r.stderr)
		}
		want := "Flag values and defaults below are from the API schema and may depend on mode or other flags; full parameter descriptions and schemas: meshy schema " + words
		if !strings.Contains(r.stdout, want) {
			t.Errorf("%s --help lacks generic schema-scope note %q:\n%s", words, want, r.stdout)
		}
	}

	// Resize --origin-at qualifies its conditional default inline from the spec description.
	resizeHelp := runEnv(t, map[string]string{"MESHY_CATALOG": "embedded", "MESHY_CONFIG_DIR": t.TempDir()}, "resize", "create", "--help")
	if resizeHelp.code != 0 {
		t.Fatalf("resize create --help: exit %d\n%s", resizeHelp.code, resizeHelp.stderr)
	}
	if !strings.Contains(resizeHelp.stdout, "(one of: bottom, center; default bottom only with a size)") {
		t.Errorf("resize create --help did not qualify --origin-at conditional default inline:\n%s", resizeHelp.stdout)
	}

	// Text-to-3D --ai-model scopes its inline enum and default to one-call/preview tasks
	// and points --mode refine users to meshy schema (carrying site flags when present).
	t23dHelp := runEnv(t, map[string]string{"MESHY_CATALOG": "embedded", "MESHY_CONFIG_DIR": t.TempDir()},
		"text-to-3d", "create", "--help", "--profile", "cn", "--base-url-v2", "https://api.meshy.cn/openapi/v2")
	if t23dHelp.code != 0 {
		t.Fatalf("text-to-3d create --help: exit %d\n%s", t23dHelp.code, t23dHelp.stderr)
	}
	t23dFlat := strings.Join(strings.Fields(t23dHelp.stdout), " ")
	for _, want := range []string{
		"one of (for one-call and preview tasks): latest,",
		"default latest for one-call and preview tasks;",
		"for --mode refine see meshy --base-url-v2 https://api.meshy.cn/openapi/v2 --profile cn schema text-to-3d create)",
	} {
		if !strings.Contains(t23dFlat, want) {
			t.Errorf("text-to-3d create --help missing inline refine/mode scope %q:\n%s", want, t23dHelp.stdout)
		}
	}

	// Unqualified flags on other commands keep normal inline enums and defaults.
	i23dHelp := runEnv(t, map[string]string{"MESHY_CATALOG": "embedded", "MESHY_CONFIG_DIR": t.TempDir()}, "image-to-3d", "create", "--help")
	if i23dHelp.code != 0 {
		t.Fatalf("image-to-3d create --help: exit %d\n%s", i23dHelp.code, i23dHelp.stderr)
	}
	i23dFlat := strings.Join(strings.Fields(i23dHelp.stdout), " ")
	if !strings.Contains(i23dFlat, "(one of: latest,") || !strings.Contains(i23dFlat, "; default latest)") {
		t.Errorf("image-to-3d create --help lost normal --ai-model enum/default:\n%s", i23dHelp.stdout)
	}

	r := runEnv(t, map[string]string{"MESHY_CATALOG": "embedded", "MESHY_CONFIG_DIR": t.TempDir()},
		"tasks", "list", "--help", "--profile", "cn", "--base-url-v2", "https://api.meshy.cn/openapi/v2")
	if r.code != 0 {
		t.Fatalf("tasks list --help with site flags: exit %d\n%s", r.code, r.stderr)
	}
	wantSchema := "meshy --base-url-v2 https://api.meshy.cn/openapi/v2 --profile cn schema tasks list"
	if !strings.Contains(r.stdout, wantSchema) {
		t.Errorf("tasks list --help did not preserve site flags in schema link %q:\n%s", wantSchema, r.stdout)
	}
	if !strings.Contains(r.stdout, "more in "+wantSchema+")") {
		t.Errorf("tasks list --help did not preserve site flags in overflow enum note:\n%s", r.stdout)
	}

	// Unset flags are still omitted and refine-only models (meshy-n1) are still sent.
	dry := runEnv(t, map[string]string{"MESHY_CATALOG": "embedded", "MESHY_CONFIG_DIR": t.TempDir()},
		"text-to-3d", "create", "--mode", "refine", "--preview-task-id", "p1", "--ai-model", "meshy-n1", "--dry-run", "--format", "json")
	if dry.code != 0 {
		t.Fatalf("refine meshy-n1 --dry-run: exit %d\n%s\n%s", dry.code, dry.stdout, dry.stderr)
	}
	env := dry.envelope(t)
	if got := field(env, "result.request.body.ai_model"); got != "meshy-n1" {
		t.Errorf("refine ai_model = %v, want meshy-n1", got)
	}
	if field(env, "result.request.body.origin_at") != nil {
		t.Errorf("omitted flag leaked into body: %v", field(env, "result.request.body"))
	}
}

func TestFirstSentence(t *testing.T) {
	for in, want := range map[string]string{
		"The `mode`. Leave it out.":                    "The mode.",
		"The faces: `triangle` or\n`quad`. Not on v1.": "The faces: triangle or quad.",
		"The model\n\nto use. More.":                   "The model",
		"":                                             "",
	} {
		if got := firstSentence(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
