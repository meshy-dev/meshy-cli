// Command dist builds what a release publishes: the meshy binary for every
// supported platform, the npm package that carries each binary, and the
// archives and checksums attached to the GitHub release.
//
//	go run ./cmd/dist [-out dist]
//
// Run it from the repository root. The version comes from package.json, which
// is the meshy-cli npm package itself; its optionalDependencies must name one
// platform package per target, each at that version, or nothing is built.
//
// Output:
//
//	<out>/npm/<platform>-<cpu>/   one npm package per target, ready for npm pack
//	<out>/release/                meshy-cli_<version>_<goos>_<goarch>.tar.gz (.zip
//	                              for Windows) and checksums.txt
package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// platformPackagePrefix starts the name of every platform package; the rest
// is Node's platform and arch, as npm/meshy.js looks them up.
const platformPackagePrefix = "@meshy-ai/cli-"

// target is a platform the CLI is built for, named both the Go way (the
// build, the archive) and the Node way (the npm package, its os and cpu).
type target struct {
	goos, goarch string
	os, cpu      string
}

var targets = []target{
	{"darwin", "arm64", "darwin", "arm64"},
	{"darwin", "amd64", "darwin", "x64"},
	{"linux", "arm64", "linux", "arm64"},
	{"linux", "amd64", "linux", "x64"},
	{"windows", "arm64", "win32", "arm64"},
	{"windows", "amd64", "win32", "x64"},
}

func (t target) packageName() string { return platformPackagePrefix + t.os + "-" + t.cpu }

func (t target) binary() string {
	if t.goos == "windows" {
		return "meshy.exe"
	}
	return "meshy"
}

func (t target) archive(version string) string {
	ext := ".tar.gz"
	if t.goos == "windows" {
		ext = ".zip"
	}
	return "meshy-cli_" + version + "_" + t.goos + "_" + t.goarch + ext
}

// manifest is the part of package.json that dist reads.
type manifest struct {
	Name                 string            `json:"name"`
	Version              string            `json:"version"`
	License              string            `json:"license"`
	Repository           json.RawMessage   `json:"repository"`
	Homepage             string            `json:"homepage"`
	Bugs                 json.RawMessage   `json:"bugs"`
	OptionalDependencies map[string]string `json:"optionalDependencies"`
}

