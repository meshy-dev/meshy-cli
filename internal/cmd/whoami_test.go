package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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

// printsNo fails t when r printed one of secrets, on stdout (the JSON
// envelope included) or on stderr.
func printsNo(t *testing.T, r run, secrets ...string) {
	t.Helper()
	for _, s := range secrets {
		if strings.Contains(r.stdout, s) || strings.Contains(r.stderr, s) {
			t.Errorf("the run printed the credential %q\nstdout: %s\nstderr: %s", s, r.stdout, r.stderr)
		}
	}
}

// apiKeyClaims is what the site sends a full-access API key at userinfo:
// the claims a login granted openid, profile and email gets.
func apiKeyClaims() map[string]any {
	return map[string]any{"sub": "user-7", "name": "Ada", "picture": "https://example.com/ada.png",
		"email": "ada@example.com", "email_verified": true, "plan": "pro"}
}

// roundTripFunc is an http.RoundTripper that is a function.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A full-access API key gets every claim a login does, from the endpoint
// the metadata names, or from the usual path when the site publishes no
// metadata; JSON and pretty show them as for a login.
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
				writeClaims(w, http.StatusOK, apiKeyClaims())
			})
			e := site.env(t)
			e["MESHY_API_KEY"] = whoamiKey
			r, env := e.run(t, "auth", "whoami")
			res := result(env)
			if r.code != 0 || env["command"] != "auth.whoami" || res["sub"] != "user-7" || res["name"] != "Ada" || res["email"] != "ada@example.com" ||
				res["plan"] != "pro" || res["kind"] != "api_key" || res["base_url"] != site.URL+"/openapi/v2" {
				t.Fatalf("exit %d, envelope %v\n%s", r.code, env, r.stderr)
			}
			for _, k := range []string{"profile", "region"} {
				if v, ok := res[k]; !ok || v != nil {
					t.Errorf("result.%s = %v (present %v), want null", k, v, ok)
				}
			}
			got := site.requests()
			if len(got) != 2 || got[0].path != auth.MetadataPath || got[1].path != c.path || got[1].bearer != whoamiKey {
				t.Errorf("requests %+v; want the metadata, then %s with the key", got, c.path)
			}
			printsNo(t, r, whoamiKey)

			p := e.runPretty(t, "auth", "whoami")
			if want := "account_id: user-7\nname: Ada\nemail: ada@example.com\nplan: pro\n"; p.code != 0 || p.stdout != want {
				t.Errorf("pretty: exit %d, stdout %q, want %q\n%s", p.code, p.stdout, want, p.stderr)
			}
			printsNo(t, p, whoamiKey)
		})
	}
}

// A key read from --api-key-file is sent as one in MESHY_API_KEY is.
func TestAuthWhoamiWithAKeyFile(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "keys.env")
	if err := os.WriteFile(keyFile, []byte("MESHY_API_KEY="+whoamiKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	site := newUserinfoSite(t, false, func(w http.ResponseWriter, r *http.Request) {
		writeClaims(w, http.StatusOK, apiKeyClaims())
	})
	r, env := site.env(t).run(t, "auth", "whoami", "--api-key-file", keyFile)
	res := result(env)
	if v, ok := res["profile"]; r.code != 0 || res["sub"] != "user-7" || res["email"] != "ada@example.com" || res["plan"] != "pro" || res["kind"] != "api_key" ||
		!ok || v != nil {
		t.Fatalf("exit %d, envelope %v\n%s", r.code, env, r.stderr)
	}
	if got := site.requests(); len(got) != 2 || got[1].path != "/oidc/userinfo" || got[1].bearer != whoamiKey {
		t.Errorf("requests %+v; want the metadata, then userinfo with the key from the file", got)
	}
	printsNo(t, r, whoamiKey)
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
		gone := srv.Mint("at_gone")
		if _, err := e.store(t).SaveProfile(t.Context(), "default", auth.Profile{Kind: auth.KindOAuth, AccessToken: gone,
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
		printsNo(t, r, gone, "rt_gone")
	})
	t.Run("a host app's login", func(t *testing.T) {
		// A host app's token, which the CLI cannot refresh: the host signs
		// in again.
		const host = "hostheader.hostclaims.hostsignature"
		site := newUserinfoSite(t, false, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
			writeClaims(w, http.StatusUnauthorized, map[string]string{"error": "invalid_token"})
		})
		e := site.env(t)
		e[auth.HostCredentialEnv] = host
		r, env := e.run(t, "auth", "whoami")
		hint, _ := field(env, "error.hint").(string)
		if r.code != output.ExitAuth || errorCode(env) != "auth" || field(env, "error.http_status") != float64(401) ||
			field(env, "error.recovery.action") != "login" || field(env, "error.recovery.command") != nil ||
			!strings.Contains(hint, "host app that sets "+auth.HostCredentialEnv) {
			t.Errorf("exit %d, envelope %v", r.code, env)
		}
		if got := site.requests(); len(got) != 2 || got[1].path != "/oidc/userinfo" || got[1].bearer != host {
			t.Errorf("requests %+v; want the metadata, then userinfo once with the host's token", got)
		}
		printsNo(t, r, host)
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
		printsNo(t, r, whoamiKey)
	})
}

