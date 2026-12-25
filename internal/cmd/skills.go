package cmd

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	osexec "os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v3"

	"github.com/meshy-dev/meshy-cli/internal/notifier"
	"github.com/meshy-dev/meshy-cli/internal/output"
	"github.com/meshy-dev/meshy-cli/internal/version"
	"github.com/meshy-dev/meshy-cli/skills"
)

// The agent skills (D-110). The binary carries the skills of this
// repository (skills.FS), so `skills list` and `skills read` work wherever
// the binary runs and always match its version. `skills install` and
// `install` put skills into the agents' own skill directories with the open
// skills installer, run through npx.

// skillsInstaller is the installer's npm package, pinned to its major
// version: its command line is what these commands depend on.
const skillsInstaller = "skills@1"

// cliSkillRepo and skillRepos: the repositories whose skills are installed,
// with the skills each holds. A repository whose skills are all installed
// already is left alone.
const cliSkillRepo = "meshy-dev/meshy-cli"

var skillRepos = []skillRepo{
	{repo: cliSkillRepo, skills: []string{"meshy-cli"}},
	{repo: "meshy-dev/meshy-3d-agent", skills: []string{"meshy-3d-generation", "meshy-3d-printing"}},
}

type skillRepo struct {
	repo   string
	skills []string
}

// lookPath and runTool find and run the programs the install commands use
// (npx, npm); tests replace them. runTool returns the program's exit code,
// and an error only when it could not be run or was stopped.
var (
	lookPath = osexec.LookPath
	runTool  = func(ctx context.Context, name string, args []string, stdout, stderr io.Writer) (int, error) {
		c := osexec.CommandContext(ctx, name, args...)
		c.Stdout, c.Stderr = childStream(stdout), childStream(stderr)
		err := c.Run()
		if exit, ok := errors.AsType[*osexec.ExitError](err); ok && ctx.Err() == nil {
			return exit.ExitCode(), nil
		}
		if err != nil {
			return -1, err
		}
		return 0, nil
	}
)

func newSkillsCommand() *cobra.Command {
	c := &cobra.Command{
		Use:   "skills",
		Short: "The agent skills this CLI carries: list, read, install",
		Long: "Agent skills teach an AI agent to use Meshy: meshy-cli how to run this CLI, and the\n" +
			"3D skills in meshy-dev/meshy-3d-agent how to make models and prints with it. This\n" +
			"binary carries the meshy-cli skill as written for its own version: list and read it\n" +
			"here, with no skills directory needed. install puts the skills into your agents'\n" +
			"skill directories.",
	}
	c.AddCommand(newSkillsListCommand(), newSkillsReadCommand(), newSkillsInstallCommand())
	return c
}

type skillInfo struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Files       []string `json:"files"`
}

type skillsListResult struct {
	// Version is the CLI's, which the skills were written for.
	Version string      `json:"version"`
	Skills  []skillInfo `json:"skills"`
}

func newSkillsListCommand() *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Short:   "List the skills this CLI carries, with their files",
		Example: "  meshy skills list",
		Args:    cobra.NoArgs,
		RunE: RunE(func(context.Context, *Invocation, []string) (any, []output.Warning, error) {
			list, err := embeddedSkills()
			if err != nil {
				return nil, nil, err
			}
			return skillsListResult{Version: version.Version, Skills: list}, nil, nil
		}),
	}
}

// embeddedSkills lists the skills the binary carries, by name.
func embeddedSkills() ([]skillInfo, error) {
	dirs, err := fs.ReadDir(skills.FS, ".")
	if err != nil {
		return nil, err
	}
	var out []skillInfo
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		info := skillInfo{Name: d.Name(), Files: []string{}}
		err := fs.WalkDir(skills.FS, d.Name(), func(p string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() {
				return err
			}
			info.Files = append(info.Files, strings.TrimPrefix(p, d.Name()+"/"))
			return nil
		})
		if err != nil {
			return nil, err
		}
		text, err := fs.ReadFile(skills.FS, d.Name()+"/SKILL.md")
		if err != nil {
			return nil, err
		}
		info.Description = skillDescription(text)
		out = append(out, info)
	}
	return out, nil
}

// skillDescription is the description in a SKILL.md's frontmatter.
func skillDescription(text []byte) string {
	rest, ok := bytes.CutPrefix(text, []byte("---\n"))
	front, _, ok2 := bytes.Cut(rest, []byte("\n---\n"))
	if !ok || !ok2 {
		return ""
	}
	var meta struct {
		Description string `yaml:"description"`
	}
	_ = yaml.Unmarshal(front, &meta)
	return meta.Description
}

