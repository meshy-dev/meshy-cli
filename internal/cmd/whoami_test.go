package cmd

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/auth"
	"github.com/meshy-dev/meshy-cli/internal/auth/oauthtest"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

// whoamiKey is the API key the auth whoami tests send.
const whoamiKey = "msy_whoami_test_key_0000"

// whoamiRequest is a request a fake site got: its host, path and bearer
// credential.
type whoamiRequest struct{ host, path, bearer string }

// userinfoSite is a fake Meshy site for auth whoami: OAuth metadata naming
// its userinfo endpoint at /oidc/userinfo, or answered 404 when
// noMetadata, and that endpoint at both /oidc/userinfo and
// /openapi/oauth/userinfo, answered by answer.
type userinfoSite struct {
	*httptest.Server
	mu   sync.Mutex
	sent []whoamiRequest
}

func newUserinfoSite(t *testing.T, noMetadata bool, answer http.HandlerFunc) *userinfoSite {
	t.Helper()
	s := &userinfoSite{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.sent = append(s.sent, whoamiRequest{r.Host, r.URL.Path, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")})
		s.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == auth.MetadataPath && !noMetadata:
			writeClaims(w, http.StatusOK, map[string]any{
				"issuer":            s.URL,
				"token_endpoint":    s.URL + "/openapi/oauth/token",
				"userinfo_endpoint": s.URL + "/oidc/userinfo",
			})
		case r.Method == http.MethodGet && (r.URL.Path == "/oidc/userinfo" || r.URL.Path == auth.UserInfoPath):
			answer(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

// requests are the requests the site got, in order.
func (s *userinfoSite) requests() []whoamiRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.sent)
}

// env is an auth environment on the site.
func (s *userinfoSite) env(t *testing.T) authEnv {
	e := newAuthEnv(t)
	e["MESHY_BASE_URL_V2"] = s.URL + "/openapi/v2"
	return e
}

func writeClaims(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// runPretty runs a command as a person at a terminal sees it.
func (e authEnv) runPretty(t *testing.T, args ...string) run {
	t.Helper()
	var out, errOut bytes.Buffer
	code := Execute(t.Context(), Options{Args: append(args, "--format", "pretty"), Stdout: &out, Stderr: &errOut,
		Getenv: func(k string) string { return e[k] }})
	return run{code, out.String(), errOut.String()}
}

// An API key gets the account id and the plan alone, from the endpoint the
// metadata names, or from the usual path when the site publishes no
// metadata.
func TestAuthWhoamiWithAnAPIKey(t *testing.T) {
	for name, c := range map[string]struct {
		noMetadata bool
		path       string
	}{
		"the endpoint the metadata names": {false, "/oidc/userinfo"},
		"no metadata: the usual path":     {true, auth.UserInfoPath},
	} {
		t.Run(name, func(t *testing.T) {
			site := newUserinfoSite(t, c.noMetadata, func(w http.ResponseWriter, r *http.Request) {
				writeClaims(w, http.StatusOK, map[string]any{"sub": "user-7", "plan": "pro"})
			})
			e := site.env(t)
			e["MESHY_API_KEY"] = whoamiKey
			r, env := e.run(t, "auth", "whoami")
			res := result(env)
			if r.code != 0 || env["command"] != "auth.whoami" || res["sub"] != "user-7" || res["plan"] != "pro" || res["kind"] != "api_key" ||
				res["base_url"] != site.URL+"/openapi/v2" {
				t.Fatalf("exit %d, envelope %v\n%s", r.code, env, r.stderr)
			}
			for _, k := range []string{"name", "email", "profile", "region"} {
				if v, ok := res[k]; !ok || v != nil {
					t.Errorf("result.%s = %v (present %v), want null", k, v, ok)
				}
			}
			got := site.requests()
			if len(got) != 2 || got[0].path != auth.MetadataPath || got[1].path != c.path || got[1].bearer != whoamiKey {
				t.Errorf("requests %+v; want the metadata, then %s with the key", got, c.path)
			}
		})
	}
}

// A login due for a refresh is refreshed first, as for any command, and
// gets every claim, the plan included.
func TestAuthWhoamiWithALogin(t *testing.T) {
	e, srv := oauthEnv(t)
	srv.Set(func(s *oauthtest.Server) {
		s.UserID, s.Name, s.Email, s.Plan = "user-7", "Ada", "ada@example.com", "pro"
	})
	dueLogin(t, e, srv)
	r, env := e.run(t, "auth", "whoami")
	res := result(env)
	if r.code != 0 || res["sub"] != "user-7" || res["name"] != "Ada" || res["email"] != "ada@example.com" || res["plan"] != "pro" ||
		res["kind"] != "oauth" || res["profile"] != "default" {
		t.Fatalf("exit %d, envelope %v\n%s", r.code, env, r.stderr)
	}
	if refreshes, _, _, _, _ := srv.Counts(); refreshes != 1 {
		t.Errorf("%d refreshes, want 1", refreshes)
	}
}

// A site that does not report plans yet: no plan, and no failure. JSON
// says null; a person sees no plan line.
func TestAuthWhoamiWithoutAPlan(t *testing.T) {
	e, srv := oauthEnv(t)
	srv.Set(func(s *oauthtest.Server) { s.UserID, s.Name, s.Email = "user-7", "Ada", "ada@example.com" })
	l := srv.Issue()
	now := time.Now()
	if _, err := e.store(t).SaveProfile(t.Context(), "work", auth.Profile{Kind: auth.KindOAuth, AccessToken: l.AccessToken, RefreshToken: l.RefreshToken,
		LoginID: "login-1", IssuedAt: now.UnixMilli(), ExpiresAt: now.Add(15 * time.Minute).UnixMilli()}); err != nil {
		t.Fatal(err)
	}

	r, env := e.run(t, "auth", "whoami", "--profile", "work")
	res := result(env)
	if v, ok := res["plan"]; r.code != 0 || !ok || v != nil || res["sub"] != "user-7" || res["profile"] != "work" {
		t.Fatalf("exit %d, envelope %v\n%s", r.code, env, r.stderr)
	}

	p := e.runPretty(t, "auth", "whoami", "--profile", "work")
	if want := "account_id: user-7\nname: Ada\nemail: ada@example.com\n"; p.code != 0 || p.stdout != want {
		t.Errorf("pretty: exit %d, stdout %q, want %q\n%s", p.code, p.stdout, want, p.stderr)
	}
	if refreshes, _, _, _, _ := srv.Counts(); refreshes != 0 {
		t.Errorf("%d refreshes of a login not due, want 0", refreshes)
	}
}

// A 401 is auth (exit 3). A login refused is signed in again; an API key
// refused may be a valid one the site does not answer there yet, so there
// is no login to run, and the hint says how to check the key.
func TestAuthWhoamiRefused(t *testing.T) {
	t.Run("a login", func(t *testing.T) {
		e, srv := oauthEnv(t)
		now := time.Now()
		// A token the site does not know (revoked, say), not due for a
		// refresh.
		if _, err := e.store(t).SaveProfile(t.Context(), "default", auth.Profile{Kind: auth.KindOAuth, AccessToken: srv.Mint("at_gone"),
			RefreshToken: "rt_gone", LoginID: "login-1", IssuedAt: now.UnixMilli(), ExpiresAt: now.Add(15 * time.Minute).UnixMilli()}); err != nil {
			t.Fatal(err)
		}
		r, env := e.run(t, "auth", "whoami")
		if r.code != output.ExitAuth || errorCode(env) != "auth" || field(env, "error.http_status") != float64(401) ||
			field(env, "error.recovery.action") != "login" || !strings.Contains(r.stderr, "meshy auth login") {
			t.Errorf("exit %d, envelope %v\n%s", r.code, env, r.stderr)
		}
		if p := e.profile(t, "default"); p == nil || p.NeedsLoginAt != 0 {
			t.Errorf("stored profile %+v; whoami must leave it as it is", p)
		}
	})
	t.Run("an API key", func(t *testing.T) {
		site := newUserinfoSite(t, false, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
			writeClaims(w, http.StatusUnauthorized, map[string]string{"error": "invalid_token"})
		})
		e := site.env(t)
		e["MESHY_API_KEY"] = whoamiKey
		r, env := e.run(t, "auth", "whoami")
		msg, _ := field(env, "error.message").(string)
		hint, _ := field(env, "error.hint").(string)
		if r.code != output.ExitAuth || errorCode(env) != "auth" || field(env, "error.recovery") != nil ||
			!strings.Contains(msg, "API keys") || !strings.Contains(hint, "meshy balance get") {
			t.Errorf("exit %d, envelope %v", r.code, env)
		}
	})
}

// A 401 to a login whose token another process refreshed meanwhile is sent
// again once, with that token, as every API request is.
func TestAuthWhoamiAfterAnotherProcessRefreshed(t *testing.T) {
	const first, second = "at-whoami-first-00000001", "at-whoami-second-0000002"
	var store *auth.Store
	saved := func(token string) auth.Profile {
		now := time.Now()
		return auth.Profile{Kind: auth.KindOAuth, AccessToken: token, RefreshToken: "rt-" + token, LoginID: "login-1",
			IssuedAt: now.UnixMilli(), ExpiresAt: now.Add(15 * time.Minute).UnixMilli()}
	}
	site := newUserinfoSite(t, false, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer "+second {
			writeClaims(w, http.StatusOK, map[string]any{"sub": "user-7", "name": "Ada"})
			return
		}
		// The refresh of another process lands before the answer.
		if _, err := store.SaveProfile(r.Context(), "default", saved(second)); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusUnauthorized)
	})
	e := site.env(t)
	store = e.store(t)
	if _, err := store.SaveProfile(t.Context(), "default", saved(first)); err != nil {
		t.Fatal(err)
	}
	r, env := e.run(t, "auth", "whoami")
	if res := result(env); r.code != 0 || res["sub"] != "user-7" || res["name"] != "Ada" {
		t.Fatalf("exit %d, envelope %v\n%s", r.code, env, r.stderr)
	}
	var bearers []string
	for _, s := range site.requests() {
		if s.path == "/oidc/userinfo" {
			bearers = append(bearers, s.bearer)
		}
	}
	if !slices.Equal(bearers, []string{first, second}) {
		t.Errorf("userinfo was sent %v, want the first token, then the second", bearers)
	}
}

