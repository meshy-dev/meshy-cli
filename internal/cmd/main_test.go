package cmd

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"
)

// testAsCLI, when set, makes the test binary act as something other than
// the tests, so a test can run it as a child process: "cli" runs the CLI
// with the binary's arguments (view --detach starts itself this way), and
// the other values stand in for a background viewer that misbehaves.
const testAsCLI = "MESHY_TEST_AS_CLI"

// testViewIdle, with testAsCLI=cli, shortens the viewer's idle timeout.
const testViewIdle = "MESHY_TEST_VIEW_IDLE"

func TestMain(m *testing.M) {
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