type skillReadResult struct {
	Skill   string `json:"skill"`
	Path    string `json:"path"`
	Content string `json:"content"`
}

func newSkillsReadCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "read <skill>[/<path>]",
		Short: "Print one file of a skill this CLI carries (its SKILL.md by default)",
		Long: "Print a skill's SKILL.md, or another of its files, as this binary carries it. A link\n" +
			"in a skill, such as references/auth.md, is read as <skill>/references/auth.md. On a\n" +
			"terminal the file is printed as it is; otherwise the envelope's result.content holds it.",
		Example: "  meshy skills read meshy-cli\n  meshy skills read meshy-cli/references/auth.md",
		Args:    cobra.ExactArgs(1),
		RunE: RunE(func(_ context.Context, inv *Invocation, args []string) (any, []output.Warning, error) {
			name, file, _ := strings.Cut(strings.Trim(args[0], "/"), "/")
			if file == "" {
				file = "SKILL.md"
			}
			list, err := embeddedSkills()
			if err != nil {
				return nil, nil, err
			}
			i := slices.IndexFunc(list, func(s skillInfo) bool { return s.Name == name })
			if i < 0 {
				return nil, nil, output.Errorf(output.CodeUsage, "no skill %q in this CLI; it carries: %s", name, strings.Join(skillNames(list), ", "))
			}
			if !slices.Contains(list[i].Files, path.Clean(file)) {
				return nil, nil, output.Errorf(output.CodeUsage, "skill %s has no file %q; its files: %s", name, file, strings.Join(list[i].Files, ", "))
			}
			file = path.Clean(file)
			content, err := fs.ReadFile(skills.FS, name+"/"+file)
			if err != nil {
				return nil, nil, err
			}
			if inv.Format == output.Pretty {
				// A person reads the file itself, not a view of the envelope.
				inv.emitted = true
				_, err := inv.Stdout.Write(content)
				return nil, nil, err
			}
			return skillReadResult{Skill: name, Path: file, Content: string(content)}, nil, nil
		}),
	}
}

func skillNames(list []skillInfo) []string {
	var names []string
	for _, s := range list {
		names = append(names, s.Name)
	}
	return names
}

// skillSource is one repository's install: what was passed to the
// installer and how it went.
type skillSource struct {
	// Source is the installer's source argument.
	Source string   `json:"source"`
	Skills []string `json:"skills"`
	// Status is installed, already_installed or failed.
	Status string `json:"status"`
	// Command installs the source by hand, as this run tried to.
	Command  string `json:"command"`
	ExitCode *int   `json:"exit_code,omitempty"`
}

type skillsInstallResult struct {
	// Installer is the command that installs, `npx --yes skills@1`.
	Installer string        `json:"installer"`
	Sources   []skillSource `json:"sources"`
}

func newSkillsInstallCommand() *cobra.Command {
	var cliOnly bool
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Install the Meshy agent skills into your agents' skill directories",
		Long: "Install the agent skills with the open skills installer (npx skills, which needs\n" +
			"Node.js 22.20 or later and Git on PATH) into skill directories in your home directory: the\n" +
			"meshy-cli skill from meshy-dev/meshy-cli, as this release has it, and the 3D skills\n" +
			"from meshy-dev/meshy-3d-agent (--cli-skill-only leaves those out). The installer\n" +
			"picks the agents: the one it runs in, else those it finds on this machine, either\n" +
			"way with the agents that read the shared global skills directory; when it finds\n" +
			"none, every agent it supports that has a global skills directory.\n\n" +
			"A repository whose skills are all installed already is left alone. npx skills update\n" +
			"-g updates the 3D skills; the meshy-cli skill stays at the release it came from, and\n" +
			"its source's command in the result installs this release's over it. The installer's\n" +
			"output goes to stderr. When an install fails, the result and the hint give the\n" +
			"command that installs it by hand.",
		Example: "  meshy skills install\n  meshy skills install --cli-skill-only",
		Args:    cobra.NoArgs,
	}
	cmd.Flags().BoolVar(&cliOnly, "cli-skill-only", false, "install the meshy-cli skill alone, without the 3D skills")
	cmd.RunE = RunE(func(ctx context.Context, inv *Invocation, _ []string) (any, []output.Warning, error) {
		res, warnings, err := installSkills(ctx, inv, cliOnly)
		if err != nil {
			err.Result = res
			err.Warnings = append(err.Warnings, warnings...)
			return nil, nil, err
		}
		return res, warnings, nil
	})
	return cmd
}

