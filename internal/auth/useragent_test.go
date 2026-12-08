package auth

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/version"
)

type recordAgents struct{ agents []string }

func (r *recordAgents) RoundTrip(req *http.Request) (*http.Response, error) {
	r.agents = append(r.agents, req.Header.Get("User-Agent"))
	return &http.Response{StatusCode: 404, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
}

// Sign-in never names the AI agent, not even at Meshy's own API base; it
// still sends MESHY_CLI_CLIENT (D-107).
func TestSignInNeverNamesTheAgent(t *testing.T) {
	getenv := func(k string) string {
		return map[string]string{"MESHY_CLI_AGENT": "test-agent", "MESHY_CLI_CLIENT": "meshy-dcc/0.2.2"}[k]
	}
	rt := &recordAgents{}
	o, err := newOAuth(&http.Client{Transport: rt}, "https://api.meshy.ai/openapi/v2", getenv)
	if err != nil {
		t.Fatal(err)
	}
	o.discover(t.Context())
	want := version.UserAgent(getenv)
	if len(rt.agents) == 0 || !strings.HasSuffix(want, " meshy-dcc/0.2.2") {
		t.Fatalf("requests %q, want %q", rt.agents, want)
	}
	for _, got := range rt.agents {
		if got != want || strings.Contains(got, "agent ") {
			t.Errorf("User-Agent %q, want %q", got, want)
		}
	}
}
