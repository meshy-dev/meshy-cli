package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var platformPackages = []string{
	"@meshy-ai/cli-darwin-arm64",
	"@meshy-ai/cli-darwin-x64",
	"@meshy-ai/cli-linux-arm64",
	"@meshy-ai/cli-linux-x64",
	"@meshy-ai/cli-win32-arm64",
	"@meshy-ai/cli-win32-x64",
}

func deps(version string) map[string]string {
	m := map[string]string{}
	for _, name := range platformPackages {
		m[name] = version
	}
	return m
}

// The repository's own package.json is the package that gets published, so a
// version bump that leaves a platform package behind fails here, not at release.
func TestRepositoryPackageJSONIsReleasable(t *testing.T) {
	raw, err := os.ReadFile("../../package.json")
	if err != nil {
		t.Fatal(err)
	}
	var m manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if err := m.check(); err != nil {
		t.Fatal(err)
	}
	if m.Name != "meshy-cli" {
		t.Errorf("name %q", m.Name)
	}
}

func TestCheck(t *testing.T) {
	without := deps("1.0.0")
	delete(without, "@meshy-ai/cli-win32-x64")
	behind := deps("1.0.0")
	behind["@meshy-ai/cli-linux-x64"] = "0.9.0"
	extra := deps("1.0.0")
	extra["@meshy-ai/cli-freebsd-x64"] = "1.0.0"
	for _, tc := range []struct {
		name    string
		m       manifest
		wantErr string
	}{
		{"release", manifest{Version: "1.0.0", OptionalDependencies: deps("1.0.0")}, ""},
		{"prerelease", manifest{Version: "1.0.0-beta.0", OptionalDependencies: deps("1.0.0-beta.0")}, ""},
		{"not semver", manifest{Version: "1.0", OptionalDependencies: deps("1.0")}, `version "1.0" is not a semantic version`},
		{"build metadata", manifest{Version: "1.0.0+abc", OptionalDependencies: deps("1.0.0+abc")}, "is not a semantic version"},
		{"missing", manifest{Version: "1.0.0", OptionalDependencies: without}, "@meshy-ai/cli-win32-x64 is missing"},
		{"behind", manifest{Version: "1.0.0", OptionalDependencies: behind}, `@meshy-ai/cli-linux-x64 is at "0.9.0", not "1.0.0"`},
		{"extra", manifest{Version: "1.0.0", OptionalDependencies: extra}, "@meshy-ai/cli-freebsd-x64 is not a platform package"},
		{"none", manifest{Version: "1.0.0"}, "@meshy-ai/cli-darwin-arm64 is missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.m.check()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("got %v, want an error containing %q", err, tc.wantErr)
			}
		})
	}
}

