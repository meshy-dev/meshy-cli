package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/notifier"
	"github.com/meshy-dev/meshy-cli/internal/output"
	"github.com/meshy-dev/meshy-cli/internal/version"
	"github.com/meshy-dev/meshy-cli/skills"
)

// TestSkillsEmbedsEverySkill: every directory of skills/ with a SKILL.md is
// in the binary, file for file.
func TestSkillsEmbedsEverySkill(t *testing.T) {
	root := filepath.Join("..", "..", "skills")
	var onDisk []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if strings.Contains(rel, "/") {
			onDisk = append(onDisk, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var embedded []string
	_ = fs.WalkDir(skills.FS, ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			embedded = append(embedded, p)
		}
		return err
	})
	if !slices.Equal(onDisk, embedded) {
		t.Errorf("skills/ holds %v; the binary embeds %v: add the directory to the go:embed line in skills/embed.go", onDisk, embedded)
	}
}

type envelopeOf[T any] struct {
	OK     bool `json:"ok"`
	Result T    `json:"result"`
	Error  *struct {
		Code     string `json:"code"`
		Message  string `json:"message"`
		Hint     string `json:"hint"`
		Recovery *struct {
			Action  string `json:"action"`
			Command string `json:"command"`
		} `json:"recovery"`
	} `json:"error"`
	Warnings []output.Warning `json:"warnings"`
}

func decodeEnv[T any](t *testing.T, r run) envelopeOf[T] {
	t.Helper()
	var e envelopeOf[T]
	if err := json.Unmarshal([]byte(r.stdout), &e); err != nil {
		t.Fatalf("stdout is not an envelope (%v):\n%s\nstderr: %s", err, r.stdout, r.stderr)
	}
	return e
}

func TestSkillsList(t *testing.T) {
	r := runEnv(t, testEnv(t), "skills", "list", "--format", "json")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	e := decodeEnv[skillsListResult](t, r)
	if len(e.Result.Skills) != 1 || e.Result.Skills[0].Name != "meshy-cli" {
		t.Fatalf("skills: %+v", e.Result.Skills)
	}
	s := e.Result.Skills[0]
	if !strings.HasPrefix(s.Description, "Runs the Meshy CLI") {
		t.Errorf("description: %q", s.Description)
	}
	for _, f := range []string{"SKILL.md", "references/auth.md", "references/output.md", "references/setup.md", "references/troubleshooting.md"} {
		if !slices.Contains(s.Files, f) {
			t.Errorf("files %v lack %s", s.Files, f)
		}
	}
	if e.Result.Version != version.Version {
		t.Errorf("version %q", e.Result.Version)
	}
}

func TestSkillsRead(t *testing.T) {
	want, err := os.ReadFile(filepath.Join("..", "..", "skills", "meshy-cli", "references", "auth.md"))
	if err != nil {
		t.Fatal(err)
	}
	r := runEnv(t, testEnv(t), "skills", "read", "meshy-cli/references/auth.md", "--format", "json")
	e := decodeEnv[skillReadResult](t, r)
	if r.code != 0 || e.Result.Skill != "meshy-cli" || e.Result.Path != "references/auth.md" || e.Result.Content != string(want) {
		t.Fatalf("exit %d, result %s/%s (%d bytes, want %d)", r.code, e.Result.Skill, e.Result.Path, len(e.Result.Content), len(want))
	}

	// The skill alone is its SKILL.md; a person at a terminal gets the file.
	entry, _ := os.ReadFile(filepath.Join("..", "..", "skills", "meshy-cli", "SKILL.md"))
	r = runEnv(t, testEnv(t), "skills", "read", "meshy-cli", "--format", "pretty")
	if r.code != 0 || r.stdout != string(entry) {
		t.Fatalf("pretty: exit %d, %d bytes of stdout, want the %d bytes of SKILL.md", r.code, len(r.stdout), len(entry))
	}

	for _, arg := range []string{"nope", "meshy-cli/references/nope.md", "meshy-cli/../go.mod", "meshy-cli/references"} {
		r := runEnv(t, testEnv(t), "skills", "read", arg, "--format", "json")
		if e := decodeEnv[any](t, r); r.code != 2 || e.Error == nil || e.Error.Code != "usage" {
			t.Errorf("%s: exit %d, %s", arg, r.code, r.stdout)
		}
	}
}

// fakeTools stands in for npx and npm: it records each call and answers
// from the scripted replies, keyed by the call's first words.
type fakeTools struct {
	calls   []string
	replies map[string]toolReply
	missing []string // programs not on PATH
	// interrupt, when set, is the call during which the user presses
	// Ctrl-C: cancel is called and the call ends as a killed one does.
	interrupt string
	cancel    context.CancelFunc
}

