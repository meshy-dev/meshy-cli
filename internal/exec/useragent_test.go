package exec

import (
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/credential"
	"github.com/meshy-dev/meshy-cli/internal/version"
)

// sentTo is a transport that answers every request with a 200 and records
// where it went and the User-Agent it carried.
type sentTo struct{ hosts, agents []string }

func (s *sentTo) RoundTrip(r *http.Request) (*http.Response, error) {
	s.hosts = append(s.hosts, r.URL.Host)
	s.agents = append(s.agents, r.Header.Get("User-Agent"))
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader("{}")), Request: r}, nil
}

// An API request names the AI agent when its base is Meshy's, and only
// then; MESHY_CLI_CLIENT follows the parentheses either way (D-107).
func TestAPIRequestsNameTheAgentOnlyToMeshy(t *testing.T) {
	getenv := func(k string) string {
		return map[string]string{"MESHY_CLI_AGENT": "test-agent", "MESHY_CLI_CLIENT": "meshy-dcc/0.2.2"}[k]
	}
	plain := version.UserAgent(getenv)
	tagged := strings.Replace(plain, ")", "; agent test-agent)", 1)
	if !strings.HasSuffix(plain, ") meshy-dcc/0.2.2") || tagged == plain {
		t.Fatalf("plain %q", plain)
	}
	cred := credential.Credential{Secret: testKey, Kind: credential.APIKey, Source: credential.SourceEnv}
	for _, c := range []struct {
		base string
		want string
	}{
		{"https://api.meshy.ai/openapi/v2", tagged},
		{"https://api.meshy.cn/openapi/v2", tagged},
		{"https://api.example.com/openapi/v2", plain},
		{"http://127.0.0.1:9/openapi/v2", plain},
	} {
		rt := &sentTo{}
		x := &Executor{Getenv: getenv, Log: slog.New(slog.DiscardHandler), Transport: rt,
			Base: func() (string, error) { return c.base, nil }}
		if _, err := x.Do(t.Context(), cred, Call{Method: http.MethodGet, Path: "/v2/balance"}); err != nil {
			t.Fatal(err)
		}
		if _, err := x.Do(t.Context(), cred, Call{Method: http.MethodGet, Path: "/creative-lab/x/y/z"}); err != nil {
			t.Fatal(err)
		}
		resp, err := x.Open(t.Context(), cred, Call{Method: http.MethodGet, Path: "/v2/tasks/1/stream"})
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		for i, got := range rt.agents {
			if got != c.want {
				t.Errorf("%s request %d to %s: User-Agent %q, want %q", c.base, i, rt.hosts[i], got, c.want)
			}
		}
		if len(rt.agents) != 3 {
			t.Errorf("%s: %d requests, want 3", c.base, len(rt.agents))
		}
	}
}