// writeRoot makes a repository root with the files dist reads.
func writeRoot(t *testing.T, version string) string {
	t.Helper()
	root := t.TempDir()
	pkg := map[string]any{
		"name":                 "meshy-cli",
		"version":              version,
		"license":              "MIT",
		"repository":           map[string]string{"type": "git", "url": "git+https://github.com/meshy-dev/meshy-cli.git"},
		"homepage":             "https://github.com/meshy-dev/meshy-cli#readme",
		"bugs":                 map[string]string{"url": "https://github.com/meshy-dev/meshy-cli/issues"},
		"optionalDependencies": deps(version),
	}
	data, _ := json.Marshal(pkg)
	for name, content := range map[string]string{
		"package.json": string(data),
		"LICENSE":      "license text\n",
		"README.md":    "readme text\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// fakeBuild writes a "binary" naming its target and version, and records the calls.
func fakeBuild(calls *[]string) builder {
	return func(tg target, version, path string) error {
		*calls = append(*calls, tg.goos+"/"+tg.goarch)
		return os.WriteFile(path, []byte("binary "+tg.goos+"/"+tg.goarch+" "+version), 0o644)
	}
}

func TestRun(t *testing.T) {
	root := writeRoot(t, "1.2.3-beta.1")
	out := filepath.Join(t.TempDir(), "dist")
	var calls []string
	if err := run(root, out, fakeBuild(&calls)); err != nil {
		t.Fatal(err)
	}
	wantCalls := []string{"darwin/arm64", "darwin/amd64", "linux/arm64", "linux/amd64", "windows/arm64", "windows/amd64"}
	if !slices.Equal(calls, wantCalls) {
		t.Errorf("built %v, want %v", calls, wantCalls)
	}

	// A platform package, field by field.
	raw, err := os.ReadFile(filepath.Join(out, "npm", "win32-x64", "package.json"))
	if err != nil {
		t.Fatal(err)
	}
	want := `{
  "name": "@meshy-ai/cli-win32-x64",
  "version": "1.2.3-beta.1",
  "description": "The meshy binary for win32 x64, installed by meshy-cli.",
  "license": "MIT",
  "repository": {
    "type": "git",
    "url": "git+https://github.com/meshy-dev/meshy-cli.git"
  },
  "homepage": "https://github.com/meshy-dev/meshy-cli#readme",
  "bugs": {
    "url": "https://github.com/meshy-dev/meshy-cli/issues"
  },
  "os": [
    "win32"
  ],
  "cpu": [
    "x64"
  ],
  "files": [
    "bin"
  ]
}
`
	if string(raw) != want {
		t.Errorf("win32-x64 package.json:\n%s\nwant:\n%s", raw, want)
	}
	// Its README installs the matching version: a prerelease is not on `latest`.
	if readme, _ := os.ReadFile(filepath.Join(out, "npm", "win32-x64", "README.md")); !strings.Contains(string(readme), "npm install -g meshy-cli@1.2.3-beta.1\n") {
		t.Errorf("win32-x64 README.md:\n%s", readme)
	}

	// Every platform package holds its own binary, executable, and the license.
	for _, dir := range []string{"darwin-arm64", "darwin-x64", "linux-arm64", "linux-x64", "win32-arm64", "win32-x64"} {
		bin := filepath.Join(out, "npm", dir, "bin", "meshy")
		if strings.HasPrefix(dir, "win32") {
			bin += ".exe"
		}
		data, err := os.ReadFile(bin)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(string(data), " 1.2.3-beta.1") {
			t.Errorf("%s holds %q", bin, data)
		}
		if info, _ := os.Stat(bin); os.PathSeparator == '/' && info.Mode().Perm() != 0o755 {
			t.Errorf("%s mode %v", bin, info.Mode())
		}
		for _, name := range []string{"LICENSE", "README.md"} {
			if _, err := os.Stat(filepath.Join(out, "npm", dir, name)); err != nil {
				t.Error(err)
			}
		}
	}

	// The archives: one per target, the binary executable, listed in checksums.txt.
	sums, err := os.ReadFile(filepath.Join(out, "release", "checksums.txt"))
	if err != nil {
		t.Fatal(err)
	}
	wantArchives := []string{
		"meshy-cli_1.2.3-beta.1_darwin_arm64.tar.gz",
		"meshy-cli_1.2.3-beta.1_darwin_amd64.tar.gz",
		"meshy-cli_1.2.3-beta.1_linux_arm64.tar.gz",
		"meshy-cli_1.2.3-beta.1_linux_amd64.tar.gz",
		"meshy-cli_1.2.3-beta.1_windows_arm64.zip",
		"meshy-cli_1.2.3-beta.1_windows_amd64.zip",
	}
	lines := strings.Split(strings.TrimSuffix(string(sums), "\n"), "\n")
	if len(lines) != len(wantArchives) {
		t.Fatalf("checksums.txt:\n%s", sums)
	}
	for i, name := range wantArchives {
		data, err := os.ReadFile(filepath.Join(out, "release", name))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		if want := hex.EncodeToString(sum[:]) + "  " + name; lines[i] != want {
			t.Errorf("checksums.txt line %d: %q, want %q", i, lines[i], want)
		}
		goos, goarch, _ := strings.Cut(strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(name, "meshy-cli_1.2.3-beta.1_"), ".zip"), ".tar.gz"), "_")
		binName := "meshy"
		if goos == "windows" {
			binName = "meshy.exe"
		}
		entries := readArchive(t, name, data)
		wantEntries := map[string]archiveEntry{
			binName:     {0o755, "binary " + goos + "/" + goarch + " 1.2.3-beta.1"},
			"LICENSE":   {0o644, "license text\n"},
			"README.md": {0o644, "readme text\n"},
		}
		if len(entries) != len(wantEntries) {
			t.Errorf("%s entries %v", name, entries)
		}
		for entry, want := range wantEntries {
			if got := entries[entry]; got != want {
				t.Errorf("%s: %s is %+v, want %+v", name, entry, got, want)
			}
		}
	}
}

type archiveEntry struct {
	mode    int64
	content string
}

func readArchive(t *testing.T, name string, data []byte) map[string]archiveEntry {
	t.Helper()
	entries := map[string]archiveEntry{}
	if strings.HasSuffix(name, ".zip") {
		zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range zr.File {
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			content, _ := io.ReadAll(rc)
			rc.Close()
			entries[f.Name] = archiveEntry{int64(f.Mode().Perm()), string(content)}
		}
		return entries
	}
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		content, _ := io.ReadAll(tr)
		entries[hdr.Name] = archiveEntry{hdr.Mode, string(content)}
	}
	return entries
}

func TestRunRefuses(t *testing.T) {
	t.Run("a mismatched package.json builds nothing", func(t *testing.T) {
		root := writeRoot(t, "1.0.0")
		raw, _ := os.ReadFile(filepath.Join(root, "package.json"))
		raw = bytes.Replace(raw, []byte(`"version":"1.0.0"`), []byte(`"version":"1.0.1"`), 1)
		if err := os.WriteFile(filepath.Join(root, "package.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
		var calls []string
		err := run(root, filepath.Join(t.TempDir(), "dist"), fakeBuild(&calls))
		if err == nil || !strings.Contains(err.Error(), `is at "1.0.0", not "1.0.1"`) || len(calls) != 0 {
			t.Fatalf("err %v, built %v", err, calls)
		}
	})
	t.Run("a non-empty output directory is left alone", func(t *testing.T) {
		root := writeRoot(t, "1.0.0")
		out := t.TempDir()
		if err := os.WriteFile(filepath.Join(out, "keep"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		var calls []string
		err := run(root, out, fakeBuild(&calls))
		if err == nil || !strings.Contains(err.Error(), "is not empty") || len(calls) != 0 {
			t.Fatalf("err %v, built %v", err, calls)
		}
		if entries, _ := os.ReadDir(out); len(entries) != 1 {
			t.Errorf("output directory now holds %d entries", len(entries))
		}
	})
}
