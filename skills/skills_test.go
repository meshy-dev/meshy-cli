package skills

// The agent skills in this directory are checked like code: their format,
// their routing and size, and every `meshy …` command they show, which is
// run against the CLI built from this commit. The pairing of the skills with
// the output contract (envelope fields, error codes, exit codes) is checked
// in internal/output, beside that contract.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

// The frontmatter fields the Agent Skills format defines.
var allowedFields = []string{"name", "description", "license", "compatibility", "metadata", "allowed-tools"}

// handoffs names, per skill, the skills its description must send work to,
// so that an agent with several Meshy skills installed picks the right one.
var handoffs = map[string][]string{
	"meshy-cli": {"meshy-3d-generation", "meshy-3d-printing"},
}

// Size budgets. A skill's SKILL.md is read whenever the skill triggers, so it
// stays short and points to its references, which are read when needed.
const (
	maxDescription    = 1024 // the format's limit
	maxCompatibility  = 500  // the format's limit
	maxEntryLines     = 150
	maxEntryBytes     = 10 << 10
	maxReferenceLines = 300
	maxReferenceBytes = 20 << 10
	maxSkillBytes     = 72 << 10
)

var (
	namePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	linkPattern = regexp.MustCompile(`\]\(([^)\s]+)\)`)
	pinPattern  = regexp.MustCompile(`meshy-cli@(\d+\.\d+\.\d+[^\s` + "`" + `]*)`)
	fence       = regexp.MustCompile("(?ms)^```([a-z]*)\n(.*?)^```")
	inlineCode  = regexp.MustCompile("`([^`]+)`")
	assignment  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	upperWord   = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
)

type skill struct {
	name  string
	dir   string
	meta  map[string]any
	body  string
	files map[string]string // path relative to dir → content, every file of the skill
}

// loadSkills reads every directory here that has a SKILL.md.
func loadSkills(t *testing.T) []skill {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var out []skill
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(e.Name(), "SKILL.md")); err != nil {
			continue
		}
		out = append(out, readSkill(t, e.Name()))
	}
	if !slices.ContainsFunc(out, func(s skill) bool { return s.name == "meshy-cli" }) {
		t.Fatal("no meshy-cli skill")
	}
	return out
}