// semver is the form npm accepts for a version, without build metadata.
var semver = regexp.MustCompile(`^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)

// check reports why m cannot be released, or nil.
func (m manifest) check() error {
	if !semver.MatchString(m.Version) {
		return fmt.Errorf("package.json version %q is not a semantic version", m.Version)
	}
	var problems []string
	for _, t := range targets {
		got, ok := m.OptionalDependencies[t.packageName()]
		switch {
		case !ok:
			problems = append(problems, fmt.Sprintf("%s is missing", t.packageName()))
		case got != m.Version:
			problems = append(problems, fmt.Sprintf("%s is at %q, not %q", t.packageName(), got, m.Version))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(m.OptionalDependencies)) {
		if !slices.ContainsFunc(targets, func(t target) bool { return t.packageName() == name }) {
			problems = append(problems, fmt.Sprintf("%s is not a platform package", name))
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("package.json optionalDependencies must list each platform package at the package version: %s",
			strings.Join(problems, "; "))
	}
	return nil
}

// builder writes the meshy binary for t, reporting version, to path.
type builder func(t target, version, path string) error

func goBuild(t target, version, path string) error {
	cmd := exec.Command("go", "build", "-trimpath",
		"-ldflags", "-s -w -X github.com/meshy-dev/meshy-cli/internal/version.Version="+version,
		"-o", path, "./cmd/meshy")
	cmd.Env = append(os.Environ(), "GOOS="+t.goos, "GOARCH="+t.goarch, "CGO_ENABLED=0")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("go build for %s/%s: %w", t.goos, t.goarch, err)
	}
	return nil
}

func main() {
	out := flag.String("out", "dist", "directory to write to; it must be missing or empty")
	flag.Parse()
	if err := run(".", *out, goBuild); err != nil {
		fmt.Fprintln(os.Stderr, "dist:", err)
		os.Exit(1)
	}
}

func run(root, out string, build builder) error {
	raw, err := os.ReadFile(filepath.Join(root, "package.json"))
	if err != nil {
		return err
	}
	var m manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return fmt.Errorf("package.json: %w", err)
	}
	if err := m.check(); err != nil {
		return err
	}
	license, err := os.ReadFile(filepath.Join(root, "LICENSE"))
	if err != nil {
		return err
	}
	readme, err := os.ReadFile(filepath.Join(root, "README.md"))
	if err != nil {
		return err
	}
	if entries, err := os.ReadDir(out); err == nil && len(entries) > 0 {
		return fmt.Errorf("%s is not empty; remove it first", out)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}

	release := filepath.Join(out, "release")
	if err := os.MkdirAll(release, 0o755); err != nil {
		return err
	}
	var sums strings.Builder
	for _, t := range targets {
		dir := filepath.Join(out, "npm", t.os+"-"+t.cpu)
		bin := filepath.Join(dir, "bin", t.binary())
		if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
			return err
		}
		if err := build(t, m.Version, bin); err != nil {
			return err
		}
		// npm keeps the executable bit it finds; a build on Windows would not set it.
		if err := os.Chmod(bin, 0o755); err != nil {
			return err
		}
		if err := writePlatformPackage(dir, t, m, license); err != nil {
			return err
		}

		binData, err := os.ReadFile(bin)
		if err != nil {
			return err
		}
		files := []archiveFile{
			{t.binary(), 0o755, binData},
			{"LICENSE", 0o644, license},
			{"README.md", 0o644, readme},
		}
		var archive bytes.Buffer
		if t.goos == "windows" {
			err = writeZip(&archive, files)
		} else {
			err = writeTarGz(&archive, files)
		}
		if err != nil {
			return err
		}
		name := t.archive(m.Version)
		if err := os.WriteFile(filepath.Join(release, name), archive.Bytes(), 0o644); err != nil {
			return err
		}
		sum := sha256.Sum256(archive.Bytes())
		fmt.Fprintf(&sums, "%s  %s\n", hex.EncodeToString(sum[:]), name)
	}
	return os.WriteFile(filepath.Join(release, "checksums.txt"), []byte(sums.String()), 0o644)
}

// platformManifest is package.json of a platform package.
type platformManifest struct {
	Name        string          `json:"name"`
	Version     string          `json:"version"`
	Description string          `json:"description"`
	License     string          `json:"license"`
	Repository  json.RawMessage `json:"repository"`
	Homepage    string          `json:"homepage"`
	Bugs        json.RawMessage `json:"bugs"`
	OS          []string        `json:"os"`
	CPU         []string        `json:"cpu"`
	Files       []string        `json:"files"`
}

func writePlatformPackage(dir string, t target, m manifest, license []byte) error {
	pm := platformManifest{
		Name:        t.packageName(),
		Version:     m.Version,
		Description: fmt.Sprintf("The meshy binary for %s %s, installed by %s.", t.os, t.cpu, m.Name),
		License:     m.License,
		// npm checks the provenance it publishes against repository.
		Repository: m.Repository,
		Homepage:   m.Homepage,
		Bugs:       m.Bugs,
		OS:         []string{t.os},
		CPU:        []string{t.cpu},
		Files:      []string{"bin"},
	}
	data, err := json.MarshalIndent(pm, "", "  ")
	if err != nil {
		return err
	}
	// The version, not a dist-tag: a prerelease is not what `latest` installs.
	readme := fmt.Sprintf("# %s\n\nThe `meshy` binary for %s %s. Install [`%s`](https://www.npmjs.com/package/%s) instead:\n\n"+
		"```bash\nnpm install -g %s@%s\n```\n\nIt depends on this package and runs the binary from it.\n",
		t.packageName(), t.os, t.cpu, m.Name, m.Name, m.Name, m.Version)
	for name, content := range map[string][]byte{
		"package.json": append(data, '\n'),
		"README.md":    []byte(readme),
		"LICENSE":      license,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0o644); err != nil {
			return err
		}
	}
	return nil
}

type archiveFile struct {
	name string
	mode int64
	data []byte
}

func writeTarGz(w io.Writer, files []archiveFile) error {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	for _, f := range files {
		hdr := &tar.Header{Name: f.name, Mode: f.mode, Size: int64(len(f.data)), Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if _, err := tw.Write(f.data); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

func writeZip(w io.Writer, files []archiveFile) error {
	zw := zip.NewWriter(w)
	for _, f := range files {
		hdr := &zip.FileHeader{Name: f.name, Method: zip.Deflate}
		hdr.SetMode(os.FileMode(f.mode))
		fw, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		if _, err := fw.Write(f.data); err != nil {
			return err
		}
	}
	return zw.Close()
}