// installSkills installs the skill repositories that are not all installed
// yet. Its error, when one failed, carries the commands to run by hand.
func installSkills(ctx context.Context, inv *Invocation, cliOnly bool) (*skillsInstallResult, []output.Warning, *output.Error) {
	repos := skillRepos
	if cliOnly {
		repos = repos[:1]
	}
	res := &skillsInstallResult{Installer: "npx --yes " + skillsInstaller}
	for _, r := range repos {
		args := []string{"--yes", skillsInstaller, "add", skillSourceOf(r.repo), "-g", "-y"}
		res.Sources = append(res.Sources, skillSource{Source: args[3], Skills: r.skills, Command: "npx " + strings.Join(args, " ")})
	}
	npx, err := lookPath("npx")
	if err != nil {
		for i := range res.Sources {
			res.Sources[i].Status = "failed"
		}
		return res, nil, &output.Error{
			Code:     output.CodeNotFound,
			Message:  "npx is not on PATH: installing skills needs Node.js 22.20 or later, which ships npx",
			Recovery: &output.Recovery{Action: "run_hint", Command: res.Sources[0].Command},
			Hint:     "Install Node.js, then run: " + manualCommands(res),
			Err:      err,
		}
	}
	var warnings []output.Warning
	installed, lerr := installedSkills(ctx, npx)
	if ctx.Err() != nil {
		return res, nil, interrupted("listing the installed skills")
	}
	if lerr != nil {
		warnings = append(warnings, output.Warning{Code: "installed_skills_unknown", Message: "could not list the installed skills (" + lerr.Error() + "); installing every source"})
	}
	for i, r := range repos {
		s := &res.Sources[i]
		if lerr == nil && !slices.ContainsFunc(r.skills, func(name string) bool { return !slices.Contains(installed, name) }) {
			s.Status = "already_installed"
			continue
		}
		fmt.Fprintf(inv.Stderr, "Installing %s from %s…\n", strings.Join(r.skills, ", "), s.Source)
		// With --json the installer exits 1 when it installed a skill
		// nowhere (skipped) as well as when one failed, and prints a JSON
		// array on stdout, its progress on stderr. The array is shown only
		// when the install did not succeed: it says why.
		var report bytes.Buffer
		code, err := runTool(ctx, npx, append(strings.Fields(strings.TrimPrefix(s.Command, "npx ")), "--json"), &report, inv.Stderr)
		if code != 0 {
			_, _ = inv.Stderr.Write(report.Bytes())
		}
		if ctx.Err() != nil {
			s.Status = "failed"
			return res, warnings, interrupted("installing " + s.Source)
		}
		if err == nil && code == 0 {
			s.Status = "installed"
			continue
		}
		s.Status = "failed"
		if err == nil {
			s.ExitCode = &code
		}
	}
	if failed := failedSources(res); len(failed) > 0 {
		return res, warnings, &output.Error{
			Code:     output.CodeLocalIO,
			Message:  "the skills installer failed for " + strings.Join(failed, ", "),
			Recovery: &output.Recovery{Action: "run_hint", Command: firstFailedCommand(res)},
			Hint:     "Run by hand: " + manualCommands(res),
		}
	}
	return res, warnings, nil
}

// skillSourceOf is the installer's source for a repository. A release
// installs the meshy-cli skill from its own tag, so the installed copy is
// the one this binary carries; a development build installs the default
// branch.
func skillSourceOf(repo string) string {
	if repo == cliSkillRepo && isRelease(version.Version) {
		return "https://github.com/" + repo + "/tree/v" + version.Version + "/skills/meshy-cli"
	}
	return repo
}

// installedSkills names the skills installed in the home directory, as the
// installer lists them.
func installedSkills(ctx context.Context, npx string) ([]string, error) {
	var out, errOut bytes.Buffer
	code, err := runTool(ctx, npx, []string{"--yes", skillsInstaller, "ls", "-g", "--json"}, &out, &errOut)
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, fmt.Errorf("exit %d: %s", code, strings.TrimSpace(errOut.String()))
	}
	var list []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(out.Bytes(), &list); err != nil {
		return nil, fmt.Errorf("its list is not JSON: %w", err)
	}
	var names []string
	for _, s := range list {
		// "missing": in the installer's lock file, but not on disk.
		if s.Status != "missing" {
			names = append(names, s.Name)
		}
	}
	return names, nil
}