func readSkill(t *testing.T, dir string) skill {
	t.Helper()
	s := skill{name: dir, dir: dir, files: map[string]string{}}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%s: a symlink", path)
		}
		if d.IsDir() {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		s.files[filepath.ToSlash(rel)] = string(b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	entry := s.files["SKILL.md"]
	rest, ok := strings.CutPrefix(entry, "---\n")
	front, body, ok2 := strings.Cut(rest, "\n---\n")
	if !ok || !ok2 {
		t.Fatalf("%s/SKILL.md: no frontmatter between --- lines", dir)
	}
	if err := yaml.Unmarshal([]byte(front), &s.meta); err != nil {
		t.Fatalf("%s/SKILL.md: frontmatter: %v", dir, err)
	}
	s.body = body
	return s
}

func TestSkillFormat(t *testing.T) {
	version := packageVersion(t)
	for _, s := range loadSkills(t) {
		t.Run(s.name, func(t *testing.T) {
			for k := range s.meta {
				if !slices.Contains(allowedFields, k) {
					t.Errorf("frontmatter field %q is not one of %v", k, allowedFields)
				}
			}
			name, _ := s.meta["name"].(string)
			if name != s.dir || !namePattern.MatchString(name) || len(name) > 64 {
				t.Errorf("name %q: want the directory name, %q, in lowercase words joined by hyphens", name, s.dir)
			}
			desc, _ := s.meta["description"].(string)
			if strings.TrimSpace(desc) == "" {
				t.Error("no description")
			}
			if strings.ContainsAny(desc, "<>") {
				t.Error("the description has < or >, which some agents read as markup")
			}
			if c, ok := s.meta["compatibility"]; ok {
				if str, _ := c.(string); str == "" || len(str) > maxCompatibility {
					t.Errorf("compatibility must be a string of 1–%d characters", maxCompatibility)
				}
			}
			if !slices.Contains(requiredBins(s.meta), "meshy") {
				t.Error(`metadata.requires.bins must list "meshy"`)
			}
			for path, text := range s.files {
				if !strings.HasSuffix(path, ".md") {
					t.Errorf("%s: a skill holds Markdown only", path)
				}
				if strings.Contains(text, "\r") {
					t.Errorf("%s: CRLF line endings", path)
				}
				for _, m := range pinPattern.FindAllStringSubmatch(text, -1) {
					if m[1] != version {
						t.Errorf("%s: names meshy-cli@%s; package.json is at %s, and the skill ships with it", path, m[1], version)
					}
				}
			}
			checkLinks(t, s)
		})
	}
}

// checkLinks fails on a relative link that does not reach a file of the
// skill, and on a reference SKILL.md does not link to.
func checkLinks(t *testing.T, s skill) {
	t.Helper()
	linked := map[string]bool{}
	for path, text := range s.files {
		for _, m := range linkPattern.FindAllStringSubmatch(stripFences(text), -1) {
			target := m[1]
			if strings.Contains(target, "://") || strings.HasPrefix(target, "#") || strings.HasPrefix(target, "mailto:") {
				continue
			}
			target, _, _ = strings.Cut(target, "#")
			resolved := filepath.ToSlash(filepath.Clean(filepath.Join(filepath.Dir(path), target)))
			if _, ok := s.files[resolved]; !ok {
				t.Errorf("%s: link to %s, which is not a file of the skill", path, m[1])
			}
			if path == "SKILL.md" {
				linked[resolved] = true
			}
		}
	}
	for path := range s.files {
		if path != "SKILL.md" && !linked[path] {
			t.Errorf("%s: SKILL.md does not link to it, so an agent never finds it", path)
		}
	}
}

func TestSkillQuality(t *testing.T) {
	for _, s := range loadSkills(t) {
		t.Run(s.name, func(t *testing.T) {
			desc, _ := s.meta["description"].(string)
			if len(desc) > maxDescription {
				t.Errorf("description: %d characters, over %d", len(desc), maxDescription)
			}
			// An agent picks a skill by its description alone: it says when to
			// use the skill, and where the work it does not do goes instead.
			for _, phrase := range append([]string{"Use when", "Not for"}, handoffs[s.name]...) {
				if !strings.Contains(desc, phrase) {
					t.Errorf("description: does not say %q", phrase)
				}
			}
			total := 0
			for path, text := range s.files {
				total += len(text)
				lines, size := strings.Count(text, "\n"), len(text)
				maxLines, maxBytes := maxReferenceLines, maxReferenceBytes
				if path == "SKILL.md" {
					maxLines, maxBytes = maxEntryLines, maxEntryBytes
				}
				if lines > maxLines || size > maxBytes {
					t.Errorf("%s: %d lines, %d bytes; the budget is %d lines, %d bytes: move detail into a reference, or cut it", path, lines, size, maxLines, maxBytes)
				}
			}
			if total > maxSkillBytes {
				t.Errorf("the skill is %d bytes, over %d", total, maxSkillBytes)
			}
		})
	}
}

// TestSkillCommandsRun runs every `meshy …` command the skills show against
// the CLI built from this commit, with no credential and no network: an API
// reference command (`schema`) and a dry run as written, anything else with
// --help, which fails on a flag the command does not have. A command or flag
// the CLI does not have fails the test.
func TestSkillCommandsRun(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the CLI")
	}
	bin := buildCLI(t)
	env := cliEnv(t)
	rootHelp, _, code := run(t, bin, env, []string{"--help"})
	if code != 0 {
		t.Fatalf("meshy --help exited %d", code)
	}
	global := parseFlags(string(rootHelp))
	n := 0
	for _, s := range loadSkills(t) {
		for _, ex := range examples(t, s) {
			n++
			t.Run(fmt.Sprintf("%s/%s:%d/meshy %s", s.name, ex.file, ex.line, strings.Join(ex.args, " ")), func(t *testing.T) {
				checkCommand(t, bin, env, global, ex)
			})
		}
	}
	if n < 20 {
		t.Fatalf("found %d commands in the skills; the extraction is broken", n)
	}
}

type example struct {
	file  string
	line  int
	text  string
	args  []string // after "meshy"
	prose bool     // in a sentence, not a shell code block
}

