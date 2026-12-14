package main

import (
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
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
		{"/var/folders/xy/abc123/T/x", []string{"home-path /var/folders/xy/"}},
		{`Home: "/Users/u/", HOME=/home/u/x, /home/runner/work`, nil},
		{"/Users/u is a home without a slash after it", nil},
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
		"diff --git a/new.go b/new.go",
		"new file mode 100644",
		"--- /dev/null",
		"+++ b/new.go",
		"@@ -0,0 +1 @@",
		"+// see QQ-7",
	}, "\n")
	fs, err := added(strings.NewReader(diff))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range fs {
		got = append(got, f.where+":"+strconv.Itoa(f.line)+" "+f.text)
	}
	want := []string{"docs/x.md:5 XYZ-1", "docs/x.md:12 /Users/alice/", "new.go:1 QQ-7"}
	if !slices.Equal(got, want) {
		t.Fatalf("added = %q, want %q", got, want)
	}
	if _, err := added(strings.NewReader("+++ b/x\n@@ nonsense\n")); err == nil {
		t.Fatal("a broken hunk header is an error")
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

// A diff git makes with the options main uses parses. Skipped outside a git
// checkout with history.
func TestRunsOnGitDiff(t *testing.T) {
	if err := exec.Command("git", "rev-parse", "HEAD~1").Run(); err != nil {
		t.Skip("not in a git checkout with history")
	}
	out, err := exec.Command("git", "-c", "core.quotePath=false", "diff", "--no-color", "--no-ext-diff", "--no-textconv",
		"--unified=0", "-M", "--src-prefix=a/", "--dst-prefix=b/", "HEAD~1", "HEAD").Output()
	if err != nil {
		t.Skip(err)
	}
	if _, err := added(strings.NewReader(string(out))); err != nil {
		t.Fatal(err)
	}
}
