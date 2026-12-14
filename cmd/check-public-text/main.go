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
)

// allowMarker on a line lets it keep whatever it names.
const allowMarker = "public-text: allow"

// rule is one kind of text that does not belong here.
type rule struct {
	name string
	re   *regexp.Regexp
	// allowed reports whether a match is fine after all, given its
	// submatches.
	allowed func(m []string) bool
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
		name:    "issue-key",
		re:      regexp.MustCompile(`\b[A-Z]{2,5}-[0-9]+\b`),
		allowed: func(m []string) bool { return slices.Contains(notIssueKeys, m[0]) },
		why:     "looks like an issue-tracker key, which readers here cannot open: say what the change does instead",
	},
	{
		name:    "home-path",
		re:      regexp.MustCompile(`(?:/Users|/home)/([A-Za-z0-9._-]+)/|[A-Za-z]:\\Users\\([A-Za-z0-9._-]+)\\|/var/folders/[A-Za-z0-9_+-]+/`),
		allowed: func(m []string) bool { return slices.Contains(placeholderUsers, m[1]+m[2]) },
		why:     "is a path on someone's machine: use a path relative to the repository, or a placeholder user such as /home/u/",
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
		for _, m := range r.re.FindAllStringSubmatch(text, -1) {
			if r.allowed != nil && r.allowed(m) {
				continue
			}
			out = append(out, finding{where: where, line: line, rule: r, text: m[0]})
		}
	}
	return out
}

// added reads a diff made with --unified=0 and returns the findings in
// the lines it adds, with their line numbers in the new file.
func added(diff io.Reader) ([]finding, error) {
	var out []finding
	file, line := "", 0
	sc := bufio.NewScanner(diff)
	sc.Buffer(make([]byte, 0, 64<<10), 16<<20)
	for sc.Scan() {
		t := sc.Text()
		switch {
		case strings.HasPrefix(t, "+++ "):
			file = strings.TrimPrefix(strings.TrimPrefix(t, "+++ "), "b/")
			if file == "/dev/null" || slices.ContainsFunc(skipped, func(s string) bool {
				return file == s || (strings.HasSuffix(s, "/") && strings.HasPrefix(file, s))
			}) {
				file = ""
			}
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
			line = n
		case strings.HasPrefix(t, "+") && file != "":
			out = append(out, check(file, line, t[1:])...)
			line++
		}
	}
	return out, sc.Err()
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
	if len(os.Args) < 2 || len(os.Args) > 3 {
		fmt.Fprintln(os.Stderr, "usage: check-public-text BASE [HEAD]")
		os.Exit(2)
	}
	head := "HEAD"
	if len(os.Args) == 3 {
		head = os.Args[2]
	}
	cmd := exec.Command("git", "-c", "core.quotePath=false", "diff", "--no-color", "--no-ext-diff", "--no-textconv",
		"--unified=0", "-M", "--src-prefix=a/", "--dst-prefix=b/", os.Args[1], head)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	diff, err := cmd.Output()
	if err != nil {
		fmt.Fprintf(os.Stderr, "check-public-text: git diff: %v\n%s", err, stderr.String())
		os.Exit(2)
	}
	findings, err := added(bytes.NewReader(diff))
	if err != nil {
		fmt.Fprintln(os.Stderr, "check-public-text:", err)
		os.Exit(2)
	}
	for _, v := range []struct{ name, where string }{{"PR_TITLE", "title"}, {"PR_BODY", "description"}} {
		for i, l := range strings.Split(os.Getenv(v.name), "\n") {
			for _, f := range check(v.where, 0, l) {
				f.line = i + 1
				findings = append(findings, f)
			}
		}
	}
	for _, f := range findings {
		fmt.Println(annotation(f))
	}
	if len(findings) > 0 {
		fmt.Fprintf(os.Stderr, "check-public-text: %d finding(s); a line that must keep its words carries %q\n", len(findings), allowMarker)
		os.Exit(1)
	}
}