type toolReply struct {
	code   int
	stdout string
	err    error
}

func (f *fakeTools) install(t *testing.T) {
	t.Helper()
	origLook, origRun := lookPath, runTool
	t.Cleanup(func() { lookPath, runTool = origLook, origRun })
	lookPath = func(name string) (string, error) {
		if slices.Contains(f.missing, name) {
			return "", errors.New("not found")
		}
		return "/fake/" + name, nil
	}
	runTool = func(_ context.Context, name string, args []string, stdout, _ io.Writer) (int, error) {
		call := filepath.Base(name) + " " + strings.Join(args, " ")
		f.calls = append(f.calls, call)
		if f.interrupt != "" && strings.HasPrefix(call, f.interrupt) {
			f.cancel()
			return -1, context.Canceled
		}
		for prefix, r := range f.replies {
			if strings.HasPrefix(call, prefix) {
				_, _ = io.WriteString(stdout, r.stdout)
				return r.code, r.err
			}
		}
		return 0, nil
	}
}

func setVersion(t *testing.T, v string) {
	t.Helper()
	orig := version.Version
	t.Cleanup(func() { version.Version = orig })
	version.Version = v
}

const (
	npxList = "npx --yes skills@1 ls -g --json"
	// addCLI and add3D are the commands to run by hand; addCLIRun and add3DRun
	// what the CLI runs, with the installer's --json.
	addCLI    = "npx --yes skills@1 add https://github.com/meshy-dev/meshy-cli/tree/v1.1.0/skills/meshy-cli -g -y"
	add3D     = "npx --yes skills@1 add meshy-dev/meshy-3d-agent -g -y"
	addCLIRun = addCLI + " --json"
	add3DRun  = add3D + " --json"
	npmRoot   = "npm root -g"
)

