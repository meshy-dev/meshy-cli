// Command check-public-text fails when a change to this public repository
// adds text that points into the private tools behind it: an issue-tracker
// key, a path in someone's home directory, or a link into a chat, tracker
// or document workspace. Whoever reads the repository cannot open any of
// those, and some name what is not public.
//
//	go run ./cmd/check-public-text BASE [HEAD]
//
// It checks the lines `git diff BASE HEAD` adds (HEAD defaults to HEAD),
// and the environment variables PR_TITLE and PR_BODY when they are set,
// since a pull request's title and description become the commit message
// on main. A line that must keep such a word (a test of this check, an
// example) carries "public-text: allow". Each finding is printed as a
// GitHub Actions error annotation; the exit status is 1 when there is any.
//
// The rules are patterns, not a list of private names: a list of them
// would itself be public here.
package main

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// allowMarker on a line lets it keep whatever it names.
const allowMarker = "public-text: allow"

// rule is one kind of text that does not belong here.
type rule struct {
	name string
	re   *regexp.Regexp
	// allowed reports how many bytes from the start of a match are fine
	// after all, given its submatches and the text that follows it: 0 for
	// none, the whole match, or less, when the text from there on is read
	// again for further matches.
	allowed func(m []string, after string) int
	why     string
}

// notIssueKeys have the shape of an issue key and are not one: formats,
// algorithms, licenses, and the placeholder codes examples use.
var notIssueKeys = []string{
	"MPEG-2", "MPEG-4", "UTF-8", "UTF-16", "UTF-32", "ISO-8601",
	"SHA-1", "SHA-224", "SHA-256", "SHA-384", "SHA-512", "AES-128", "AES-192", "AES-256",
	"BSD-2", "BSD-3",
	"ABC-123", "ABCD-1234", "WXYZ-1234",
}

// placeholderUsers are the user names examples and tests give a home
// directory, and the CI runner's.
var placeholderUsers = []string{"u", "user", "me", "you", "name", "example", "runner"}

