package auth

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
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
			o, err := newOAuth(nil, srv.URL+"/openapi/v2", nil)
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

// The client that carries refresh tokens answers a redirect and never
// follows it: the token goes to the issuer's endpoint and nowhere else.
func TestOAuthRequestsFollowNoRedirect(t *testing.T) {
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { elsewhere.Add(1) }))
	t.Cleanup(other.Close)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == MetadataPath {
			_ = json.NewEncoder(w).Encode(map[string]string{"issuer": srv.URL, "token_endpoint": srv.URL + "/openapi/oauth/token"})
			return
		}
		http.Redirect(w, r, other.URL+"/token", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(srv.Close)
	o, err := newOAuth(nil, srv.URL+"/openapi/v2", nil)
	if err != nil {
		t.Fatal(err)
	}
	ep, err := o.discover(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.refresh(t.Context(), ep, "rt_secret"); err == nil {
		t.Error("a redirected refresh succeeded")
	}
	if n := elsewhere.Load(); n != 0 {
		t.Errorf("the redirect target got %d requests, want none", n)
	}
}