func TestSkillsInstall(t *testing.T) {
	setVersion(t, "1.1.0")

	t.Run("installs what is missing", func(t *testing.T) {
		f := &fakeTools{replies: map[string]toolReply{npxList: {stdout: `[{"name":"meshy-cli","scope":"global"}]`}}}
		f.install(t)
		r := runEnv(t, testEnv(t), "skills", "install", "--format", "json")
		e := decodeEnv[skillsInstallResult](t, r)
		if r.code != 0 || !e.OK {
			t.Fatalf("exit %d: %s", r.code, r.stdout)
		}
		if want := []string{npxList, add3DRun}; !slices.Equal(f.calls, want) {
			t.Errorf("calls %q, want %q", f.calls, want)
		}
		if got := statuses(e.Result.Sources); !slices.Equal(got, []string{"already_installed", "installed"}) {
			t.Errorf("statuses %v", got)
		}
		if strings.Contains(r.stdout, "Installing") || !strings.Contains(r.stderr, "Installing meshy-3d-generation, meshy-3d-printing") {
			t.Errorf("progress belongs on stderr; stdout %q, stderr %q", r.stdout, r.stderr)
		}
	})

	t.Run("nothing to do when all are installed", func(t *testing.T) {
		f := &fakeTools{replies: map[string]toolReply{npxList: {stdout: `[{"name":"meshy-cli"},{"name":"meshy-3d-generation"},{"name":"meshy-3d-printing"}]`}}}
		f.install(t)
		r := runEnv(t, testEnv(t), "skills", "install", "--format", "json")
		e := decodeEnv[skillsInstallResult](t, r)
		if r.code != 0 || len(f.calls) != 1 || !slices.Equal(statuses(e.Result.Sources), []string{"already_installed", "already_installed"}) {
			t.Fatalf("exit %d, calls %q, %s", r.code, f.calls, r.stdout)
		}
	})

	t.Run("cli skill only", func(t *testing.T) {
		f := &fakeTools{replies: map[string]toolReply{npxList: {stdout: `[]`}}}
		f.install(t)
		r := runEnv(t, testEnv(t), "skills", "install", "--cli-skill-only", "--format", "json")
		e := decodeEnv[skillsInstallResult](t, r)
		if r.code != 0 || !slices.Equal(f.calls, []string{npxList, addCLIRun}) || len(e.Result.Sources) != 1 {
			t.Fatalf("exit %d, calls %q, %s", r.code, f.calls, r.stdout)
		}
	})

	t.Run("a failed install says how to do it by hand", func(t *testing.T) {
		f := &fakeTools{replies: map[string]toolReply{npxList: {stdout: `[]`}, add3D: {code: 1}}}
		f.install(t)
		r := runEnv(t, testEnv(t), "skills", "install", "--format", "json")
		e := decodeEnv[skillsInstallResult](t, r)
		if r.code != 11 || e.OK || e.Error.Code != "local_io" {
			t.Fatalf("exit %d: %s", r.code, r.stdout)
		}
		if !slices.Equal(statuses(e.Result.Sources), []string{"installed", "failed"}) {
			t.Errorf("statuses %v", statuses(e.Result.Sources))
		}
		if e.Error.Recovery == nil || e.Error.Recovery.Command != add3D || !strings.Contains(e.Error.Hint, add3D) || strings.Contains(e.Error.Hint, addCLI) {
			t.Errorf("recovery %+v, hint %q", e.Error.Recovery, e.Error.Hint)
		}
	})

	t.Run("an unreadable list installs every source", func(t *testing.T) {
		// A list from a run that failed is not trusted, even one that parses.
		f := &fakeTools{replies: map[string]toolReply{npxList: {code: 1, stdout: `[{"name":"meshy-cli"},{"name":"meshy-3d-generation"},{"name":"meshy-3d-printing"}]`}}}
		f.install(t)
		r := runEnv(t, testEnv(t), "skills", "install", "--format", "json")
		if r.code != 0 || !slices.Equal(f.calls, []string{npxList, addCLIRun, add3DRun}) || !strings.Contains(r.stdout, "installed_skills_unknown") {
			t.Fatalf("exit %d, calls %q, %s", r.code, f.calls, r.stdout)
		}
	})

	t.Run("no npx", func(t *testing.T) {
		f := &fakeTools{missing: []string{"npx"}}
		f.install(t)
		r := runEnv(t, testEnv(t), "skills", "install", "--format", "json")
		e := decodeEnv[skillsInstallResult](t, r)
		if r.code != 5 || e.Error.Code != "not_found" || len(f.calls) != 0 || !strings.Contains(e.Error.Hint, "Node.js") {
			t.Fatalf("exit %d, calls %q, %s", r.code, f.calls, r.stdout)
		}
	})

	t.Run("a skill missing from disk is installed again", func(t *testing.T) {
		f := &fakeTools{replies: map[string]toolReply{npxList: {stdout: `[{"name":"meshy-cli","path":null,"status":"missing"},{"name":"meshy-3d-generation","status":"ok"},{"name":"meshy-3d-printing"}]`}}}
		f.install(t)
		r := runEnv(t, testEnv(t), "skills", "install", "--format", "json")
		e := decodeEnv[skillsInstallResult](t, r)
		if r.code != 0 || !slices.Equal(f.calls, []string{npxList, addCLIRun}) || !slices.Equal(statuses(e.Result.Sources), []string{"installed", "already_installed"}) {
			t.Fatalf("exit %d, calls %q, %s", r.code, f.calls, r.stdout)
		}
	})

	t.Run("a skill the installer skipped is a failure", func(t *testing.T) {
		report := `[{"name":"meshy-cli","status":"skipped","reason":"Conflicts with a category directory"}]`
		f := &fakeTools{replies: map[string]toolReply{npxList: {stdout: `[]`}, addCLI: {code: 1, stdout: report}}}
		f.install(t)
		r := runEnv(t, testEnv(t), "skills", "install", "--cli-skill-only", "--format", "json")
		e := decodeEnv[skillsInstallResult](t, r)
		if r.code != 11 || e.Error.Code != "local_io" || !slices.Equal(statuses(e.Result.Sources), []string{"failed"}) || e.Error.Recovery.Command != addCLI {
			t.Fatalf("exit %d: %s", r.code, r.stdout)
		}
		if strings.Contains(r.stdout, "Conflicts") || !strings.Contains(r.stderr, "Conflicts with a category directory") {
			t.Errorf("the installer's report belongs on stderr; stdout %q, stderr %q", r.stdout, r.stderr)
		}
	})

	t.Run("an unreadable list, then a failure, keeps the warning", func(t *testing.T) {
		f := &fakeTools{replies: map[string]toolReply{npxList: {code: 7}, add3D: {code: 1}}}
		f.install(t)
		r := runEnv(t, testEnv(t), "skills", "install", "--format", "json")
		e := decodeEnv[skillsInstallResult](t, r)
		if r.code != 11 || len(e.Warnings) != 1 || e.Warnings[0].Code != "installed_skills_unknown" {
			t.Fatalf("exit %d: %s", r.code, r.stdout)
		}
	})

	t.Run("Ctrl-C stops before the next source", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f := &fakeTools{replies: map[string]toolReply{npxList: {stdout: `[]`}}, interrupt: addCLI, cancel: cancel}
		f.install(t)
		r := runUnder(ctx, testEnv(t), "skills", "install", "--format", "json")
		e := decodeEnv[skillsInstallResult](t, r)
		if r.code != 130 || e.Error.Code != "interrupted" || slices.Contains(f.calls, add3DRun) {
			t.Fatalf("exit %d, calls %q, %s", r.code, f.calls, r.stdout)
		}
		if got := statuses(e.Result.Sources); !slices.Equal(got, []string{"failed", ""}) {
			t.Errorf("statuses %v", got)
		}
	})

	t.Run("Ctrl-C while listing installs nothing", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f := &fakeTools{interrupt: npxList, cancel: cancel}
		f.install(t)
		r := runUnder(ctx, testEnv(t), "skills", "install", "--format", "json")
		if r.code != 130 || len(f.calls) != 1 || strings.Contains(r.stderr, "Installing") {
			t.Fatalf("exit %d, calls %q, stderr %q", r.code, f.calls, r.stderr)
		}
	})

	t.Run("a development build installs the default branch", func(t *testing.T) {
		setVersion(t, "0.0.0-dev")
		f := &fakeTools{replies: map[string]toolReply{npxList: {stdout: `[]`}}}
		f.install(t)
		r := runEnv(t, testEnv(t), "skills", "install", "--cli-skill-only", "--format", "json")
		if r.code != 0 || !slices.Contains(f.calls, "npx --yes skills@1 add meshy-dev/meshy-cli -g -y --json") {
			t.Fatalf("exit %d, calls %q", r.code, f.calls)
		}
	})
}

