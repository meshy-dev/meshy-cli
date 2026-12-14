package main

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
)

func names(fs []finding) []string {
	var out []string
	for _, f := range fs {
		out = append(out, f.rule.name+" "+f.text)
	}
	return out
}

func TestCheck(t *testing.T) {
	for _, tc := range []struct {
		line string
		want []string
	}{
		{"Fixed in XYZ-1234, see QQ-9.", []string{"issue-key XYZ-1234", "issue-key QQ-9"}},
		{"Takes MPEG-4 and UTF-8; sealed with AES-256-GCM; BSD-3-Clause.", nil},
		{"enter the code ABCD-1234", nil},
		{"lowercase xyz-1234 and x-meshy-scopes are not keys", nil},
		{"See MPEG-42.", []string{"issue-key MPEG-42"}},
		{`See MPEG-42. // public-text: allow`, nil},
		{"open /Users/alice/Dev/repo/file.go", []string{"home-path /Users/alice/"}},
		{"cd /home/bob/work", []string{"home-path /home/bob/"}},
		{`C:\Users\carol\AppData`, []string{`home-path C:\Users\carol\`}},
		{`"C:\\Users\\alice\\project"`, []string{`home-path C:\\Users\\alice\`}},
		{`c:\users\Alice Smith\file`, []string{`home-path c:\users\Alice Smith\`}},
		{`D:/Users/dave/x`, []string{`home-path D:/Users/dave/`}},
		{`USERPROFILE=C:\Users\U\x`, nil},
		{"/var/folders/xy/abc123/T/x", []string{"home-path /var/folders/xy/"}},
		{`Home: "/Users/u/", HOME=/home/u/x, /home/runner/work`, nil},
		{"/Users/u is a home without a slash after it", nil},
		{"HOME=/Users/alice", []string{"home-path /Users/alice"}},
		{"cd /home/bob && make", []string{"home-path /home/bob"}},
		{`USERPROFILE=C:\Users\Carol`, []string{`home-path C:\Users\Carol`}},
		{`"C:\\Users\\carol", then`, []string{`home-path C:\\Users\\carol`}},
		{`set USERPROFILE=c:\users\U & echo done`, nil},
		{"HOME=/home/runner", nil},
		{`Set HOME to /home/runner. Then USERPROFILE to C:\Users\u.`, nil},
		{"Set HOME to /home/alice.", []string{"home-path /home/alice."}},
		{"(see /home/runner.) and `/home/u.`", nil},
		{"“Set HOME to /home/runner.” 「/home/u.」 /home/user.\u00a0then", nil},
		{"“Set USERPROFILE to C:\\Users\\u.” 「C:\\Users\\runner.」 C:\\Users\\user.\u00a0then", nil},
		// A name that starts like a placeholder is still a name.
		{"USERPROFILE=C:\\Users\\U’Ren", []string{"home-path C:\\Users\\U’Ren"}},
		{"C:\\Users\\runner.d", []string{"home-path C:\\Users\\runner.d"}},
		{"/home/runner.d", []string{"home-path /home/runner.d"}},
		// A placeholder before a period does not hide a path after it.
		{"「C:\\Users\\u.」、「D:\\Users\\alice」", []string{"home-path D:\\Users\\alice」"}},
		{"C:\\Users\\u.\u00a0D:\\Users\\alice", []string{"home-path D:\\Users\\alice"}},
		// A space of another script inside a name is part of it.
		{"`C:\\Users\\You　Chen`", []string{"home-path C:\\Users\\You　Chen"}},
		// A period with more of the path after it belongs to the name.
		{"/home/u./work", []string{"home-path /home/u./"}},
		{"/home/user.李/work", []string{"home-path /home/user."}},
		{"/home/u./", []string{"home-path /home/u./"}},
		{`see "/Users/runner./" and /home/user./ there`, []string{"home-path /Users/runner./", "home-path /home/user./"}},
		{`C:\Users\u.\`, []string{`home-path C:\Users\u.\`}},
		{`C:\Users\u.\x`, []string{`home-path C:\Users\u.\`}},
		{"`C:\\Users\\u`, (`c:/users/runner`) and 'C:\\Users\\Me';", nil},
		{"(`C:\\Users\\Dave`)", []string{"home-path C:\\Users\\Dave"}},
		// Built from parts: the scanners run on this file too.
		{"see https://" + "linear" + ".app/t/issue/X and https://team." + "slack" + ".com/archives/C1",
			[]string{"workspace-link linear" + ".app", "workspace-link team." + "slack" + ".com"}},
		{"https://docs." + "google" + ".com/document/d/1", []string{"workspace-link docs." + "google" + ".com"}},
		{"https://docs.meshy.ai/api/v2 and https://github.com/meshy-dev/meshy-cli", nil},
	} {
		if got := names(check("f", 1, tc.line)); !slices.Equal(got, tc.want) {
			t.Errorf("%q: %q, want %q", tc.line, got, tc.want)
		}
	}
}

func TestAdded(t *testing.T) {
	diff := strings.Join([]string{
		"diff --git a/docs/x.md b/docs/x.md",
		"--- a/docs/x.md",
		"+++ b/docs/x.md",
		"@@ -3,0 +4,2 @@ heading",
		"+clean line",
		"+fixed in XYZ-1",
		"@@ -10 +12 @@",
		"-old XYZ-2 line that is removed",
		"+new line naming /Users/alice/x",
		"diff --git a/spec/openapi.v2.json b/spec/openapi.v2.json",
		"--- a/spec/openapi.v2.json",
		"+++ b/spec/openapi.v2.json",
		"@@ -1 +1 @@",
		"+copied from the docs site: XYZ-3",
		"diff --git a/cmd/check-public-text/main_test.go b/cmd/check-public-text/main_test.go",
		"+++ b/cmd/check-public-text/main_test.go",
		"@@ -1 +1 @@",
		"+its own examples: XYZ-4",
		"diff --git a/gone.txt b/gone.txt",
		"--- a/gone.txt",
		"+++ /dev/null",
		"@@ -1 +0,0 @@",
		"-XYZ-5",
		"diff --git a/internal/catalog/catalog.json b/internal/catalog/catalog.json",
		"+++ b/internal/catalog/catalog.json",
		"@@ -1 +1 @@",
		"+generated from the spec: XYZ-6",
		"diff --git a/new.go b/new.go",
		"new file mode 100644",
		"--- /dev/null",
		"+++ b/new.go",
		"@@ -0,0 +1 @@",
		"+// see QQ-7",
		// A path with a space ends in a tab; added text may start with "++ "
		// or "-- " and is still text.
		"diff --git a/a b.md b/a b.md",
		"--- a/a b.md\t",
		"+++ b/a b.md\t",
		"@@ -0,0 +1,2 @@",
		"+++ XYZ-8",
		"+-- XYZ-9",
		"diff --git \"a/q\\\"x.md\" \"b/q\\\"x.md\"",
		"+++ \"b/q\\\"x.md\"",
		"@@ -0,0 +1 @@",
		"+XYZ-10",
	}, "\n")
	fs, err := added(strings.NewReader(diff))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range fs {
		got = append(got, f.where+":"+strconv.Itoa(f.line)+" "+f.text)
	}
	want := []string{"docs/x.md:5 XYZ-1", "docs/x.md:12 /Users/alice/", "new.go:1 QQ-7", "a b.md:1 XYZ-8", "a b.md:2 XYZ-9", `q"x.md:1 XYZ-10`}
	if !slices.Equal(got, want) {
		t.Fatalf("added = %q, want %q", got, want)
	}
	if _, err := added(strings.NewReader("+++ b/x\n@@ nonsense\n")); err == nil {
		t.Fatal("a broken hunk header is an error")
	}
	broken := io.MultiReader(strings.NewReader("+++ b/x\n@@ -0,0 +1 @@\n+fine\n"), iotest.ErrReader(errors.New("read failed")))
	if _, err := added(broken); err == nil || err.Error() != "read failed" {
		t.Fatalf("a diff that cannot be read: %v", err)
	}
}

func TestAnnotation(t *testing.T) {
	f := finding{where: "a,b:c.md", line: 3, rule: rules[0], text: "XYZ-1"}
	if got := annotation(f); !strings.HasPrefix(got, "::error file=a%2Cb%3Ac.md,line=3,title=public-text::\"XYZ-1\" looks like") {
		t.Fatalf("annotation = %q", got)
	}
	f = finding{where: "title", line: 1, rule: rules[0], text: "100%\nx"}
	if got := annotation(f); strings.Contains(got, "\n") || !strings.Contains(got, "the pull request's title, line 1: \"100%25\\nx\"") {
		t.Fatalf("annotation = %q", got)
	}
}

// run checks a real git diff and the pull request's title and
// description, and exits 1 on what it finds, 0 on clean text, 2 when git
// fails.
func TestRun(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	write("a.md", "already here: XYZ-1\n")
	git("add", ".")
	git("commit", "-q", "-m", "base")
	base := git("rev-parse", "HEAD")
	write("a.md", "already here: XYZ-1\nnew: XYZ-2\n")
	write("b b.md", "++ see /Users/alice/x\n")
	git("add", ".")
	git("commit", "-q", "-m", "change")

	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	for _, tc := range []struct {
		name   string
		args   []string
		env    map[string]string
		status int
		want   []string
	}{
		{"findings", []string{base}, map[string]string{"PR_TITLE": "fix: thing (QQ-1)", "PR_BODY": "line\r\nsee QQ-2\r\n"}, 1, []string{
			"::error file=a.md,line=2,title=public-text::\"XYZ-2\"",
			"::error file=b b.md,line=1,title=public-text::\"/Users/alice/\"",
			"::error title=public-text::the pull request's title, line 1: \"QQ-1\"",
			"::error title=public-text::the pull request's description, line 2: \"QQ-2\"",
		}},
		{"only the title", []string{base, base}, map[string]string{"PR_TITLE": "fix: thing (QQ-1)"}, 1, []string{
			"::error title=public-text::the pull request's title, line 1: \"QQ-1\"",
		}},
		{"clean", []string{base, base}, map[string]string{"PR_TITLE": "fix: a thing", "PR_BODY": "MPEG-4 and UTF-8"}, 0, nil},
		{"no such base", []string{"nope"}, nil, 2, nil},
		{"usage", nil, nil, 2, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr strings.Builder
			if got := run(dir, tc.args, env(tc.env), &stdout, &stderr); got != tc.status {
				t.Fatalf("status %d, want %d\nstdout:\n%s\nstderr:\n%s", got, tc.status, stdout.String(), stderr.String())
			}
			lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
			if len(tc.want) == 0 {
				if stdout.Len() != 0 {
					t.Fatalf("stdout:\n%s", stdout.String())
				}
				return
			}
			if len(lines) != len(tc.want) {
				t.Fatalf("stdout:\n%s", stdout.String())
			}
			for i, w := range tc.want {
				if !strings.HasPrefix(lines[i], w) {
					t.Errorf("line %d = %q, want it to start with %q", i+1, lines[i], w)
				}
			}
		})
	}
}