// A 403 is server (exit 1), as from the API. An API key restricted to some
// permissions, or sent from an address outside its IP allowlist, gets a
// hint saying which; another 403 gets none. The site's code is in the
// details either way.
func TestAuthWhoamiForbidden(t *testing.T) {
	for name, c := range map[string]struct {
		code, description, hint string
	}{
		"a restricted key": {"scope_not_granted",
			"This credential is limited to some permissions, which only API v2 (/openapi/v2) honors", "takes a key with full access"},
		"an address outside the allowlist": {"ip_not_authorized",
			"Request address 203.0.113.7 is not in this API key's IP allowlist", "not in the API key's IP allowlist"},
		"another refusal": {"forbidden", "This account cannot use the API", ""},
	} {
		t.Run(name, func(t *testing.T) {
			site := newUserinfoSite(t, false, func(w http.ResponseWriter, r *http.Request) {
				writeClaims(w, http.StatusForbidden, map[string]string{"error": c.code, "error_description": c.description})
			})
			e := site.env(t)
			e["MESHY_API_KEY"] = whoamiKey
			r, env := e.run(t, "auth", "whoami")
			msg, _ := field(env, "error.message").(string)
			hint, _ := field(env, "error.hint").(string)
			if r.code != output.ExitGeneric || errorCode(env) != "server" || field(env, "error.http_status") != float64(403) ||
				field(env, "error.retryable") != false || field(env, "error.recovery") != nil ||
				field(env, "error.details.oauth_error") != c.code || !strings.Contains(msg, c.description) {
				t.Errorf("exit %d, envelope %v", r.code, env)
			}
			switch {
			case c.hint == "" && hint != "":
				t.Errorf("hint %q; want none", hint)
			case c.hint != "" && (!strings.Contains(hint, c.hint) || !strings.Contains(r.stderr, "hint: "+hint)):
				t.Errorf("hint %q, stderr %q; want a hint that says %q", hint, r.stderr, c.hint)
			}
			printsNo(t, r, whoamiKey)
		})
	}
}

// Other statuses take their codes as API responses do: a 404 is not_found,
// a 429 rate_limit and a 5xx server, the last two retryable.
func TestAuthWhoamiStatuses(t *testing.T) {
	for name, c := range map[string]struct {
		status, exit   int
		code, recovery string
		retryable      bool
	}{
		"404": {http.StatusNotFound, output.ExitNotFound, "not_found", "", false},
		"429": {http.StatusTooManyRequests, output.ExitRateLimit, "rate_limit", "wait", true},
		"503": {http.StatusServiceUnavailable, output.ExitGeneric, "server", "retry", true},
	} {
		t.Run(name, func(t *testing.T) {
			site := newUserinfoSite(t, false, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(c.status) })
			e := site.env(t)
			e["MESHY_API_KEY"] = whoamiKey
			r, env := e.run(t, "auth", "whoami")
			var recovery any
			if c.recovery != "" {
				recovery = c.recovery
			}
			if r.code != c.exit || errorCode(env) != c.code || field(env, "error.http_status") != float64(c.status) ||
				field(env, "error.retryable") != c.retryable || field(env, "error.recovery.action") != recovery {
				t.Errorf("exit %d, envelope %v; want exit %d, %s", r.code, env, c.exit, c.code)
			}
			printsNo(t, r, whoamiKey)
		})
	}
}

