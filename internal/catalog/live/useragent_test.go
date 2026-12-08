package live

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
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader("{}")), Request: req}, nil
}

// The spec fetch follows redirects, so it never names the AI agent, not even
// from Meshy's docs site; it still sends MESHY_CLI_CLIENT (D-107).
func TestSpecFetchNeverNamesTheAgent(t *testing.T) {
	rt := &recordAgents{}
	orig := Transport
	t.Cleanup(func() { Transport = orig })
	Transport = func(func(string) string) http.RoundTripper { return rt }
	getenv := env(map[string]string{"MESHY_CLI_AGENT": "test-agent", "MESHY_CLI_CLIENT": "meshy-dcc/0.2.2"})
	Fetch(t.Context(), getenv, "https://docs.meshy.ai/api/v2/openapi.json")
	want := version.UserAgent(getenv)
	if len(rt.agents) != 1 || rt.agents[0] != want || strings.Contains(want, "agent ") || !strings.HasSuffix(want, " meshy-dcc/0.2.2") {
		t.Errorf("User-Agents %q, want [%q]", rt.agents, want)
	}
}