func failedSources(res *skillsInstallResult) []string {
	var out []string
	for _, s := range res.Sources {
		if s.Status == "failed" {
			out = append(out, s.Source)
		}
	}
	return out
}

func firstFailedCommand(res *skillsInstallResult) string {
	for _, s := range res.Sources {
		if s.Status == "failed" {
			return s.Command
		}
	}
	return ""
}

// manualCommands joins the commands of the sources that did not install.
func manualCommands(res *skillsInstallResult) string {
	var cmds []string
	for _, s := range res.Sources {
		if s.Status != "installed" && s.Status != "already_installed" {
			cmds = append(cmds, s.Command)
		}
	}
	return strings.Join(cmds, " ; ")
}

func interrupted(what string) *output.Error {
	return &output.Error{Code: output.CodeInterrupted, Message: "interrupted while " + what}
}

// npmVersion is a version as npm reads one (SemVer 2.0, with an optional
// leading v): 1.1.0, 1.1.0-beta.10, 1.2.0+build.1. Its groups are the
// major, minor and patch numbers, the prerelease and the build metadata.
var npmVersion = regexp.MustCompile(`^v?(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)` +
	`(?:-((?:0|[1-9]\d*|\d*[A-Za-z-][0-9A-Za-z-]*)(?:\.(?:0|[1-9]\d*|\d*[A-Za-z-][0-9A-Za-z-]*))*))?` +
	`(\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$`)

// isRelease reports whether v is a published version, with a tag and npm
// packages: 1.1.0 or 1.1.0-beta.1, as the release workflow names them. A
// plain go build is 0.0.0-dev, which has neither.
func isRelease(v string) bool {
	m := npmVersion.FindStringSubmatch(v)
	return m != nil && !strings.HasPrefix(v, "v") && m[5] == "" && !strings.HasPrefix(v, "0.0.0")
}

// cliInstall is the install of the CLI itself.
type cliInstall struct {
	// Package is the npm package installed or found: meshy-cli or
	// @meshy-ai/cli, which install the same command.
	Package string `json:"package"`
	Version string `json:"version"`
	// Status is installed, already_installed, skipped or failed.
	Status string `json:"status"`
	// InstalledVersion is the version found installed.
	InstalledVersion string `json:"installed_version,omitempty"`
	Reason           string `json:"reason,omitempty"`
	// Command installs the CLI by hand, as this run tried to. It is left
	// out when the step wrote nothing because what npm has installed could
	// not be told: Reason then says what to check.
	Command  string `json:"command,omitempty"`
	ExitCode *int   `json:"exit_code,omitempty"`
}

type installResult struct {
	CLI    cliInstall           `json:"cli"`
	Skills *skillsInstallResult `json:"skills"`
}