func examples(t *testing.T, s skill) []example {
	t.Helper()
	var out []example
	for path, text := range s.files {
		lineOf := func(at int) int { return strings.Count(text[:at], "\n") + 1 }
		for _, m := range fence.FindAllStringSubmatchIndex(text, -1) {
			lang := text[m[2]:m[3]]
			if !slices.Contains([]string{"bash", "sh", "shell", "console"}, lang) {
				continue
			}
			lines := strings.Split(text[m[4]:m[5]], "\n")
			first := lineOf(m[4])
			for i := 0; i < len(lines); i++ {
				// A line ending in a backslash continues on the next: one
				// command, reported at its first line.
				start, line := i, strings.TrimRight(lines[i], " \t")
				for strings.HasSuffix(line, "\\") && i+1 < len(lines) {
					i++
					line = strings.TrimSuffix(line, "\\") + " " + strings.TrimRight(lines[i], " \t")
				}
				line = strings.TrimPrefix(strings.TrimSpace(line), "$ ")
				for _, args := range meshyCommands(t, line) {
					out = append(out, example{path, first + start, line, args, false})
				}
			}
		}
		// stripFences keeps the lines, not the offsets: count lines in prose.
		prose := stripFences(text)
		for _, m := range inlineCode.FindAllStringSubmatchIndex(prose, -1) {
			span := strings.Join(strings.Fields(prose[m[2]:m[3]]), " ")
			if !strings.HasPrefix(span, "meshy ") && !strings.Contains(span, " -- meshy ") {
				continue
			}
			for _, args := range meshyCommands(t, span) {
				out = append(out, example{path, strings.Count(prose[:m[2]], "\n") + 1, span, args, true})
			}
		}
	}
	return out
}

// stripFences blanks the fenced code blocks of text, keeping its lines.
func stripFences(text string) string {
	return fence.ReplaceAllStringFunc(text, func(block string) string {
		return strings.Repeat("\n", strings.Count(block, "\n"))
	})
}

// meshyCommands returns the arguments of each `meshy` the shell line runs:
// as a command of its own, after variable assignments, or behind
// `npm exec … --`.
func meshyCommands(t *testing.T, line string) [][]string {
	t.Helper()
	words, err := shellWords(line)
	if err != nil {
		t.Errorf("%q: %v", line, err)
		return nil
	}
	var out [][]string
	for _, seg := range splitOperators(words) {
		for len(seg) > 0 && isAssignment(seg[0]) {
			seg = seg[1:]
		}
		if len(seg) == 0 {
			continue
		}
		if seg[0] == "npm" {
			if i := slices.Index(seg, "--"); i >= 0 {
				seg = seg[i+1:]
			}
		}
		if len(seg) > 0 && seg[0] == "meshy" {
			out = append(out, seg[1:])
		}
	}
	return out
}

var operators = []string{"|", "||", "&", "&&", ";"}

func splitOperators(words []string) [][]string {
	var out [][]string
	var cur []string
	for _, w := range words {
		if slices.Contains(operators, w) {
			out = append(out, cur)
			cur = nil
			continue
		}
		cur = append(cur, w)
	}
	return append(out, cur)
}

func isAssignment(w string) bool { return assignment.MatchString(w) }

// shellWords splits a POSIX shell line into words: quotes and backslashes
// as the shell reads them, operators as words of their own, and a word
// starting with # beginning a comment. Variables are not expanded.
func shellWords(s string) ([]string, error) {
	var words []string
	var cur strings.Builder
	started := false
	flush := func() {
		if started {
			words = append(words, cur.String())
		}
		cur.Reset()
		started = false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\'':
			j := strings.IndexByte(s[i+1:], '\'')
			if j < 0 {
				return nil, errors.New("unclosed '")
			}
			cur.WriteString(s[i+1 : i+1+j])
			i += j + 1
			started = true
		case c == '"':
			i++
			for ; i < len(s) && s[i] != '"'; i++ {
				if s[i] == '\\' && i+1 < len(s) && strings.IndexByte(`"\$`+"`", s[i+1]) >= 0 {
					i++
				}
				cur.WriteByte(s[i])
			}
			if i >= len(s) {
				return nil, errors.New(`unclosed "`)
			}
			started = true
		case c == '\\' && i+1 < len(s):
			i++
			cur.WriteByte(s[i])
			started = true
		case c == ' ' || c == '\t':
			flush()
		case c == '#' && !started:
			flush()
			return words, nil
		case c == '|' || c == '&' || c == ';':
			flush()
			op := string(c)
			if c != ';' && i+1 < len(s) && s[i+1] == c {
				op += string(c)
				i++
			}
			words = append(words, op)
		default:
			cur.WriteByte(c)
			started = true
		}
	}
	flush()
	return words, nil
}

// isPlaceholder reports whether a word stands for a value the reader fills
// in: TASK_ID, COMMAND, an ellipsis, <id>.
func isPlaceholder(w string) bool {
	return upperWord.MatchString(w) ||
		strings.Contains(w, "…") || strings.Contains(w, "...") || strings.ContainsAny(w, "<>")
}