var rules = []rule{
	{
		name: "issue-key",
		re:   regexp.MustCompile(`\b[A-Z]{2,5}-[0-9]+\b`),
		allowed: func(m []string, _ string) int {
			if slices.Contains(notIssueKeys, m[0]) {
				return len(m[0])
			}
			return 0
		},
		why: "looks like an issue-tracker key, which readers here cannot open: say what the change does instead",
	},
	{
		name: "home-path",
		// A home directory, alone (HOME=/Users/name) or with a path after
		// it. A Windows profile in any case, with \, / or a JSON-escaped \\
		// between the parts; its user name may hold spaces when a separator
		// follows it, and ends at a space, quote, comma or bracket when none
		// does.
		re: regexp.MustCompile(`(?:/Users|/home)/([A-Za-z0-9._-]+)/?|(?i:\b[a-z]:(?:\\{1,2}|/)users(?:\\{1,2}|/))(?:([^\\/:*?"<>|\r\n]+)[\\/]|([^\\/:*?"<>|\s\x60',;()\[\]{}]+))|/var/folders/[A-Za-z0-9_+-]+/`),
		allowed: func(m []string, after string) int {
			name := m[1] + m[2] + m[3]
			if slices.Contains(placeholderUsers, strings.ToLower(name)) {
				return len(m[0])
			}
			// A period that ends a sentence is not part of the user name;
			// one with more of the path after it, a separator included, is.
			// A Windows name with no separator after it runs on over a
			// closing quote or a no-break space, and may reach into the next
			// path, so what ends the sentence is read from the rest of the
			// name and then the text after it, and only the match up to the
			// period is accepted.
			if strings.HasSuffix(m[0], "/") || strings.HasSuffix(m[0], `\`) {
				return 0
			}
			for _, p := range placeholderUsers {
				if len(name) > len(p) && strings.EqualFold(name[:len(p)+1], p+".") && sentenceEnd(name[len(p)+1:]+after) {
					return len(m[0]) - len(name) + len(p) + 1
				}
			}
			return 0
		},
		why: "is a path on someone's machine: use a path relative to the repository, or a placeholder user such as /home/u/",
	},
	{
		name: "workspace-link",
		re:   regexp.MustCompile(`(?i)\b(?:[a-z0-9-]+\.)*(?:linear\.app|slack\.com|notion\.so|notion\.site|atlassian\.net|feishu\.cn|larksuite\.com|docs\.google\.com|drive\.google\.com)\b`),
		why:  "links into a chat, tracker or document workspace readers here cannot open: put what it says in the text",
	},
}

// skipped are files the check leaves out: copies of what is published
// elsewhere and checked there, generated files, and this check's own
// source and tests, which name what they look for.
var skipped = []string{
	"spec/openapi.v2.json",
	"internal/catalog/catalog.json",
	"cmd/check-public-text/",
}

// finding is one match of a rule.
type finding struct {
	where string // file, or "title" / "description"
	line  int    // 0 outside a file
	rule  rule
	text  string
}

// check returns the findings in one line of text.
func check(where string, line int, text string) []finding {
	if strings.Contains(text, allowMarker) {
		return nil
	}
	var out []finding
	for _, r := range rules {
		out = append(out, scan(where, line, r, text)...)
	}
	return out
}

// scan returns the findings of one rule in text. When a rule accepts only
// the start of a match, the text after that is scanned again.
func scan(where string, line int, r rule, text string) []finding {
	var out []finding
	for _, ix := range r.re.FindAllStringSubmatchIndex(text, -1) {
		m := make([]string, len(ix)/2)
		for i := range m {
			if ix[2*i] >= 0 {
				m[i] = text[ix[2*i]:ix[2*i+1]]
			}
		}
		n := 0
		if r.allowed != nil {
			n = r.allowed(m, text[ix[1]:])
		}
		switch {
		case n == 0:
			out = append(out, finding{where: where, line: line, rule: r, text: m[0]})
		case n < len(m[0]):
			return append(out, scan(where, line, r, text[ix[0]+n:])...)
		}
	}
	return out
}

// sentenceEnd reports whether text that follows a match starts where a
// sentence may end: nothing, white space, or a closing quote or bracket, in
// any script (a no-break space, ”, 」 as much as a space, ", )).
func sentenceEnd(after string) bool {
	if after == "" {
		return true
	}
	r, _ := utf8.DecodeRuneInString(after)
	return unicode.IsSpace(r) || unicode.In(r, unicode.Pe, unicode.Pf) || strings.ContainsRune("\"'`>", r)
}

// added reads a diff made with --unified=0 and returns the findings in
// the lines it adds, with their line numbers in the new file. A file's
// header (from "diff --git" to its first "@@") names the file; in a hunk,
// every line starting with "+" is added text, even one that reads like a
// header.
func added(diff io.Reader) ([]finding, error) {
	var out []finding
	file, line, inHunk := "", 0, false
	sc := bufio.NewScanner(diff)
	sc.Buffer(make([]byte, 0, 64<<10), 16<<20)
	for sc.Scan() {
		t := sc.Text()
		switch {
		case strings.HasPrefix(t, "diff --git "):
			file, inHunk = "", false
		case strings.HasPrefix(t, "@@ "):
			// @@ -a[,b] +c[,d] @@: the first added line is line c.
			plus := strings.Fields(t)
			if len(plus) < 3 || !strings.HasPrefix(plus[2], "+") {
				return nil, fmt.Errorf("unexpected hunk header %q", t)
			}
			n, err := strconv.Atoi(strings.SplitN(strings.TrimPrefix(plus[2], "+"), ",", 2)[0])
			if err != nil {
				return nil, fmt.Errorf("unexpected hunk header %q", t)
			}
			line, inHunk = n, true
		case !inHunk && strings.HasPrefix(t, "+++ "):
			file = headerPath(strings.TrimPrefix(t, "+++ "))
			if file == "/dev/null" || slices.ContainsFunc(skipped, func(s string) bool {
				return file == s || (strings.HasSuffix(s, "/") && strings.HasPrefix(file, s))
			}) {
				file = ""
			}
		case inHunk && strings.HasPrefix(t, "+"):
			if file != "" {
				out = append(out, check(file, line, t[1:])...)
			}
			line++
		}
	}
	return out, sc.Err()
}

// headerPath is the path a "+++ " line names: git ends one that holds a
// space with a tab, and quotes one with a quote, backslash or control
// character.
func headerPath(v string) string {
	v = strings.TrimSuffix(v, "\t")
	if strings.HasPrefix(v, `"`) {
		if u, err := strconv.Unquote(v); err == nil {
			v = u
		}
	}
	return strings.TrimPrefix(v, "b/")
}

// annotation is a GitHub Actions error annotation for f.
func annotation(f finding) string {
	msg := escape(fmt.Sprintf("%q %s (%s)", f.text, f.rule.why, f.rule.name))
	if f.where == "title" || f.where == "description" {
		return fmt.Sprintf("::error title=public-text::the pull request's %s, line %d: %s", f.where, f.line, msg)
	}
	file := strings.NewReplacer(":", "%3A", ",", "%2C").Replace(escape(f.where))
	return fmt.Sprintf("::error file=%s,line=%d,title=public-text::%s", file, f.line, msg)
}

// escape makes s safe in a workflow command.
func escape(s string) string {
	return strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A").Replace(s)
}

func main() {
	os.Exit(run("", os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

// run checks what git diff BASE HEAD adds in the repository at dir ("" for
// the working directory), and PR_TITLE and PR_BODY from getenv, and returns
// the exit status: 0 clean, 1 with findings, 2 when it cannot check.
func run(dir string, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) < 1 || len(args) > 2 {
		fmt.Fprintln(stderr, "usage: check-public-text BASE [HEAD]")
		return 2
	}
	head := "HEAD"
	if len(args) == 2 {
		head = args[1]
	}
	cmd := exec.Command("git", "-c", "core.quotePath=false", "diff", "--no-color", "--no-ext-diff", "--no-textconv",
		"--unified=0", "-M", "--src-prefix=a/", "--dst-prefix=b/", args[0], head)
	cmd.Dir = dir
	var gitErr bytes.Buffer
	cmd.Stderr = &gitErr
	diff, err := cmd.Output()
	if err != nil {
		fmt.Fprintf(stderr, "check-public-text: git diff: %v\n%s", err, gitErr.String())
		return 2
	}
	findings, err := added(bytes.NewReader(diff))
	if err != nil {
		fmt.Fprintln(stderr, "check-public-text:", err)
		return 2
	}
	for _, v := range []struct{ name, where string }{{"PR_TITLE", "title"}, {"PR_BODY", "description"}} {
		for i, l := range strings.Split(getenv(v.name), "\n") {
			for _, f := range check(v.where, 0, strings.TrimSuffix(l, "\r")) {
				f.line = i + 1
				findings = append(findings, f)
			}
		}
	}
	for _, f := range findings {
		fmt.Fprintln(stdout, annotation(f))
	}
	if len(findings) > 0 {
		fmt.Fprintf(stderr, "check-public-text: %d finding(s); a line that must keep its words carries %q\n", len(findings), allowMarker)
		return 1
	}
	return 0
}
