package files

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/version"
)

// toHost sends every request, whatever its URL, to the test server at
// target.
type toHost struct{ target *url.URL }

func (h toHost) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host = h.target.Scheme, h.target.Host
	return http.DefaultTransport.RoundTrip(r)
}

// A file link may redirect anywhere, so a download never names the AI agent,
// not even from Meshy's own host; MESHY_CLI_CLIENT is still sent (D-107).
func TestDownloadNeverNamesTheAgent(t *testing.T) {
	h := textured(t)
	target, _ := url.Parse(h.srv.URL)
	getenv := func(k string) string {
		return map[string]string{"MESHY_CLI_AGENT": "test-agent", "MESHY_CLI_CLIENT": "meshy-dcc/0.2.2"}[k]
	}
	task := json.RawMessage(strings.ReplaceAll(imageTo3DTextured, "https://f.test", "https://assets.meshy.ai"))
	_, _, err := Download(t.Context(), Request{Task: task, Output: outDir(t), Rerun: "again",
		Client: &http.Client{Transport: toHost{target}}, Getenv: getenv})
	if err != nil {
		t.Fatal(err)
	}
	if len(h.reqs) == 0 {
		t.Fatal("no request")
	}
	want := version.UserAgent(getenv)
	for _, r := range h.reqs {
		if got := r.Header.Get("User-Agent"); got != want || strings.Contains(got, "agent ") {
			t.Errorf("%s: User-Agent %q, want %q", r.URL.Path, got, want)
		}
	}
}