func checkCommand(t *testing.T, bin string, env []string, global flagArity, ex example) {
	args := ex.args
	// The words up to the command's own flags; the global flags can come
	// first.
	words := commandWords(args, global)
	// After "--" every word is an argument, never a flag.
	opts, rest := args, []string(nil)
	if i := slices.Index(args, "--"); i >= 0 {
		opts, rest = args[:i], args[i:]
	}
	asksHelp := slices.Contains(opts, "--help") || slices.Contains(opts, "-h")
	// A schema query runs as written. A global flag whose value is a
	// placeholder (--workspace WORKSPACE) does not change what schema
	// prints, so it is left out; a placeholder in the query itself
	// (meshy schema COMMAND) leaves only the --help check below.
	query := args
	if len(words) > 0 && words[0] == "schema" {
		query = append(withoutPlaceholderGlobals(opts, global), rest...)
		// After "--" a word is part of the query, and no command's name
		// starts with "-".
		if len(rest) > 0 && slices.ContainsFunc(rest[1:], func(w string) bool { return strings.HasPrefix(w, "-") }) {
			t.Errorf("%s\nafter --, schema reads %q as part of the command it looks up", ex.text, rest[1:])
			return
		}
	}
	runAsIs := !asksHelp && !slices.ContainsFunc(query, isPlaceholder) && len(words) > 0 &&
		(words[0] == "schema" || slices.Contains(opts, "--dry-run"))
	if runAsIs {
		stdout, stderr, code := run(t, bin, env, query)
		var e struct {
			OK *bool `json:"ok"`
		}
		if code != 0 || json.Unmarshal(stdout, &e) != nil || e.OK == nil || !*e.OK {
			t.Errorf("%s\n`meshy %s` exited %d\nstdout: %s\nstderr: %s", ex.text, strings.Join(query, " "), code, clip(stdout), clip(stderr))
		}
		return
	}
	// --help fails on a flag the command does not have, wherever it is.
	stdout, stderr, code := run(t, bin, env, slices.Concat(opts, []string{"--help"}, rest))
	if code != 0 {
		t.Errorf("%s\n`meshy %s --help` exited %d: %s", ex.text, strings.Join(args, " "), code, clip(stderr))
		return
	}
	help := string(stdout)
	// It also prints a group's help, and exits 0, for a word that names none
	// of the group's commands, and it does not check the arguments: the
	// command its help describes is compared with the example's words, and
	// the arguments with its Usage line.
	path, usage, ok := usageLine(help)
	if !ok {
		t.Errorf("%s\nno Usage line in its help:\n%s", ex.text, clip(stdout))
		return
	}
	if len(words) < len(path) || !slices.Equal(words[:len(path)], path) {
		t.Errorf("%s\nthe help is for `meshy %s`", ex.text, strings.Join(path, " "))
		return
	}
	if strings.Contains(help, "\nAvailable Commands:") {
		if extra := words[len(path):]; len(extra) > 0 && !isPlaceholder(extra[0]) {
			t.Errorf("%s\n`meshy %s` has no command %q", ex.text, strings.Join(path, " "), extra[0])
		}
		return
	}
	// The words after "--" are arguments as they are.
	positional := nonFlags(opts, parseFlags(help))[len(path):]
	if len(rest) > 0 {
		positional = append(positional, rest[1:]...)
	}
	lo, hi := argBounds(usage)
	// A command named in a sentence with no arguments (`meshy tasks
	// delete`), or asked for its help, is a mention, not a command line to
	// check. A shell code block holds command lines only.
	mention := ex.prose && len(positional) == 0 || asksHelp
	if !mention && (len(positional) < lo || (hi >= 0 && len(positional) > hi)) {
		t.Errorf("%s\n`meshy %s` takes %s, got %d: %q", ex.text, strings.Join(path, " "), usage, len(positional), positional)
	}
}

// flagArity says, per flag (--name, and -x for a shorthand), whether it
// takes a value.
type flagArity map[string]bool

var flagLine = regexp.MustCompile(`^\s+(?:-(\w), )?--([a-z0-9-]+)(\[=[^\]]*\])?(?: (\w+))?(?:\s|$)`)

// parseFlags reads the flags a help text lists. A flag with a type after
// it takes a value; one marked [=true|false] does not.
func parseFlags(help string) flagArity {
	a := flagArity{}
	for _, line := range strings.Split(help, "\n") {
		m := flagLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		takes := m[3] == "" && m[4] != ""
		a["--"+m[2]] = takes
		if m[1] != "" {
			a["-"+m[1]] = takes
		}
	}
	return a
}

// nonFlags drops the flags of args, and the values of those that take one.
func nonFlags(args []string, arity flagArity) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") || a == "-" {
			out = append(out, a)
			continue
		}
		if !strings.Contains(a, "=") && arity[a] {
			i++
		}
	}
	return out
}

