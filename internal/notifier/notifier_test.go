package notifier

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestMain makes a refresh child started from this test binary exit at
// once, so that a Start that runs it anyway shows as a failed test rather
// than a test binary that runs itself again.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == RefreshCommand {
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// Start runs only the meshy binary: run from any other, the child would be
// that program, not the refresh.
func TestStartRunsOnlyMeshy(t *testing.T) {
	if err := Start("meshy-cli"); err == nil || !strings.Contains(err.Error(), "is not the meshy binary") {
		t.Errorf("Start from the test binary: %v", err)
	}
}

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		latest, current string
		want            bool
	}{
		{"1.0.1", "1.0.0", true},
		{"1.10.0", "1.9.9", true}, // numbers, not text
		{"2.0.0", "1.99.99", true},
		{"v1.0.1", "1.0.0", true},
		{"1.0.0", "1.0.0", false},
		{"0.9.9", "1.0.0", false},
		{"1.0.0", "1.0.0-beta.1", true}, // the release of a prerelease
		{"0.8.9", "1.0.0-beta.0", false},
		{"1.0.1-beta.1", "1.0.0", false}, // a prerelease is never announced
		{"", "1.0.0", false},
		{"latest", "1.0.0", false},
		{"1.0.1", "dev", false},
	} {
		if got := newer(c.latest, c.current); got != c.want {
			t.Errorf("newer(%q, %q) = %v, want %v", c.latest, c.current, got, c.want)
		}
	}
}

func writeState(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "update-state.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestNotice(t *testing.T) {
	dir := t.TempDir()
	if got := Notice(dir, "meshy-cli", "1.0.0"); got != "" {
		t.Errorf("no cache: %q", got)
	}
	writeState(t, dir, `{"latest_version":"1.2.0","checked_at":1}`)
	want := "meshy-cli 1.2.0 available (current 1.0.0), run: npm install -g meshy-cli@latest"
	if got := Notice(dir, "meshy-cli", "1.0.0"); got != want {
		t.Errorf("Notice = %q, want %q", got, want)
	}
	if got := Notice(dir, "@meshy-ai/cli", "1.0.0"); got != "@meshy-ai/cli 1.2.0 available (current 1.0.0), run: npm install -g @meshy-ai/cli@latest" {
		t.Errorf("Notice = %q", got)
	}
	if got := Notice(dir, "meshy-cli", "1.2.0"); got != "" {
		t.Errorf("up to date: %q", got)
	}
}

func TestStale(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		body string // "" writes no file
		want bool
	}{
		"no cache":      {"", true},
		"an hour old":   {at(now.Add(-time.Hour)), false},
		"a day old":     {at(now.Add(-24 * time.Hour)), true},
		"in the future": {at(now.Add(time.Hour)), true},
		"damaged":       {`{"checked_at":`, true},
	} {
		dir := t.TempDir()
		if c.body != "" {
			writeState(t, dir, c.body)
		}
		if got := Stale(dir, now); got != c.want {
			t.Errorf("%s: Stale = %v, want %v", name, got, c.want)
		}
	}
}

func at(t time.Time) string {
	return fmt.Sprintf(`{"latest_version":"1.0.0","checked_at":%d}`, t.UnixMilli())
}

func TestRefresh(t *testing.T) {
	var paths []string
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.EscapedPath())
		w.WriteHeader(status)
		io.WriteString(w, `{"name":"meshy-cli","version":"1.2.3"}`)
	}))
	defer srv.Close()
	env := map[string]string{RegistryEnv: srv.URL}
	getenv := func(k string) string { return env[k] }
	dir := filepath.Join(t.TempDir(), "meshy") // not created yet

	before := time.Now().UnixMilli()
	if err := Refresh(t.Context(), getenv, dir, "@meshy-ai/cli"); err != nil {
		t.Fatal(err)
	}
	s := read(dir)
	if s.Latest != "1.2.3" || s.CheckedAt < before {
		t.Errorf("cache %+v", s)
	}

	// No answer: the attempt is recorded, the known version kept.
	status = http.StatusInternalServerError
	writeState(t, dir, `{"latest_version":"1.2.0","checked_at":1}`)
	if err := Refresh(t.Context(), getenv, dir, "meshy-cli"); err != nil {
		t.Fatal(err)
	}
	if s := read(dir); s.Latest != "1.2.0" || s.CheckedAt < before {
		t.Errorf("after a 500: cache %+v", s)
	}
	want := []string{"/@meshy-ai%2Fcli/latest", "/meshy-cli/latest"}
	if len(paths) != 2 || paths[0] != want[0] || paths[1] != want[1] {
		t.Errorf("asked %v, want %v", paths, want)
	}

	// A name that is not one of the CLI's packages asks nothing.
	other := t.TempDir()
	if err := Refresh(t.Context(), getenv, other, "left-pad"); err == nil {
		t.Error("Refresh of another package: no error")
	}
	if _, err := os.Stat(filepath.Join(other, "update-state.json")); !os.IsNotExist(err) {
		t.Errorf("cache written for another package: %v", err)
	}
	if len(paths) != 2 {
		t.Errorf("asked %v", paths)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("left %d files in the configuration directory, want the cache alone", len(entries))
	}
}

func TestOffAndPackage(t *testing.T) {
	env := map[string]string{}
	getenv := func(k string) string { return env[k] }
	if Off(getenv) || Package(getenv) != "" {
		t.Errorf("empty environment: Off %v, Package %q", Off(getenv), Package(getenv))
	}
	env[PackageEnv] = "something-else"
	if Package(getenv) != "" {
		t.Errorf("Package = %q for a package that is not the CLI's", Package(getenv))
	}
	env[PackageEnv] = "@meshy-ai/cli"
	if Package(getenv) != "@meshy-ai/cli" {
		t.Errorf("Package = %q", Package(getenv))
	}
	for _, v := range []string{OptOutEnv, "CI", "GITHUB_ACTIONS", "BUILD_NUMBER", "RUN_ID"} {
		if !Off(func(k string) string { return map[string]string{v: "1"}[k] }) {
			t.Errorf("%s set: not off", v)
		}
	}
}
