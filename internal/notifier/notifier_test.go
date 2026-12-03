package notifier

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/proxy/proxytest"
)

// parentEnv makes this test binary, copied as meshy, start the refresh of
// the package it names and exit (TestStartOutlivesItsParent).
const parentEnv = "MESHY_NOTIFIER_TEST_PARENT"

// TestMain runs this test binary as the two processes Start involves, never
// the tests: a refresh child, which refreshes the cache and notes whether
// it is detached, and the parent of TestStartOutlivesItsParent. A refresh
// child started some other way does the same and exits, so even a Start
// that ran it would not make the test binary run itself again.
func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == RefreshCommand {
		if dir := os.Getenv("MESHY_CONFIG_DIR"); dir != "" {
			_ = os.WriteFile(filepath.Join(dir, "detached"), fmt.Appendf(nil, "%v", childDetached()), 0o600)
			_ = Refresh(context.Background(), os.Getenv, dir, os.Args[2])
		}
		os.Exit(0)
	}
	if pkg := os.Getenv(parentEnv); pkg != "" {
		if err := prepareParent(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if err := Start(pkg); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// Start's child outlives the process that started it and is detached from
// it: the parent, this test binary copied as meshy, exits while the child's
// request to the registry is still unanswered, and the child then caches
// the answer. The child holds none of the parent's streams, or the parent's
// run would not end; it leads a session of its own (Unix) or has no console
// although its parent has one (Windows).
func TestStartOutlivesItsParent(t *testing.T) {
	// Buffered: with no request from the child, the test still reaches the
	// check below and fails there instead of hanging on the send.
	answer := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-answer
		io.WriteString(w, `{"version":"7.7.7"}`)
	}))
	defer srv.Close()
	defer close(answer)

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	name := "meshy"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	meshy := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(meshy, b, 0o755); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	parent := exec.CommandContext(t.Context(), meshy)
	parent.Env = append(os.Environ(), parentEnv+"=@meshy-ai/cli", "MESHY_CONFIG_DIR="+dir, RegistryEnv+"="+srv.URL)
	var out bytes.Buffer
	parent.Stdout, parent.Stderr = &out, &out
	ran := make(chan error, 1)
	go func() { ran <- parent.Run() }()
	select {
	case err := <-ran:
		if err != nil {
			t.Fatalf("parent: %v\n%s", err, out.String())
		}
	case <-time.After(time.Minute):
		t.Fatal("the parent's run did not end while its child waited: the child holds its streams")
	}

	answer <- struct{}{}
	for deadline := time.Now().Add(time.Minute); read(dir, "@meshy-ai/cli").Latest != "7.7.7"; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the child cached no answer after its parent exited")
		}
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "detached")); string(got) != "true" {
		t.Errorf("child detached: %q, want true", got)
	}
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

// The cache files of the two packages.
const (
	mainFile  = "update-state-meshy-cli.json"
	aliasFile = "update-state-meshy-ai-cli.json"
)

func writeState(t *testing.T, dir, file, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestNotice(t *testing.T) {
	dir := t.TempDir()
	if got := Notice(dir, "meshy-cli", "1.0.0"); got != "" {
		t.Errorf("no cache: %q", got)
	}
	writeState(t, dir, mainFile, `{"latest_version":"1.2.0","checked_at":1}`)
	want := "meshy-cli 1.2.0 available (current 1.0.0), run: npm install -g meshy-cli@latest"
	if got := Notice(dir, "meshy-cli", "1.0.0"); got != want {
		t.Errorf("Notice = %q, want %q", got, want)
	}
	if got := Notice(dir, "meshy-cli", "1.2.0"); got != "" {
		t.Errorf("up to date: %q", got)
	}
	// The alias knows only what its own registry entry said: a release
	// may reach meshy-cli first.
	if got := Notice(dir, "@meshy-ai/cli", "1.0.0"); got != "" {
		t.Errorf("the alias read meshy-cli's cache: %q", got)
	}
	writeState(t, dir, aliasFile, `{"latest_version":"1.1.0","checked_at":1}`)
	if got := Notice(dir, "@meshy-ai/cli", "1.0.0"); got != "@meshy-ai/cli 1.1.0 available (current 1.0.0), run: npm install -g @meshy-ai/cli@latest" {
		t.Errorf("Notice = %q", got)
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
			writeState(t, dir, mainFile, c.body)
		}
		if got := Stale(dir, "meshy-cli", now); got != c.want {
			t.Errorf("%s: Stale = %v, want %v", name, got, c.want)
		}
		// The alias's check is its own.
		if got := Stale(dir, "@meshy-ai/cli", now); !got {
			t.Errorf("%s: the alias is not due although it never checked", name)
		}
	}
}