func newInstallCommand() *cobra.Command {
	var cliOnly bool
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Set up Meshy for your agents: install this CLI with npm, then the agent skills",
		Long: "The setup to run once, usually as npx meshy-cli@latest install:\n\n" +
			"  1. Install the CLI globally with npm (npm install -g meshy-cli@<this version>), unless\n" +
			"     this version or a later one is installed already, as meshy-cli or @meshy-ai/cli\n" +
			"     (read from their package.json under npm root -g). When that cannot be told, the\n" +
			"     step installs nothing and says what to check: the two package.json files, or\n" +
			"     the npm error when npm root -g fails.\n" +
			"     Skipped for a binary npm did not start, such as one from a release archive.\n" +
			"  2. Install the agent skills, as meshy skills install does (--cli-skill-only for the\n" +
			"     meshy-cli skill alone).\n\n" +
			"A step that fails does not stop the other. The result and the hint give the command\n" +
			"that does a failed install by hand: npm's install of the CLI when it ran and failed,\n" +
			"and each failed skills source. It never runs with sudo and changes no npm setting.",
		Example: "  npx meshy-cli@latest install\n  meshy install --cli-skill-only",
		Args:    cobra.NoArgs,
	}
	cmd.Flags().BoolVar(&cliOnly, "cli-skill-only", false, "install the meshy-cli skill alone, without the 3D skills")
	cmd.RunE = RunE(func(ctx context.Context, inv *Invocation, _ []string) (any, []output.Warning, error) {
		res := &installResult{CLI: installCLI(ctx, inv)}
		if ctx.Err() != nil {
			return nil, nil, &output.Error{Code: output.CodeInterrupted, Message: "interrupted while installing the CLI", Result: res}
		}
		skillsRes, warnings, serr := installSkills(ctx, inv, cliOnly)
		res.Skills = skillsRes
		var fail *output.Error
		switch {
		case serr != nil && serr.Code == output.CodeInterrupted:
			fail = serr
		case res.CLI.Status == "failed":
			// With a command, npm's install failed; without one, the step
			// wrote nothing and its reason says what to check.
			hint := "Run by hand: " + res.CLI.Command
			msg := "npm could not install " + res.CLI.Package + "@" + res.CLI.Version
			var recovery *output.Recovery
			if res.CLI.Command != "" {
				recovery = &output.Recovery{Action: "run_hint", Command: res.CLI.Command}
			} else {
				hint, msg = "The CLI: "+res.CLI.Reason, "the CLI was not installed: "+res.CLI.Reason
			}
			if serr != nil {
				hint += " ; the skills, run by hand: " + manualCommands(res.Skills)
				if recovery == nil {
					recovery = serr.Recovery
				}
			}
			code := output.CodeLocalIO
			hint += ". Meanwhile npm exec --yes --package=" + res.CLI.Package + "@" + res.CLI.Version + " -- meshy runs the CLI without installing it."
			if serr != nil && serr.Code == output.CodeNotFound {
				// No npx, and so no npm exec either: installing Node.js
				// comes first.
				code, msg, hint = serr.Code, serr.Message+"; and "+msg, serr.Hint
				if res.CLI.Command != "" {
					hint += " ; the CLI, run by hand: " + res.CLI.Command
				}
			}
			fail = &output.Error{
				Code:     code,
				Message:  msg,
				Recovery: recovery,
				Hint:     hint,
			}
		case serr != nil:
			fail = serr
		}
		if fail != nil {
			fail.Result = res
			fail.Warnings = append(fail.Warnings, warnings...)
			return nil, nil, fail
		}
		return res, warnings, nil
	})
	return cmd
}

// installCLI installs this version of the CLI with npm, when the npm
// package started this binary and neither package is installed at this
// version or a later one.
func installCLI(ctx context.Context, inv *Invocation) cliInstall {
	pkg := inv.Getenv(notifier.PackageEnv)
	r := cliInstall{Package: pkg, Version: version.Version}
	switch {
	case pkg == "":
		r.Status, r.Reason = "skipped", "this binary was not started by the npm package; it is the installed CLI"
		return r
	case !isRelease(version.Version):
		r.Status, r.Reason = "skipped", "a development build, which npm does not publish"
		return r
	}
	// The CLI is written only once what npm has installed is known: a
	// package at this version or later stops the step; an older one is
	// upgraded rather than the other added (both install the meshy command,
	// and npm refuses the second); with neither, the launching package is
	// installed. Otherwise the step fails and says what to check, with no
	// command that writes.
	npm, err := lookPath("npm")
	if err != nil {
		r.Status, r.Reason = "failed", "npm is not on PATH; install Node.js, which ships npm, then run this install again"
		return r
	}
	root, states, err := npmInstalled(ctx, npm)
	if err != nil {
		r.Status, r.Reason = "failed", "could not tell which CLI npm has installed: "+err.Error()+"; fix npm's global setup, then run this install again"
		return r
	}
	names := []string{pkg, otherPackage(pkg)}
	for _, name := range names {
		if st, ok := states[name]; ok && st.version != "" && atLeast(st.version, version.Version) {
			r.Package, r.InstalledVersion, r.Status = name, st.version, "already_installed"
			return r
		}
	}
	for _, name := range names {
		if st, ok := states[name]; ok && st.version == "" {
			r.Status, r.Reason = "failed", fmt.Sprintf("could not tell which CLI npm has installed: %v; check %s and %s, then run this install again",
				st.unknown, filepath.Join(root, "meshy-cli", "package.json"), filepath.Join(root, "@meshy-ai", "cli", "package.json"))
			return r
		}
	}
	for _, name := range names {
		if st, ok := states[name]; ok {
			r.Package, r.InstalledVersion = name, st.version
			break
		}
	}
	r.Command = "npm install -g " + r.Package + "@" + version.Version
	fmt.Fprintf(inv.Stderr, "Installing %s@%s with npm…\n", r.Package, version.Version)
	code, err := runTool(ctx, npm, []string{"install", "-g", r.Package + "@" + version.Version}, inv.Stderr, inv.Stderr)
	switch {
	case err == nil && code == 0:
		r.Status = "installed"
	default:
		r.Status = "failed"
		if err == nil {
			r.ExitCode = &code
		}
	}
	return r
}