// commandWords are the arguments that name the command: the words before
// the first flag that is not a global one, global flags and their values
// left out.
func commandWords(args []string, global flagArity) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") {
			out = append(out, a)
			continue
		}
		name, _, hasValue := strings.Cut(a, "=")
		takes, known := global[name]
		if !known {
			break
		}
		if takes && !hasValue {
			i++
		}
	}
	return out
}

// withoutPlaceholderGlobals drops from args the global flags whose value is
// a placeholder, with that value.
func withoutPlaceholderGlobals(args []string, global flagArity) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		name, value, hasValue := strings.Cut(a, "=")
		if takes, known := global[name]; known && takes && strings.HasPrefix(a, "-") {
			if !hasValue && i+1 < len(args) {
				value = args[i+1]
			}
			if isPlaceholder(value) {
				if !hasValue {
					i++
				}
				continue
			}
		}
		out = append(out, a)
	}
	return out
}

// usageLine reads the first Usage line of a help text: "meshy tasks wait
// <id> [flags]" is the path [tasks wait] and the rest, "<id> [flags]".
func usageLine(help string) (path []string, rest string, ok bool) {
	_, after, ok := strings.Cut(help, "Usage:\n")
	if !ok {
		return nil, "", false
	}
	line, _, _ := strings.Cut(after, "\n")
	fields := strings.Fields(line)
	if len(fields) == 0 || fields[0] != "meshy" {
		return nil, "", false
	}
	i := 1
	for ; i < len(fields) && !strings.ContainsAny(fields[i][:1], "[<(-"); i++ {
		path = append(path, fields[i])
	}
	return path, strings.Join(fields[i:], " "), true
}

// argBounds is how many arguments a Usage line's rest takes: each <arg> is
// one, and an optional [arg] makes the most unbounded (-1). Flags with their
// values (--slicer <name>) and alternatives in parentheses are not
// arguments.
func argBounds(usage string) (lo, hi int) {
	fields := strings.Fields(usage)
	optional, depth := false, 0
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		depth += strings.Count(f, "(") - strings.Count(f, ")")
		switch {
		case depth > 0 || strings.HasSuffix(f, ")"):
		case strings.HasPrefix(f, "-"):
			if i+1 < len(fields) && strings.HasPrefix(fields[i+1], "<") {
				i++
			}
		case f == "[flags]":
		case strings.HasPrefix(f, "["):
			optional = true
		case strings.HasPrefix(f, "<"):
			lo++
		}
	}
	if optional {
		return lo, -1
	}
	return lo, lo
}

func run(t *testing.T, bin string, env, args []string) (stdout, stderr []byte, code int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = env
	cmd.Dir = t.TempDir()
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		return out.Bytes(), errOut.Bytes(), exit.ExitCode()
	} else if err != nil {
		t.Fatalf("meshy %s: %v", strings.Join(args, " "), err)
	}
	return out.Bytes(), errOut.Bytes(), 0
}

// buildCLI builds ./cmd/meshy into a temporary directory.
func buildCLI(t *testing.T) string {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("building the CLI needs go on PATH: %v", err)
	}
	bin := filepath.Join(t.TempDir(), "meshy")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	out, err := exec.Command(goBin, "build", "-o", bin, "github.com/meshy-dev/meshy-cli/cmd/meshy").CombinedOutput()
	if err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
}

// cliEnv is the environment the commands run in: nothing from the caller's
// that picks a credential, a site or an API reference, a configuration
// directory of their own, the built-in API reference, and no update check.
func cliEnv(t *testing.T) []string {
	t.Helper()
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(strings.ToUpper(name), "MESHY_") || strings.HasPrefix(strings.ToUpper(name), "DSH_") {
			continue
		}
		env = append(env, kv)
	}
	return append(env,
		"MESHY_CONFIG_DIR="+t.TempDir(),
		"MESHY_CATALOG=embedded",
		"MESHY_KEYRING=file",
		"MESHY_CLI_NO_UPDATE_NOTIFIER=1",
		"MESHY_CLI_NO_BROWSER=1",
	)
}

func requiredBins(meta map[string]any) []string {
	m, _ := meta["metadata"].(map[string]any)
	r, _ := m["requires"].(map[string]any)
	list, _ := r["bins"].([]any)
	var out []string
	for _, v := range list {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func packageVersion(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "package.json"))
	if err != nil {
		t.Fatal(err)
	}
	var p struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(b, &p); err != nil || p.Version == "" {
		t.Fatalf("package.json: no version (%v)", err)
	}
	return p.Version
}

func clip(b []byte) string {
	if len(b) > 2000 {
		return string(b[:2000]) + "…"
	}
	return string(b)
}
