package auth

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/output"
	"github.com/meshy-dev/meshy-cli/internal/proxy/proxytest"
)

// Sign-in goes through the proxy the run's environment names (D-099). When
// it fails there, the error says so and the hint points at the proxy
// variables, not at an API key: that would go through the same proxy.
func TestSignInStoppedAtTheProxyPointsAtTheProxy(t *testing.T) {
	refusing := proxytest.Start(t, "127.0.0.1:1", proxytest.Options{Connect: http.StatusForbidden})
	hangup := proxytest.Start(t, "127.0.0.1:1", proxytest.Options{Hangup: true})
	for _, c := range []struct {
		name, variable, value, want string
	}{
		// HTTPS_PROXY is unset: the https: request goes to HTTP_PROXY.
		{"CONNECT refused", "HTTP_PROXY", refusing.URL, "the proxy refused the request: CONNECT answered HTTP 403 (Forbidden)"},
		{"invalid value", "HTTP_PROXY", "http://user:s3cret@proxy.example:notaport", "HTTP_PROXY is not a valid proxy URL"},
		// Go does not say whether this closed at the proxy or past it.
		{"CONNECT closed unanswered", "HTTPS_PROXY", hangup.URL, "EOF"},
	} {
		getenv, _ := testEnv(t, c.variable, c.value)
		r := NewResolver(getenv, "", "")
		_, err := r.DeviceLogin(t.Context(), "https://api.example.invalid/openapi/v2", "", func(DevicePrompt) { t.Errorf("%s: prompted", c.name) })
		e, ok := errors.AsType[*output.Error](err)
		if !ok || e.Code != output.CodeNetwork || !strings.Contains(e.Message, c.want) || strings.Contains(e.Message, "s3cret") {
			t.Errorf("%s: error %#v", c.name, err)
			continue
		}
		for _, v := range []string{"HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY"} {
			if !strings.Contains(e.Hint, v) {
				t.Errorf("%s: hint %q does not name %s", c.name, e.Hint, v)
			}
		}
		if strings.Contains(strings.ToLower(e.Hint), "api key") || e.Recovery != nil && e.Recovery.Action == "use_api_key" {
			t.Errorf("%s: points at an API key: hint %q, recovery %+v", c.name, e.Hint, e.Recovery)
		}
	}
	if got := refusing.Connects(); !slices.Equal(got, []string{"api.example.invalid:443"}) {
		t.Errorf("CONNECTs %q", got)
	}
}
