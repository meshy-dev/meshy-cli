package auth

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// The token endpoint receives refresh tokens: metadata that names one on
// another origin, or that is not the API origin's own, is refused before
// anything is sent there.
func TestDiscoveryRefusesEndpointsOfAnotherOrigin(t *testing.T) {
	cases := map[string]struct {
		metadata func(origin string) map[string]string
		wantCode output.Code
	}{
		"a token endpoint on another host": {func(o string) map[string]string {
			return map[string]string{"issuer": o, "token_endpoint": "https://token.example.com/openapi/oauth/token"}
		}, output.CodeProtocol},
		"a revocation endpoint on another host": {func(o string) map[string]string {
			return map[string]string{"issuer": o, "token_endpoint": o + "/openapi/oauth/token", "revocation_endpoint": "https://example.com/revoke"}
		}, output.CodeProtocol},
		"another issuer": {func(o string) map[string]string {
			return map[string]string{"issuer": "https://api.example.com", "token_endpoint": o + "/openapi/oauth/token"}
		}, output.CodeProtocol},
		"no token endpoint": {func(o string) map[string]string {
			return map[string]string{"issuer": o}
		}, output.CodeAuth},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			var srv *httptest.Server
			srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != MetadataPath {
					t.Errorf("request to %s after refused metadata", r.URL.Path)
					return
				}
				_ = json.NewEncoder(w).Encode(c.metadata(srv.URL))
			}))
			t.Cleanup(srv.Close)
			o, err := newOAuth(nil, srv.URL+"/openapi/v2")
			if err != nil {
				t.Fatal(err)
			}
			_, err = o.discover(t.Context())
			if e, ok := errors.AsType[*output.Error](err); !ok || e.Code != c.wantCode {
				t.Errorf("discover = %v; want code %s", err, c.wantCode)
			} else if c.wantCode == output.CodeProtocol && !strings.Contains(e.Message, "example.com") {
				t.Errorf("message %q does not name the refused value", e.Message)
			}
		})
	}
}
