// Command check-spec fails when spec/openapi.v2.json, the copy of the API
// spec a release embeds, is not the spec the docs site publishes now.
// release.yml runs it before it builds anything. Run it from the module root:
//
//	go run ./cmd/check-spec [-allow-stale]
//
// The docs site also publishes the same spec again under a new info.version,
// so two copies that differ only there count as the same spec. With
// -allow-stale, a stale copy, or a published spec that cannot be read, is a
// warning. A problem is printed as a GitHub Actions annotation; the exit
// status is 1 when the check fails. It sends no credential.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"reflect"
	"strings"
	"time"

	"github.com/meshy-dev/meshy-cli/apiv2/spec"
	"github.com/meshy-dev/meshy-cli/internal/catalog/live"
)

const specFile = "spec/openapi.v2.json"

func main() {
	allowStale := flag.Bool("allow-stale", false, "warn instead of failing, for an urgent release")
	flag.Parse()
	os.Exit(run(specFile, live.GlobalURL, *allowStale, os.Getenv, os.Stdout))
}

// run compares the spec in file with the one published at url and returns
// the exit status.
func run(file, url string, allowStale bool, getenv func(string) string, stdout io.Writer) int {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	b, err := os.ReadFile(file)
	if err != nil {
		annotate(stdout, "error", fmt.Sprintf("Cannot read the embedded spec: %v", err))
		return 1
	}
	embedded, embeddedVersion, err := parse(b)
	if err != nil {
		annotate(stdout, "error", fmt.Sprintf("Cannot read the embedded spec: %s: %v", file, err))
		return 1
	}

	// problem is what is wrong, and remedy what to do before starting again. A
	// run that goes on is not told the remedy: when it resumes a tagged
	// release, no new commit can release that version.
	var problem, remedy string
	published, publishedVersion, err := fetch(ctx, url, getenv)
	switch {
	case err != nil:
		problem = fmt.Sprintf("Cannot tell whether %s is stale: %v.", file, err)
		remedy = "Run this check again once the docs site answers."
	case !reflect.DeepEqual(embedded, published):
		problem = fmt.Sprintf("%s is stale: it is %s, and %s publishes %s with other content.",
			file, embeddedVersion, url, publishedVersion)
		remedy = "Refresh it with the commands under \"Updating it\" in spec/README.md, merge that, and release from the new commit."
	default:
		fmt.Fprintf(stdout, "%s (%s) is the spec %s publishes (%s)\n", file, embeddedVersion, url, publishedVersion)
		return 0
	}
	if allowStale {
		annotate(stdout, "warning", problem+" The release goes on with this copy; refresh it before the next one.")
		return 0
	}
	annotate(stdout, "error", problem+" "+remedy)
	return 1
}

// fetch gets the spec published at url and parses it.
func fetch(ctx context.Context, url string, getenv func(string) string) (map[string]any, string, error) {
	b, err := live.Fetch(ctx, getenv, url)
	if err != nil {
		return nil, "", err
	}
	content, version, err := parse(b)
	if err != nil {
		return nil, "", fmt.Errorf("%s: %w", url, err)
	}
	return content, version, nil
}

// parse reads a spec as the CLI reads one at run time, and returns what it
// holds without its info.version, and that version.
func parse(b []byte) (map[string]any, string, error) {
	doc, err := spec.Parse(b)
	if err != nil {
		return nil, "", err
	}
	var content map[string]any
	if err := json.Unmarshal(b, &content); err != nil {
		return nil, "", err
	}
	if info, ok := content["info"].(map[string]any); ok {
		delete(info, "version")
	}
	return content, doc.Version(), nil
}

// annotate prints msg as a GitHub Actions annotation.
func annotate(w io.Writer, level, msg string) {
	msg = strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A").Replace(msg)
	fmt.Fprintf(w, "::%s title=check-spec::%s\n", level, msg)
}