func statuses(sources []skillSource) []string {
	var out []string
	for _, s := range sources {
		out = append(out, s.Status)
	}
	return out
}

func TestInstall(t *testing.T) {
	setVersion(t, "1.1.0")
	allSkills := toolReply{stdout: `[{"name":"meshy-cli"},{"name":"meshy-3d-generation"},{"name":"meshy-3d-printing"}]`}
	withPackage := func(t *testing.T, pkg string) map[string]string {
		env := testEnv(t)
		env[notifier.PackageEnv] = pkg
		return env
	}

	cases := []struct {
		name     string
		pkg      string
		globals  map[string]string // package → version in npm's global node_modules
		wantCall string            // the npm install it runs, or ""
		want     cliInstall
	}{
		{"not installed", "meshy-cli", map[string]string{"npm": "11.0.0"}, "npm install -g meshy-cli@1.1.0",
			cliInstall{Package: "meshy-cli", Version: "1.1.0", Status: "installed", Command: "npm install -g meshy-cli@1.1.0"}},
		{"this version", "meshy-cli", map[string]string{"meshy-cli": "1.1.0"}, "",
			cliInstall{Package: "meshy-cli", Version: "1.1.0", Status: "already_installed", InstalledVersion: "1.1.0"}},
		{"a later version", "meshy-cli", map[string]string{"meshy-cli": "1.2.0"}, "",
			cliInstall{Package: "meshy-cli", Version: "1.1.0", Status: "already_installed", InstalledVersion: "1.2.0"}},
		{"an older version", "meshy-cli", map[string]string{"meshy-cli": "1.0.1"}, "npm install -g meshy-cli@1.1.0",
			cliInstall{Package: "meshy-cli", Version: "1.1.0", Status: "installed", InstalledVersion: "1.0.1", Command: "npm install -g meshy-cli@1.1.0"}},
		{"the other package, older", "meshy-cli", map[string]string{"@meshy-ai/cli": "1.0.1"}, "npm install -g @meshy-ai/cli@1.1.0",
			cliInstall{Package: "@meshy-ai/cli", Version: "1.1.0", Status: "installed", InstalledVersion: "1.0.1", Command: "npm install -g @meshy-ai/cli@1.1.0"}},
		{"the other package, this version", "@meshy-ai/cli", map[string]string{"meshy-cli": "1.1.0"}, "",
			cliInstall{Package: "meshy-cli", Version: "1.1.0", Status: "already_installed", InstalledVersion: "1.1.0"}},
		{"a prerelease of this version", "meshy-cli", map[string]string{"meshy-cli": "1.1.0-beta.1"}, "npm install -g meshy-cli@1.1.0",
			cliInstall{Package: "meshy-cli", Version: "1.1.0", Status: "installed", InstalledVersion: "1.1.0-beta.1", Command: "npm install -g meshy-cli@1.1.0"}},
		{"not started by npm", "", nil, "",
			cliInstall{Version: "1.1.0", Status: "skipped", Reason: "this binary was not started by the npm package; it is the installed CLI"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeTools{replies: map[string]toolReply{npxList: allSkills, npmRoot: globalRoot(t, c.globals)}}
			f.install(t)
			r := runEnv(t, withPackage(t, c.pkg), "install", "--format", "json")
			e := decodeEnv[installResult](t, r)
			if r.code != 0 {
				t.Fatalf("exit %d: %s", r.code, r.stdout)
			}
			if e.Result.CLI != c.want {
				t.Errorf("cli %+v, want %+v", e.Result.CLI, c.want)
			}
			if want := slices.DeleteFunc([]string{c.wantCall}, func(s string) bool { return s == "" }); !slices.Equal(npmInstalls(f), want) {
				t.Errorf("npm installs %q, want %q", npmInstalls(f), want)
			}
			if e.Result.Skills == nil || !slices.Equal(statuses(e.Result.Skills.Sources), []string{"already_installed", "already_installed"}) {
				t.Errorf("skills %+v", e.Result.Skills)
			}
		})
	}

	t.Run("a prefix npm has not installed anything in yet", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "lib", "node_modules")
		f := &fakeTools{replies: map[string]toolReply{npxList: allSkills, npmRoot: {stdout: missing + "\n"}}}
		f.install(t)
		r := runEnv(t, withPackage(t, "meshy-cli"), "install", "--format", "json")
		e := decodeEnv[installResult](t, r)
		if r.code != 0 || e.Result.CLI.Status != "installed" || !slices.Equal(npmInstalls(f), []string{"npm install -g meshy-cli@1.1.0"}) {
			t.Fatalf("exit %d, calls %q, %s", r.code, f.calls, r.stdout)
		}
	})

	t.Run("what npm has installed decides, when it is known", func(t *testing.T) {
		for _, c := range []struct {
			name     string
			globals  map[string]string
			status   string
			wantCall string
		}{
			{"an empty package directory is not an install", map[string]string{"meshy-cli": emptyDir}, "installed", "npm install -g meshy-cli@1.1.0"},
			{"a later version beside an empty directory", map[string]string{"meshy-cli": "1.2.0", "@meshy-ai/cli": emptyDir}, "already_installed", ""},
			{"a later version beside an unreadable one", map[string]string{"@meshy-ai/cli": "1.2.0", "meshy-cli": noManifest}, "already_installed", ""},
			{"a later version beside one npm does not read", map[string]string{"@meshy-ai/cli": "1.2.0", "meshy-cli": "not-a-version"}, "already_installed", ""},
			{"a later version with build metadata", map[string]string{"meshy-cli": "1.2.0+build.1"}, "already_installed", ""},
		} {
			t.Run(c.name, func(t *testing.T) {
				f := &fakeTools{replies: map[string]toolReply{npxList: allSkills, npmRoot: globalRoot(t, c.globals)}}
				f.install(t)
				r := runEnv(t, withPackage(t, "meshy-cli"), "install", "--format", "json")
				e := decodeEnv[installResult](t, r)
				if r.code != 0 || e.Result.CLI.Status != c.status {
					t.Fatalf("exit %d: %s", r.code, r.stdout)
				}
				if want := slices.DeleteFunc([]string{c.wantCall}, func(s string) bool { return s == "" }); !slices.Equal(npmInstalls(f), want) {
					t.Errorf("npm installs %q, want %q", npmInstalls(f), want)
				}
			})
		}
	})

	t.Run("what npm has installed cannot be told: nothing is written", func(t *testing.T) {
		for _, c := range []struct {
			name   string
			reply  func(*testing.T) toolReply
			reason string
		}{
			{"npm root fails", func(*testing.T) toolReply { return toolReply{code: 1} }, "npm root -g exited 1"},
			{"files but no package.json", func(t *testing.T) toolReply { return globalRoot(t, map[string]string{"meshy-cli": noManifest}) }, "package.json"},
			{"no version in package.json", func(t *testing.T) toolReply { return globalRoot(t, map[string]string{"meshy-cli": ""}) }, "package.json"},
			{"a version npm does not read", func(t *testing.T) toolReply { return globalRoot(t, map[string]string{"meshy-cli": "not-a-version"}) }, "npm does not read as one"},
			{"an older one beside an unreadable one", func(t *testing.T) toolReply {
				return globalRoot(t, map[string]string{"@meshy-ai/cli": "1.0.1", "meshy-cli": noManifest})
			}, "package.json"},
		} {
			t.Run(c.name, func(t *testing.T) {
				f := &fakeTools{replies: map[string]toolReply{npxList: allSkills, npmRoot: c.reply(t)}}
				f.install(t)
				r := runEnv(t, withPackage(t, "meshy-cli"), "install", "--format", "json")
				e := decodeEnv[installResult](t, r)
				if r.code != 11 || e.Result.CLI.Status != "failed" || e.Result.CLI.Command != "" || !strings.Contains(e.Result.CLI.Reason, c.reason) || e.Result.Skills == nil {
					t.Fatalf("exit %d: %s", r.code, r.stdout)
				}
				if len(npmInstalls(f)) != 0 || e.Error.Recovery != nil || strings.Contains(e.Error.Hint, "npm install -g") || !strings.Contains(e.Error.Hint, "npm exec --yes --package=meshy-cli@1.1.0 -- meshy") {
					t.Errorf("calls %q, recovery %+v, hint %q", f.calls, e.Error.Recovery, e.Error.Hint)
				}
			})
		}
	})

	t.Run("an unknown CLI and a failed skill: the skill's command is the recovery", func(t *testing.T) {
		f := &fakeTools{replies: map[string]toolReply{npxList: {stdout: `[]`}, npmRoot: {code: 1}, addCLI: {code: 1}}}
		f.install(t)
		r := runEnv(t, withPackage(t, "meshy-cli"), "install", "--format", "json")
		e := decodeEnv[installResult](t, r)
		if r.code != 11 || e.Error.Recovery == nil || e.Error.Recovery.Command != addCLI || !strings.Contains(e.Error.Hint, addCLI) {
			t.Fatalf("exit %d: %s", r.code, r.stdout)
		}
	})

	t.Run("a later prerelease is not downgraded", func(t *testing.T) {
		setVersion(t, "1.1.0-beta.2")
		f := &fakeTools{replies: map[string]toolReply{npxList: allSkills, npmRoot: globalRoot(t, map[string]string{"meshy-cli": "1.1.0-beta.10"})}}
		f.install(t)
		r := runEnv(t, withPackage(t, "meshy-cli"), "install", "--format", "json")
		e := decodeEnv[installResult](t, r)
		if r.code != 0 || e.Result.CLI.Status != "already_installed" || len(npmInstalls(f)) != 0 {
			t.Fatalf("exit %d, npm installs %q: %s", r.code, npmInstalls(f), r.stdout)
		}
	})

	t.Run("no npm and no npx: not_found", func(t *testing.T) {
		f := &fakeTools{missing: []string{"npm", "npx"}}
		f.install(t)
		r := runEnv(t, withPackage(t, "meshy-cli"), "install", "--format", "json")
		e := decodeEnv[installResult](t, r)
		if r.code != 5 || e.Error.Code != "not_found" || e.Result.CLI.Status != "failed" || !strings.Contains(e.Error.Message, "npx is not on PATH") || !strings.Contains(e.Error.Message, "npm is not on PATH") {
			t.Fatalf("exit %d: %s", r.code, r.stdout)
		}
		if strings.Contains(e.Error.Hint, "npm exec") || !strings.Contains(e.Error.Hint, "Node.js") {
			t.Errorf("hint %q", e.Error.Hint)
		}
	})

	t.Run("a failed npm install and no npx: not_found, both commands in the hint", func(t *testing.T) {
		f := &fakeTools{missing: []string{"npx"}, replies: map[string]toolReply{npmRoot: globalRoot(t, nil), "npm install -g meshy-cli@1.1.0": {code: 1}}}
		f.install(t)
		r := runEnv(t, withPackage(t, "meshy-cli"), "install", "--format", "json")
		e := decodeEnv[installResult](t, r)
		if r.code != 5 || e.Error.Code != "not_found" || !strings.Contains(e.Error.Hint, "npm install -g meshy-cli@1.1.0") || !strings.Contains(e.Error.Hint, addCLI) || strings.Contains(e.Error.Hint, "npm exec") {
			t.Fatalf("exit %d: %s", r.code, r.stdout)
		}
	})

	t.Run("a development build installs no CLI", func(t *testing.T) {
		setVersion(t, "0.0.0-dev")
		f := &fakeTools{replies: map[string]toolReply{npxList: allSkills}}
		f.install(t)
		r := runEnv(t, withPackage(t, "meshy-cli"), "install", "--format", "json")
		e := decodeEnv[installResult](t, r)
		if r.code != 0 || e.Result.CLI.Status != "skipped" || slices.ContainsFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, "npm") }) {
			t.Fatalf("exit %d, calls %q, %s", r.code, f.calls, r.stdout)
		}
	})

	t.Run("a failed npm install still installs the skills, then fails", func(t *testing.T) {
		f := &fakeTools{replies: map[string]toolReply{npxList: {stdout: `[]`}, npmRoot: globalRoot(t, nil), "npm install": {code: 243}}}
		f.install(t)
		r := runEnv(t, withPackage(t, "meshy-cli"), "install", "--format", "json")
		e := decodeEnv[installResult](t, r)
		if r.code != 11 || e.Error.Code != "local_io" || e.Result.CLI.Status != "failed" || *e.Result.CLI.ExitCode != 243 {
			t.Fatalf("exit %d: %s", r.code, r.stdout)
		}
		if !slices.Equal(statuses(e.Result.Skills.Sources), []string{"installed", "installed"}) {
			t.Errorf("skills %v", statuses(e.Result.Skills.Sources))
		}
		if e.Error.Recovery.Command != "npm install -g meshy-cli@1.1.0" || !strings.Contains(e.Error.Hint, "npm exec --yes --package=meshy-cli@1.1.0 -- meshy") {
			t.Errorf("recovery %+v, hint %q", e.Error.Recovery, e.Error.Hint)
		}
	})

	t.Run("no npm still installs the skills, then fails", func(t *testing.T) {
		f := &fakeTools{replies: map[string]toolReply{npxList: allSkills}, missing: []string{"npm"}}
		f.install(t)
		r := runEnv(t, withPackage(t, "meshy-cli"), "install", "--format", "json")
		e := decodeEnv[installResult](t, r)
		if r.code != 11 || e.Error.Code != "local_io" || e.Result.CLI.Status != "failed" || !strings.HasPrefix(e.Result.CLI.Reason, "npm is not on PATH") {
			t.Fatalf("exit %d: %s", r.code, r.stdout)
		}
		if e.Error.Recovery != nil || e.Result.CLI.Command != "" || e.Result.Skills == nil {
			t.Errorf("recovery %+v, cli %+v, skills %+v", e.Error.Recovery, e.Result.CLI, e.Result.Skills)
		}
	})

	t.Run("an npm failure and a skills failure: every step tried, both commands given", func(t *testing.T) {
		f := &fakeTools{replies: map[string]toolReply{npxList: {code: 7}, npmRoot: globalRoot(t, nil), "npm install": {code: 1}, addCLI: {code: 1}}}
		f.install(t)
		r := runEnv(t, withPackage(t, "meshy-cli"), "install", "--format", "json")
		e := decodeEnv[installResult](t, r)
		if r.code != 11 || e.Error.Code != "local_io" || !slices.Contains(f.calls, add3DRun) {
			t.Fatalf("exit %d, calls %q, %s", r.code, f.calls, r.stdout)
		}
		if !slices.Equal(statuses(e.Result.Skills.Sources), []string{"failed", "installed"}) {
			t.Errorf("skills %v", statuses(e.Result.Skills.Sources))
		}
		npmCmd := "npm install -g meshy-cli@1.1.0"
		if e.Error.Recovery.Command != npmCmd || !strings.Contains(e.Error.Hint, npmCmd) || !strings.Contains(e.Error.Hint, addCLI) || strings.Contains(e.Error.Hint, add3D) {
			t.Errorf("recovery %+v, hint %q", e.Error.Recovery, e.Error.Hint)
		}
		if len(e.Warnings) != 1 || e.Warnings[0].Code != "installed_skills_unknown" {
			t.Errorf("warnings %+v", e.Warnings)
		}
	})

	t.Run("Ctrl-C during the npm install installs no skills", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f := &fakeTools{replies: map[string]toolReply{npmRoot: globalRoot(t, nil)}, interrupt: "npm install", cancel: cancel}
		f.install(t)
		r := runUnder(ctx, withPackage(t, "meshy-cli"), "install", "--format", "json")
		e := decodeEnv[installResult](t, r)
		if r.code != 130 || e.Error.Code != "interrupted" || e.Result.CLI.Status != "failed" || e.Result.Skills != nil {
			t.Fatalf("exit %d: %s", r.code, r.stdout)
		}
		if slices.ContainsFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, "npx") }) {
			t.Errorf("calls %q", f.calls)
		}
	})

	t.Run("cli skill only", func(t *testing.T) {
		f := &fakeTools{replies: map[string]toolReply{npxList: {stdout: `[]`}, npmRoot: globalRoot(t, map[string]string{"meshy-cli": "1.1.0"})}}
		f.install(t)
		r := runEnv(t, withPackage(t, "meshy-cli"), "install", "--cli-skill-only", "--format", "json")
		e := decodeEnv[installResult](t, r)
		if r.code != 0 || len(e.Result.Skills.Sources) != 1 || !slices.Contains(f.calls, addCLIRun) || slices.Contains(f.calls, add3DRun) {
			t.Fatalf("exit %d, calls %q, %s", r.code, f.calls, r.stdout)
		}
	})
}

