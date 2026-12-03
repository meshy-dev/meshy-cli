// Package notifier tells a person at a terminal that npm has a newer release
// of the package their CLI came from. The command only reads a cache file;
// the registry is asked once a day, by a detached child process
// (meshy __refresh-update-cache), so a slow or unreachable registry never
// delays a command. The time of a check is cached when it ends, so a
// command run while one is still waiting (up to the 10-second timeout)
// starts another, as 0.8 did.
package notifier

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/proxy"
)

const (
	// RefreshCommand is the argument that runs the refresh, in a child the
	// CLI starts itself; the package name follows it.
	RefreshCommand = "__refresh-update-cache"
	// PackageEnv names the npm package the launcher ran this binary from.
	// The npm launcher sets it; without it the binary did not come from
	// npm, and there is no npm command to suggest.
	PackageEnv = "MESHY_CLI_NPM_PACKAGE"
	// OptOutEnv, set to anything, turns the notice and the check off.
	OptOutEnv = "MESHY_CLI_NO_UPDATE_NOTIFIER"
	// RegistryEnv replaces the npm registry (tests).
	RegistryEnv = "MESHY_CLI_UPDATE_REGISTRY_URL"

	registry = "https://registry.npmjs.org"
	ttl      = 24 * time.Hour
	timeout  = 10 * time.Second
)

// ciVars are environment variables a CI system sets: no person is watching.
var ciVars = []string{"CI", "GITHUB_ACTIONS", "BUILD_NUMBER", "RUN_ID"}

// packages are the npm packages the CLI ships as, each with its cache file:
// meshy-cli and its alias @meshy-ai/cli carry the same binary, and npm will
// not relink a bin that the other one owns, so the upgrade names the one
// installed. A release may reach one package before the other, so each
// keeps the version and the time of its own last check.
var packages = map[string]string{
	"meshy-cli":     "update-state-meshy-cli.json",
	"@meshy-ai/cli": "update-state-meshy-ai-cli.json",
}

// Package is the npm package this binary was run from, or "" when it was
// not run by the npm launcher.
func Package(getenv func(string) string) string {
	if pkg := getenv(PackageEnv); packages[pkg] != "" {
		return pkg
	}
	return ""
}

// Off reports whether the notice is turned off (OptOutEnv) or no person is
// watching (CI).
func Off(getenv func(string) string) bool {
	if getenv(OptOutEnv) != "" {
		return true
	}
	for _, v := range ciVars {
		if getenv(v) != "" {
			return true
		}
	}
	return false
}

// state is a package's cache file in the configuration directory, so that
// MESHY_CONFIG_DIR isolates it as it does the credentials.
type state struct {
	// Latest is the version the latest dist-tag named at the last answer.
	Latest string `json:"latest_version,omitempty"`
	// CheckedAt is when the registry was last asked, answered or not, in
	// Unix epoch milliseconds.
	CheckedAt int64 `json:"checked_at"`
}

func read(dir, pkg string) state {
	var s state
	if b, err := os.ReadFile(filepath.Join(dir, packages[pkg])); err == nil {
		_ = json.Unmarshal(b, &s) // a damaged file reads as empty: asked again
	}
	return s
}

// Notice is the line to show, from the cache alone, or "" when no newer
// release is known.
func Notice(dir, pkg, current string) string {
	latest := read(dir, pkg).Latest
	if !newer(latest, current) {
		return ""
	}
	return fmt.Sprintf("%s %s available (current %s), run: npm install -g %s@latest", pkg, latest, current, pkg)
}

// Stale reports whether pkg's cache is due for a refresh: missing, older
// than a day, or dated in the future.
func Stale(dir, pkg string, now time.Time) bool {
	at := read(dir, pkg).CheckedAt
	checked := time.UnixMilli(at)
	return at == 0 || checked.After(now) || now.Sub(checked) >= ttl
}

var (
	release = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)$`)
	build   = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)(-[0-9A-Za-z.-]+)?$`)
)

// newer reports whether latest, a release (x.y.z), comes after current: a
// higher version, or the release of current's prerelease (1.0.0 after
// 1.0.0-beta.1). Anything else is never announced.
func newer(latest, current string) bool {
	l, c := release.FindStringSubmatch(latest), build.FindStringSubmatch(current)
	if l == nil || c == nil {
		return false
	}
	for i := 1; i <= 3; i++ {
		a, _ := strconv.Atoi(l[i])
		b, _ := strconv.Atoi(c[i])
		if a != b {
			return a > b
		}
	}
	return c[4] != ""
}

// Refresh asks the registry which version pkg's latest dist-tag names and
// caches the answer. The time of the attempt is cached even when there is
// no answer, keeping the version known before, so an offline machine asks
// once a day rather than on every command. The cache is read once the
// answer is in: another refresh may have cached a version while this one
// waited, and a failed one keeps it.
func Refresh(ctx context.Context, getenv func(string) string, dir, pkg string) error {
	if packages[pkg] == "" {
		return fmt.Errorf("not a package of this CLI: %q", pkg)
	}
	v, err := fetch(ctx, getenv, pkg)
	s := read(dir, pkg)
	if err == nil {
		s.Latest = v
	}
	s.CheckedAt = time.Now().UnixMilli()
	return write(dir, packages[pkg], s)
}

func fetch(ctx context.Context, getenv func(string) string, pkg string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	base := registry
	if v := getenv(RegistryEnv); v != "" {
		base = v
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/"+url.PathEscape(pkg)+"/latest", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := (&http.Client{Transport: proxy.Transport(getenv)}).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s: HTTP %d", req.URL, resp.StatusCode)
	}
	var body struct {
		Version string `json:"version"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", err
	}
	if body.Version == "" {
		return "", fmt.Errorf("%s: no version", req.URL)
	}
	return body.Version, nil
}

// write replaces the cache file whole: a reader never sees half of it.
func write(dir, file string, s state) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, file+".tmp-*")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(b)
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp.Name(), filepath.Join(dir, file))
	}
	if werr != nil {
		os.Remove(tmp.Name())
	}
	return werr
}