func otherPackage(pkg string) string {
	if pkg == "meshy-cli" {
		return "@meshy-ai/cli"
	}
	return "meshy-cli"
}

// npmPackage is what npm's global node_modules holds of one package: its
// version, or why it cannot be told.
type npmPackage struct {
	version string
	unknown error
}

// npmInstalled reads meshy-cli and @meshy-ai/cli in npm's global
// node_modules (npm root -g), from their package.json, rather than from npm
// ls, whose list can leave installed packages out (npm settings, a
// directory it cannot read) and fails on a prefix where npm has installed
// nothing yet. A package whose directory is missing or empty is not
// installed and is left out; one whose directory holds files but no
// readable version is there with unknown set.
func npmInstalled(ctx context.Context, npm string) (string, map[string]npmPackage, error) {
	var out, errOut bytes.Buffer
	code, err := runTool(ctx, npm, []string{"root", "-g"}, &out, &errOut)
	if err != nil {
		return "", nil, err
	}
	root := strings.TrimSpace(out.String())
	if code != 0 || root == "" {
		return "", nil, fmt.Errorf("npm root -g exited %d: %s", code, strings.TrimSpace(errOut.String()))
	}
	m := map[string]npmPackage{}
	for _, name := range []string{"meshy-cli", "@meshy-ai/cli"} {
		dir := filepath.Join(root, filepath.FromSlash(name))
		if entries, err := os.ReadDir(dir); errors.Is(err, fs.ErrNotExist) || err == nil && len(entries) == 0 {
			continue
		}
		// A package.json that is missing, unreadable or not JSON leaves
		// the version empty.
		file := filepath.Join(dir, "package.json")
		var manifest struct {
			Version string `json:"version"`
		}
		if b, err := os.ReadFile(file); err == nil {
			_ = json.Unmarshal(b, &manifest)
		}
		if manifest.Version == "" {
			m[name] = npmPackage{unknown: fmt.Errorf("no version could be read from %s", file)}
			continue
		}
		if !npmVersion.MatchString(manifest.Version) {
			m[name] = npmPackage{unknown: fmt.Errorf("%s gives the version %q, which npm does not read as one", file, manifest.Version)}
			continue
		}
		m[name] = npmPackage{version: manifest.Version}
	}
	return root, m, nil
}

// atLeast reports whether version a is b or later.
func atLeast(a, b string) bool {
	c, ok := compareVersions(a, b)
	return ok && c >= 0
}

// compareVersions orders two versions as npm does (SemVer 2.0): -1, 0 or
// +1, and false when either is not a version npm reads. Numbers compare by
// value, a prerelease comes before its release, prerelease identifiers
// compare one by one (numbers by value and before words, words in ASCII
// order, the shorter list first), and build metadata is ignored.
func compareVersions(a, b string) (int, bool) {
	pa, pb := npmVersion.FindStringSubmatch(a), npmVersion.FindStringSubmatch(b)
	if pa == nil || pb == nil {
		return 0, false
	}
	for i := 1; i <= 3; i++ {
		if c := compareNumbers(pa[i], pb[i]); c != 0 {
			return c, true
		}
	}
	switch {
	case pa[4] == pb[4]:
		return 0, true
	case pa[4] == "":
		return 1, true
	case pb[4] == "":
		return -1, true
	}
	x, y := strings.Split(pa[4], "."), strings.Split(pb[4], ".")
	for i := 0; i < len(x) && i < len(y); i++ {
		nx, ny := isNumber(x[i]), isNumber(y[i])
		c := strings.Compare(x[i], y[i])
		switch {
		case nx && ny:
			c = compareNumbers(x[i], y[i])
		case nx:
			c = -1
		case ny:
			c = 1
		}
		if c != 0 {
			return c, true
		}
	}
	return cmp.Compare(len(x), len(y)), true
}

// compareNumbers compares two decimal numbers written without leading
// zeros, of any length.
func compareNumbers(a, b string) int {
	if c := cmp.Compare(len(a), len(b)); c != 0 {
		return c
	}
	return strings.Compare(a, b)
}

func isNumber(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}