// Package layouts for globalRoot besides a version: an empty directory, and
// files with no package.json.
const (
	emptyDir   = "(empty)"
	noManifest = "(no package.json)"
)

// globalRoot is npm's global node_modules holding the packages given, each
// with a package.json of that version (one without a version when it is
// ""), or laid out as emptyDir or noManifest say, as the reply of npm root
// -g.
func globalRoot(t *testing.T, pkgs map[string]string) toolReply {
	t.Helper()
	root := filepath.Join(t.TempDir(), "lib", "node_modules")
	for name, v := range pkgs {
		dir := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		switch v {
		case emptyDir:
			continue
		case noManifest:
			if err := os.WriteFile(filepath.Join(dir, "index.js"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		body := fmt.Sprintf(`{"name":%q,"version":%q}`, name, v)
		if v == "" {
			body = fmt.Sprintf(`{"name":%q}`, name)
		}
		if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	return toolReply{stdout: root + "\n"}
}

// npmInstalls are the npm install calls f saw.
func npmInstalls(f *fakeTools) []string {
	var out []string
	for _, call := range f.calls {
		if strings.HasPrefix(call, "npm install") {
			out = append(out, call)
		}
	}
	return out
}

func TestCompareVersions(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"1.0.1", "1.1.0", -1},
		{"1.1.0", "1.1.0", 0},
		{"1.2.0", "1.1.0", 1},
		{"1.10.0", "1.9.0", 1}, // numbers, not text
		{"1.99999999999999999999.0", "1.2.0", 1},
		{"1.1.0-beta.1", "1.1.0", -1}, // a prerelease comes before its release
		{"1.1.0", "1.1.0-beta.1", 1},
		{"1.1.0-beta.1", "1.1.0-beta.2", -1},
		{"1.1.0-beta.10", "1.1.0-beta.2", 1}, // numeric identifiers by value
		{"1.1.0-1", "1.1.0-alpha", -1},       // numbers before words
		{"1.1.0-1", "1.1.0--x", -1},          // even a word ASCII puts first
		{"1.1.0-alpha", "1.1.0-alpha.1", -1}, // the shorter list first
		{"1.1.0-beta", "1.1.0-rc", -1},
		{"1.2.0+build.1", "1.1.0", 1}, // build metadata is ignored
		{"1.2.0+build.1", "1.2.0", 0},
		{"v1.2.0", "1.2.0", 0},
	} {
		if got, ok := compareVersions(c.a, c.b); !ok || got != c.want {
			t.Errorf("compareVersions(%q, %q) = %d, %v; want %d", c.a, c.b, got, ok, c.want)
		}
	}
	for _, v := range []string{"", "junk", "not-a-version", "1.1", "01.1.0", "1.1.0-", "1.1.0-01", "1.1.0+"} {
		if _, ok := compareVersions(v, "1.1.0"); ok {
			t.Errorf("compareVersions(%q, 1.1.0) reads it as a version", v)
		}
	}
	for v, want := range map[string]bool{"1.1.0": true, "1.1.0-beta.1": true, "0.0.0-dev": false, "v1.1.0": false, "1.1.0+build.1": false, "junk": false} {
		if got := isRelease(v); got != want {
			t.Errorf("isRelease(%q) = %v", v, got)
		}
	}
}

// testEnv is a fresh configuration directory and the embedded catalog, with
// no credential.
// runUnder runs the CLI as runEnv does, under ctx.
func runUnder(ctx context.Context, env map[string]string, args ...string) run {
	var out, errOut bytes.Buffer
	code := Execute(ctx, Options{
		Args:   args,
		Stdout: &out,
		Stderr: &errOut,
		Getenv: func(k string) string { return env[k] },
	})
	return run{code, out.String(), errOut.String()}
}

func testEnv(t *testing.T) map[string]string {
	t.Helper()
	return map[string]string{
		"MESHY_CONFIG_DIR": t.TempDir(),
		"MESHY_CATALOG":    "embedded",
		"MESHY_KEYRING":    "file",
	}
}
