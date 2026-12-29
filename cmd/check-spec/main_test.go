package main

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/catalog/live"
)

const (
	specURL  = "https://docs.example/openapi.json"
	embedded = `{"openapi":"3.1.0","info":{"title":"T","version":"v1.9.0+aaa"},"paths":{"/v2/a":{"get":{"summary":"100% old"}}}}`
	// The same spec published again: another version, order and white space.
	republished = `{"info": {"version": "v1.10.0+aaa", "title": "T"}, "openapi": "3.1.0", "paths": {"/v2/a": {"get": {"summary": "100% old"}}}}`
	changed     = `{"openapi":"3.1.0","info":{"title":"T","version":"v1.10.0+bbb"},"paths":{"/v2/a":{"get":{"summary":"new"}}}}`
)

type transport func(*http.Request) *http.Response

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r), nil }

// publish answers a request for specURL with status and body. No sockets.
func publish(t *testing.T, status int, body string) {
	t.Helper()
	orig := live.Transport
	t.Cleanup(func() { live.Transport = orig })
	live.Transport = func(func(string) string) http.RoundTripper {
		return transport(func(r *http.Request) *http.Response {
			if r.Method != "GET" || r.URL.String() != specURL || r.Header.Get("Authorization") != "" {
				t.Errorf("unexpected request %s %s %v", r.Method, r.URL, r.Header)
			}
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header), ContentLength: -1}
		})
	}
}

func write(t *testing.T, body string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "openapi.v2.json")
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestRun(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   []string // what a problem says; none when the copy is current
		remedy string   // what the failure adds, and the warning leaves out
	}{
		{"the same bytes", 200, embedded, nil, ""},
		{"only info.version changed", 200, republished, nil, ""},
		{"other content", 200, changed, []string{"is stale", "v1.9.0+aaa", "v1.10.0+bbb"}, `"Updating it" in spec/README.md, merge that, and release from the new commit`},
		{"the docs site is down", 503, "", []string{"Cannot tell", "HTTP 503"}, "Run this check again"},
		{"a page, not a spec", 200, "<!doctype html>", []string{"Cannot tell", specURL}, "Run this check again"},
		{"a spec without paths", 200, `{"openapi":"3.1.0","info":{"version":"v2"}}`, []string{"Cannot tell", "no paths"}, "Run this check again"},
	} {
		for _, allowStale := range []bool{false, true} {
			t.Run(tc.name, func(t *testing.T) {
				publish(t, tc.status, tc.body)
				var out bytes.Buffer
				code := run(write(t, embedded), specURL, allowStale, func(string) string { return "" }, &out)

				wantCode, prefix := 0, ""
				if tc.want != nil {
					wantCode, prefix = 1, "::error "
					if allowStale {
						wantCode, prefix = 0, "::warning "
					}
				}
				got := out.String()
				if code != wantCode || !strings.HasPrefix(got, prefix) || strings.Count(got, "\n") != 1 ||
					(tc.want == nil && strings.Contains(got, "::")) || strings.Contains(got, "The release goes on") != (tc.want != nil && allowStale) {
					t.Fatalf("allowStale %v: exit %d, output %q", allowStale, code, got)
				}
				for _, w := range tc.want {
					if !strings.Contains(got, w) {
						t.Errorf("output %q does not say %q", got, w)
					}
				}
				if tc.want != nil && strings.Contains(got, tc.remedy) == allowStale {
					t.Errorf("allowStale %v: output %q, remedy %q", allowStale, got, tc.remedy)
				}
			})
		}
	}
}

// -allow-stale is for the published spec, not for a broken checkout.
func TestEmbeddedUnreadable(t *testing.T) {
	publish(t, 200, embedded)
	for name, file := range map[string]string{
		"missing":    filepath.Join(t.TempDir(), "none.json"),
		"not a spec": write(t, "{}"),
	} {
		var out bytes.Buffer
		if code := run(file, specURL, true, func(string) string { return "" }, &out); code != 1 || !strings.HasPrefix(out.String(), "::error ") {
			t.Errorf("%s: exit %d, output %q", name, code, out.String())
		}
	}
}

// The committed copy is a spec this command can read; whether it is the
// published one is for the release to check.
func TestCommittedSpec(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "spec", "openapi.v2.json"))
	if err != nil {
		t.Fatal(err)
	}
	publish(t, 200, string(b))
	var out bytes.Buffer
	if code := run(filepath.Join("..", "..", "spec", "openapi.v2.json"), specURL, false, func(string) string { return "" }, &out); code != 0 {
		t.Fatalf("exit %d, output %q", code, out.String())
	}
}

// The release runs the check in its first job, which every other waits for,
// and takes the override and a tagged commit as -allow-stale.
func TestReleaseJob(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatal(err)
	}
	workflow := strings.ReplaceAll(string(b), "\r\n", "\n")
	_, plan, _ := strings.Cut(workflow, "\n  plan:\n")
	plan, rest, ok := strings.Cut(plan, "\n  build:\n")
	if !ok || !strings.HasPrefix(rest, "    needs: plan\n") || strings.Contains(plan, "continue-on-error") {
		t.Fatal("the build does not wait for the plan job")
	}
	for _, want := range []string{
		"ALLOW_STALE: ${{ inputs.allow-stale-spec || steps.plan.outputs.tagged != '' }}",
		`run: go run ./cmd/check-spec -allow-stale="$ALLOW_STALE"`,
		`echo "tagged=$tagged"`,
	} {
		if !strings.Contains(plan, want) {
			t.Errorf("the plan job lacks %s", want)
		}
	}
}