// A redirect is answered, never followed: the credential goes nowhere else.
func TestAuthWhoamiFollowsNoRedirect(t *testing.T) {
	elsewhere := newUserinfoSite(t, true, func(w http.ResponseWriter, r *http.Request) {
		writeClaims(w, http.StatusOK, map[string]any{"sub": "user-7"})
	})
	site := newUserinfoSite(t, false, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+auth.UserInfoPath, http.StatusFound)
	})
	e := site.env(t)
	e["MESHY_API_KEY"] = whoamiKey
	r, env := e.run(t, "auth", "whoami")
	if r.code != output.ExitGeneric || errorCode(env) != "server" || field(env, "error.http_status") != float64(http.StatusFound) {
		t.Errorf("exit %d, envelope %v", r.code, env)
	}
	if got := elsewhere.requests(); len(got) != 0 {
		t.Errorf("the redirect was followed: %+v", got)
	}
	printsNo(t, r, whoamiKey)
}

// A metadata request that got no answer stops the run: userinfo would go
// to the same origin, so it is not asked at the usual path either.
func TestAuthWhoamiStopsWhenTheMetadataGetsNoAnswer(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	saved := configureResolver
	t.Cleanup(func() { configureResolver = saved })
	configureResolver = func(r *auth.Resolver) {
		saved(r)
		r.HTTPClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			mu.Lock()
			paths = append(paths, req.URL.Path)
			mu.Unlock()
			return nil, errors.New("connection reset by peer")
		})}
	}
	e := newAuthEnv(t)
	e["MESHY_API_KEY"] = whoamiKey
	r, env := e.run(t, "auth", "whoami")
	msg, _ := field(env, "error.message").(string)
	if r.code != output.ExitNetwork || errorCode(env) != "network" || field(env, "error.retryable") != true ||
		!strings.Contains(msg, "OAuth metadata") {
		t.Errorf("exit %d, envelope %v", r.code, env)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(paths, []string{auth.MetadataPath}) {
		t.Errorf("requests to %v; want the metadata alone", paths)
	}
	printsNo(t, r, whoamiKey)
}

// Neither an API key nor a login's token is ever printed, whatever the site
// answers: not in the result, an error, a hint or a debug line, in JSON or
// for a person.
func TestAuthWhoamiNeverPrintsTheCredential(t *testing.T) {
	const host = "hostheader.hostclaims.hostsignature"
	answers := map[string]http.HandlerFunc{
		"200": func(w http.ResponseWriter, r *http.Request) {
			writeClaims(w, http.StatusOK, map[string]any{"sub": "user-7", "name": "Ada", "email": "ada@example.com", "plan": "pro"})
		},
		"401": func(w http.ResponseWriter, r *http.Request) {
			writeClaims(w, http.StatusUnauthorized, map[string]string{"error": "invalid_token"})
		},
		"403": func(w http.ResponseWriter, r *http.Request) {
			writeClaims(w, http.StatusForbidden, map[string]string{"error": "scope_not_granted", "error_description": "restricted"})
		},
		"503": func(w http.ResponseWriter, r *http.Request) {
			writeClaims(w, http.StatusServiceUnavailable, map[string]string{"error": "temporarily_unavailable"})
		},
	}
	credentials := map[string]string{"MESHY_API_KEY": whoamiKey, auth.HostCredentialEnv: host}
	for status, answer := range answers {
		for variable, secret := range credentials {
			t.Run(status+" to "+variable, func(t *testing.T) {
				site := newUserinfoSite(t, false, answer)
				e := site.env(t)
				e[variable] = secret
				r, _ := e.run(t, "auth", "whoami", "--debug")
				printsNo(t, r, secret)
				printsNo(t, e.runPretty(t, "auth", "whoami", "--debug"), secret)
				if got := site.requests(); len(got) != 4 || got[1].bearer != secret {
					t.Errorf("requests %+v; want userinfo sent %s's credential", got, variable)
				}
			})
		}
	}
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
	printsNo(t, r, first, second)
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
					writeClaims(w, http.StatusOK, map[string]any{"sub": "user-cn", "name": "Lin", "email": "lin@example.com", "email_verified": true, "plan": "free"})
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
