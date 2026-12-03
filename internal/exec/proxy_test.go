package exec

import (
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/credential"
	"github.com/meshy-dev/meshy-cli/internal/operations"
	"github.com/meshy-dev/meshy-cli/internal/output"
	"github.com/meshy-dev/meshy-cli/internal/proxy/proxytest"
)

// The API's requests go through the proxy the run's environment names
// (D-099). api.example.invalid never resolves, so a request reaches the
// fake API only through the test proxy.

func TestCreateGoesThroughTheProxy(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, rigTask)
	})
	p := proxytest.Start(t, f.srv.Listener.Addr().String(), proxytest.Options{})
	x, _ := f.executor(t, map[string]string{BaseURLEnv: "http://api.example.invalid/openapi/v2", "HTTP_PROXY": p.URL})
	if _, _, err := x.Run(t.Context(), command(t, "rigging", "create"), rigRequest("https://example.com/a.glb"), Options{}); err != nil {
		t.Fatal(err)
	}
	if got := f.requests(); len(got) != 1 || got[0].Path != "/openapi/v2/rigging" || got[0].Header.Get("Authorization") != "Bearer "+testKey {
		t.Fatalf("the API got %+v", got)
	}
	if fw := p.Forwarded(); !slices.Equal(fw, []string{"api.example.invalid"}) {
		t.Errorf("the proxy forwarded %q", fw)
	}
}

// A create the proxy stopped never reached the API: it is not submitted,
// not unknown, and the error says it was the proxy.
func TestCreateStoppedAtTheProxyIsNotSubmitted(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) { w.WriteHeader(http.StatusAccepted) })
	refusing := proxytest.Start(t, f.srv.Listener.Addr().String(), proxytest.Options{Connect: http.StatusForbidden})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := "http://" + ln.Addr().String()
	ln.Close() // nothing listens: the dial to the proxy is refused
	for _, c := range []struct {
		name string
		env  map[string]string
		want string
	}{
		// HTTPS_PROXY is unset: the https: request goes to HTTP_PROXY.
		{"CONNECT refused", map[string]string{"HTTP_PROXY": refusing.URL}, "the proxy refused the request: CONNECT answered HTTP 403 (Forbidden)"},
		{"invalid value", map[string]string{"https_proxy": "http://user:s3cret@proxy.example:notaport"}, "https_proxy is not a valid proxy URL"},
		{"proxy unreachable", map[string]string{"HTTPS_PROXY": closed}, "the connection to the proxy failed: dial tcp"},
	} {
		c.env[BaseURLEnv] = "https://api.example.invalid/openapi/v2"
		x, _ := f.executor(t, c.env)
		_, _, err := x.Run(t.Context(), command(t, "rigging", "create"), rigRequest("https://example.com/a.glb"), Options{})
		e := asError(t, err)
		if e.Code != output.CodeNetwork || !strings.Contains(e.Message, c.want) || !strings.Contains(e.Message, "nothing was submitted") || strings.Contains(e.Message, "s3cret") {
			t.Errorf("%s: error %+v", c.name, e)
		}
		if recs := journal(t, x); len(recs) != 1 || recs[0].State != operations.NotSubmitted {
			t.Errorf("%s: journal %+v", c.name, recs)
		}
	}
	if len(f.requests()) != 0 {
		t.Errorf("the API got %d requests", len(f.requests()))
	}
	if c := refusing.Connects(); !slices.Equal(c, []string{"api.example.invalid:443"}) {
		t.Errorf("CONNECTs %q", c)
	}
}

func TestStreamStoppedAtTheProxySaysSo(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {})
	refusing := proxytest.Start(t, f.srv.Listener.Addr().String(), proxytest.Options{Connect: http.StatusForbidden})
	x, _ := f.executor(t, map[string]string{BaseURLEnv: "https://api.example.invalid/openapi/v2", "HTTP_PROXY": refusing.URL})
	_, err := x.Open(t.Context(), credential.Credential{Secret: testKey}, Call{Method: http.MethodGet, Path: "/v2/tasks/t-1/stream"})
	if e := asError(t, err); e.Code != output.CodeNetwork || !strings.Contains(e.Message, "GET /v2/tasks/t-1/stream: the proxy refused the request: CONNECT answered HTTP 403") {
		t.Errorf("error %+v", e)
	}
	if len(f.requests()) != 0 {
		t.Errorf("the API got %d requests", len(f.requests()))
	}
}