func at(t time.Time) string {
	return fmt.Sprintf(`{"latest_version":"1.0.0","checked_at":%d}`, t.UnixMilli())
}

// A refresh that gets no answer keeps a version another refresh cached
// while it waited.
func TestRefreshKeepsAVersionCachedWhileItWaited(t *testing.T) {
	asked, fail := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(asked)
		<-fail
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	// Runs before srv.Close, which waits for the handler, also when the
	// test stops early.
	release := sync.OnceFunc(func() { close(fail) })
	defer release()
	dir := t.TempDir()
	writeState(t, dir, mainFile, `{"latest_version":"1.0.0","checked_at":1}`)
	getenv := func(k string) string { return map[string]string{RegistryEnv: srv.URL}[k] }
	done := make(chan error, 1)
	go func() { done <- Refresh(t.Context(), getenv, dir, "meshy-cli") }()
	select {
	case <-asked:
	case err := <-done:
		t.Fatalf("the refresh ended before it asked the registry: %v", err)
	}
	writeState(t, dir, mainFile, `{"latest_version":"1.3.0","checked_at":2}`)
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if s := read(dir, "meshy-cli"); s.Latest != "1.3.0" || s.CheckedAt <= 2 {
		t.Errorf("cache %+v, want 1.3.0 with this attempt's time", s)
	}
}

// The refresh asks the registry through the proxy the run's environment
// names (D-099): HTTP_PROXY, as HTTPS_PROXY is unset.
func TestRefreshGoesThroughTheProxy(t *testing.T) {
	p := proxytest.Start(t, "127.0.0.1:1", proxytest.Options{Connect: http.StatusForbidden})
	env := map[string]string{"HTTP_PROXY": p.URL, RegistryEnv: "https://registry.example.invalid"}
	if err := Refresh(t.Context(), func(k string) string { return env[k] }, t.TempDir(), "meshy-cli"); err != nil {
		t.Fatal(err)
	}
	if got := p.Connects(); !slices.Equal(got, []string{"registry.example.invalid:443"}) {
		t.Errorf("CONNECTs %q, want the registry's", got)
	}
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
	s := read(dir, "@meshy-ai/cli")
	if s.Latest != "1.2.3" || s.CheckedAt < before {
		t.Errorf("cache %+v", s)
	}
	if _, err := os.Stat(filepath.Join(dir, aliasFile)); err != nil {
		t.Errorf("the alias's cache: %v", err)
	}

	// No answer: the attempt is recorded, the known version kept.
	status = http.StatusInternalServerError
	writeState(t, dir, mainFile, `{"latest_version":"1.2.0","checked_at":1}`)
	if err := Refresh(t.Context(), getenv, dir, "meshy-cli"); err != nil {
		t.Fatal(err)
	}
	if s := read(dir, "meshy-cli"); s.Latest != "1.2.0" || s.CheckedAt < before {
		t.Errorf("after a 500: cache %+v", s)
	}
	if s := read(dir, "@meshy-ai/cli"); s.Latest != "1.2.3" {
		t.Errorf("meshy-cli's refresh changed the alias's cache: %+v", s)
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
	if entries, _ := os.ReadDir(other); len(entries) != 0 {
		t.Errorf("cache written for another package: %d files", len(entries))
	}
	if len(paths) != 2 {
		t.Errorf("asked %v", paths)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		t.Errorf("left %d files in the configuration directory, want the two caches alone", len(entries))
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