// A site that does not answer in time is a network error (exit 7), which
// says so.
func TestAuthWhoamiTimesOut(t *testing.T) {
	saved := configureResolver
	t.Cleanup(func() { configureResolver = saved })
	configureResolver = func(r *auth.Resolver) {
		saved(r)
		r.UserInfoTimeout = 100 * time.Millisecond
	}
	site := newUserinfoSite(t, false, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	e := site.env(t)
	e["MESHY_API_KEY"] = whoamiKey
	r, env := e.run(t, "auth", "whoami")
	msg, _ := field(env, "error.message").(string)
	if r.code != output.ExitNetwork || errorCode(env) != "network" || field(env, "error.retryable") != true ||
		!strings.Contains(msg, "no answer within 100ms") {
		t.Errorf("exit %d, envelope %v", r.code, env)
	}
}

// On the China site every request goes to api.meshy.cn, and the result
// says so.
func TestAuthWhoamiOnTheChinaSite(t *testing.T) {
	var mu sync.Mutex
	var got []whoamiRequest
	saved := configureResolver
	t.Cleanup(func() { configureResolver = saved })
	configureResolver = func(r *auth.Resolver) {
		saved(r)
		r.HTTPClient = &http.Client{
			Transport: handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				got = append(got, whoamiRequest{r.URL.Host, r.URL.Path, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")})
				mu.Unlock()
				switch r.URL.Path {
				case auth.MetadataPath:
					writeClaims(w, http.StatusOK, map[string]any{"issuer": "https://api.meshy.cn", "token_endpoint": "https://api.meshy.cn/openapi/oauth/token",
						"userinfo_endpoint": "https://api.meshy.cn/openapi/oauth/userinfo"})
				case auth.UserInfoPath:
					writeClaims(w, http.StatusOK, map[string]any{"sub": "user-cn", "plan": "free"})
				default:
					w.WriteHeader(http.StatusNotFound)
					io.WriteString(w, `{}`)
				}
			})},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	e := newAuthEnv(t)
	e["MESHY_API_KEY"] = whoamiKey
	e["MESHY_REGION"] = "cn"
	r, env := e.run(t, "auth", "whoami")
	res := result(env)
	if r.code != 0 || res["sub"] != "user-cn" || res["plan"] != "free" || res["region"] != "cn" || res["base_url"] != "https://api.meshy.cn/openapi/v2" {
		t.Fatalf("exit %d, envelope %v\n%s", r.code, env, r.stderr)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 || got[0].host != "api.meshy.cn" || got[1].host != "api.meshy.cn" || got[1].path != auth.UserInfoPath || got[1].bearer != whoamiKey {
		t.Errorf("requests %+v; want the metadata and userinfo of api.meshy.cn, with the key", got)
	}
}
