package cmd

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/catalog/live"
	"github.com/meshy-dev/meshy-cli/internal/config"
)

// testAsCLI, when set, makes the test binary act as something other than
// the tests, so a test can run it as a child process: "cli" runs the CLI
// with the binary's arguments (view --detach starts itself this way), and
// the other values stand in for a background viewer that misbehaves.
const testAsCLI = "MESHY_TEST_AS_CLI"

// testViewIdle, with testAsCLI=cli, shortens the viewer's idle timeout.
const testViewIdle = "MESHY_TEST_VIEW_IDLE"

func TestMain(m *testing.M) {
	// No test reaches the docs site, starts a background refresh, or reads
	// or writes a spec cache outside the configuration directory it set.
	live.Transport = func(func(string) string) http.RoundTripper { return offline{} }
	startCatalogRefresh = func(string) error { return errors.New("no background refresh in tests") }
	catalogDir = func(getenv func(string) string) (string, error) {
		if dir := getenv(config.DirEnv); dir != "" {
			return dir, nil
		}
		return "", errors.New("no MESHY_CONFIG_DIR in this test")
	}
	switch os.Getenv(testAsCLI) {
	case "":
		os.Exit(m.Run())
	case "cli":
		if d, err := time.ParseDuration(os.Getenv(testViewIdle)); err == nil {
			viewIdleTimeout = d
		}
		os.Exit(Execute(context.Background(), Options{
			Args:   os.Args[1:],
			Stdout: os.Stdout,
			Stderr: os.Stderr,
			Getenv: os.Getenv,
		}))
	case "garbage":
		fmt.Println("listening somewhere")
		time.Sleep(time.Minute)
	case "exit3":
		os.Exit(3)
	case "silent":
		time.Sleep(time.Minute)
	}
	os.Exit(99)
}

// offline is a transport that never answers: tests run without the network.
type offline struct{}

func (offline) RoundTrip(r *http.Request) (*http.Response, error) {
	return nil, fmt.Errorf("%s: no network in tests", r.URL.Host)
}
