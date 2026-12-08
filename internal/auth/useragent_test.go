package auth

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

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

// Every sign-in request of a Resolver carries the run's MESHY_CLI_CLIENT:
// the Resolver hands its environment to each OAuth client (discovery, a
// device login, a refresh, a revocation).
func TestSignInSendsTheRunsClient(t *testing.T) {
	fx := newOAuthFixture(t)
	var mu sync.Mutex
	var agents []string
	h := fx.srv.Config.Handler
	fx.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		agents = append(agents, req.URL.Path+" "+req.Header.Get("User-Agent"))
		mu.Unlock()
		h.ServeHTTP(w, req)
	})
	getenv := func(k string) string {
		switch k {
		case "MESHY_CLI_CLIENT":
			return "meshy-dcc/0.2.2"
		case "MESHY_CLI_AGENT":
			return "test-agent"
		}
		return fx.getenv(k)
	}
	r := NewResolver(getenv, "", "")
	r.Now = fx.clock.Now
	r.Sleep = func(context.Context, time.Duration) error { return nil }
	ctx := t.Context()
	if _, err := r.Discover(ctx, fx.srv.BaseURL()); err != nil {
		t.Fatal(err)
	}
	if _, err := r.DeviceLogin(ctx, fx.srv.BaseURL(), "", func(DevicePrompt) {}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.redeem(ctx, fx.srv.BaseURL(), fx.login.RefreshToken); err != nil {
		t.Fatal(err)
	}
	f, err := fx.store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if revoked, err := r.Revoke(ctx, fx.srv.BaseURL(), fx.store, DefaultProfile, f.Profiles[DefaultProfile]); err != nil || !revoked {
		t.Fatalf("Revoke = %v, %v", revoked, err)
	}
	want := version.UserAgent(getenv)
	if !strings.HasSuffix(want, ") meshy-dcc/0.2.2") {
		t.Fatalf("UserAgent = %q", want)
	}
	paths := map[string]bool{}
	for _, a := range agents {
		path, ua, _ := strings.Cut(a, " ")
		paths[path] = true
		if ua != want {
			t.Errorf("%s: User-Agent %q, want %q", path, ua, want)
		}
	}
	for _, p := range []string{"/.well-known/oauth-authorization-server", "/openapi/oauth/device_authorization", "/openapi/oauth/token", "/openapi/oauth/revoke"} {
		if !paths[p] {
			t.Errorf("no request to %s among %q", p, agents)
		}
	}
}
