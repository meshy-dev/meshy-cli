package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/auth"
	"github.com/meshy-dev/meshy-cli/internal/catalog"
	"github.com/meshy-dev/meshy-cli/internal/catalog/live"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

// specServer is the docs site for CLI runs: it serves a spec over TLS and
// counts the requests.
type specServer struct {
	srv    *httptest.Server
	hits   atomic.Int32
	mu     sync.Mutex
	body   []byte
	status int
}

func newSpecServer(t *testing.T, body []byte) *specServer {
	t.Helper()
	s := &specServer{body: body, status: http.StatusOK}
	s.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.hits.Add(1)
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.status != http.StatusOK {
			w.WriteHeader(s.status)
			return
		}
		w.Write(s.body)
	}))
	t.Cleanup(s.srv.Close)
	orig := live.Transport
	t.Cleanup(func() { live.Transport = orig })
	live.Transport = func(func(string) string) http.RoundTripper { return s.srv.Client().Transport }
	return s
}

func (s *specServer) set(body []byte, status int) {
	s.mu.Lock()
	s.body, s.status = body, status
	s.mu.Unlock()
}

// specDoc is the committed spec, decoded, for a test to change.
func specDoc(t *testing.T) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "spec", "openapi.v2.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func specJSON(t *testing.T, doc map[string]any) []byte {
	t.Helper()
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// nextSpec is the committed spec as the API might publish it next: remesh
// takes a finish, and there is a new create, gadgets create, with a scope
// of its own.
func nextSpec(t *testing.T) []byte {
	t.Helper()
	doc := specDoc(t)
	doc["info"].(map[string]any)["version"] = "v-next"
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	schemas["RemeshRequest"].(map[string]any)["properties"].(map[string]any)["finish"] = map[string]any{
		"type": "string", "description": "The surface finish.",
	}
	paths := doc["paths"].(map[string]any)
	remesh := paths["/v2/remesh"].(map[string]any)["post"].(map[string]any)
	gadget := map[string]any{}
	for k, v := range remesh {
		gadget[k] = v
	}
	gadget["operationId"] = "createGadgetTask"
	gadget["summary"] = "Create a gadget"
	gadget["x-meshy-scopes"] = []any{"gadget:create"}
	paths["/v2/gadgets"] = map[string]any{"post": gadget}
	scheme := doc["components"].(map[string]any)["securitySchemes"].(map[string]any)
	for _, s := range scheme {
		if sc, ok := s.(map[string]any)["x-meshy-scopes"].([]any); ok {
			s.(map[string]any)["x-meshy-scopes"] = append(sc, "gadget:create")
		}
	}
	return specJSON(t, doc)
}

// catalogEnv is the environment of runs against a and the docs site s.
func catalogEnv(t *testing.T, a *api, s *specServer) map[string]string {
	env := a.env(t)
	env[live.URLEnv] = s.srv.URL + "/api/v2/openapi.json"
	return env
}

func acceptAll(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusAccepted)
	io.WriteString(w, createdTask)
}

func catalogMetaOf(t *testing.T, r run) map[string]any {
	t.Helper()
	m, _ := r.envelope(t)["meta"].(map[string]any)
	c, _ := m["catalog"].(map[string]any)
	if c == nil {
		t.Fatalf("no meta.catalog:\n%s", r.stdout)
	}
	return c
}

var remeshFinish = []string{"remesh", "create", "--input-task-id", "0193a1b2-0000-7000-8000-0000000000aa", "--target-polycount", "30000", "--finish", "matte", "--format", "json"}

// A flag the embedded catalog lacks fetches the spec, once, and the run
// sends it; the runs after it use the cache without fetching.
func TestAnUnknownFlagFetchesTheSpec(t *testing.T) {
	a := newAPI(t, acceptAll)
	s := newSpecServer(t, nextSpec(t))
	env := catalogEnv(t, a, s)

	r := runEnv(t, env, remeshFinish...)
	if r.code != 0 {
		t.Fatalf("exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	if got := a.requests(); len(got) != 1 || !strings.Contains(got[0], `"finish":"matte"`) {
		t.Fatalf("requests = %q", got)
	}
	m := catalogMetaOf(t, r)
	if m["source"] != "remote" || m["version"] != "v-next" || m["url"] != env[live.URLEnv] {
		t.Fatalf("meta.catalog = %v", m)
	}
	if s.hits.Load() != 1 {
		t.Fatalf("spec fetched %d times", s.hits.Load())
	}

	r = runEnv(t, env, remeshFinish...)
	if r.code != 0 || s.hits.Load() != 1 || catalogMetaOf(t, r)["source"] != "remote" {
		t.Fatalf("second run: exit %d, %d fetches\n%s", r.code, s.hits.Load(), r.stderr)
	}
}

// A command the embedded catalog lacks: its run, its --help, meshy schema,
// and the help of its group.
func TestAnUnknownCommandFetchesTheSpec(t *testing.T) {
	create := []string{"gadgets", "create", "--input-task-id", "0193a1b2-0000-7000-8000-0000000000aa", "--target-polycount", "30000", "--format", "json"}
	cases := []struct {
		name  string
		args  []string
		check func(t *testing.T, r run, a *api)
	}{
		{"run", create, func(t *testing.T, r run, a *api) {
			if got := a.requests(); len(got) != 1 || !strings.HasPrefix(got[0], "POST /openapi/v2/gadgets ") {
				t.Fatalf("requests = %q", got)
			}
		}},
		{"help", []string{"gadgets", "create", "--help"}, func(t *testing.T, r run, a *api) {
			for _, want := range []string{"Create a gadget", "--target-polycount", "Billing: may spend credits"} {
				if !strings.Contains(r.stdout, want) {
					t.Errorf("help lacks %q:\n%s", want, r.stdout)
				}
			}
		}},
		{"group help", []string{"gadgets", "--help"}, func(t *testing.T, r run, a *api) {
			if !strings.Contains(r.stdout, "create") || strings.Contains(r.stdout, "Meshy command-line interface for the Meshy API") {
				t.Fatalf("not the gadgets help:\n%s", r.stdout)
			}
		}},
		{"schema", []string{"schema", "gadgets", "create", "--format", "json"}, func(t *testing.T, r run, a *api) {
			res := r.envelope(t)["result"].(map[string]any)
			if res["command"] != "gadgets.create" || res["billing"] != catalog.BillingMayCharge {
				t.Fatalf("schema = %v", res)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := newAPI(t, acceptAll)
			s := newSpecServer(t, nextSpec(t))
			r := runEnv(t, catalogEnv(t, a, s), tc.args...)
			if r.code != 0 || s.hits.Load() != 1 {
				t.Fatalf("exit %d, %d fetches\n%s%s", r.code, s.hits.Load(), r.stdout, r.stderr)
			}
			tc.check(t, r, a)
		})
	}
}

// What a spec fetch cannot help with fails as before, and is not fetched
// for again within a minute.
func TestAnUnknownFlagTheSpecLacks(t *testing.T) {
	a := newAPI(t, acceptAll)
	s := newSpecServer(t, nextSpec(t))
	env := catalogEnv(t, a, s)
	args := []string{"remesh", "create", "--no-such-flag", "x", "--format", "json"}

	for i := range 2 {
		r := runEnv(t, env, args...)
		env := r.envelope(t)
		if r.code != output.ExitUsage || !strings.Contains(env["error"].(map[string]any)["message"].(string), "unknown flag: --no-such-flag") {
			t.Fatalf("run %d: exit %d\n%s", i, r.code, r.stdout)
		}
		if n := s.hits.Load(); n != 1 {
			t.Fatalf("run %d: %d fetches, want 1", i, n)
		}
	}
	if len(a.requests()) != 0 {
		t.Fatalf("requests = %q", a.requests())
	}
}

func TestADocsSiteThatDoesNotAnswer(t *testing.T) {
	a := newAPI(t, acceptAll)
	s := newSpecServer(t, nil)
	s.set(nil, http.StatusServiceUnavailable)
	env := catalogEnv(t, a, s)

	r := runEnv(t, env, remeshFinish...)
	if r.code != output.ExitUsage || s.hits.Load() != 1 || catalogMetaOf(t, r)["source"] != "embedded" {
		t.Fatalf("exit %d, %d fetches\n%s", r.code, s.hits.Load(), r.stdout)
	}
	// The run before it tried a minute ago: this one does not wait.
	r = runEnv(t, env, remeshFinish...)
	if r.code != output.ExitUsage || s.hits.Load() != 1 {
		t.Fatalf("exit %d, %d fetches", r.code, s.hits.Load())
	}
	r = runEnv(t, env, "catalog", "status", "--format", "json")
	res := r.envelope(t)["result"].(map[string]any)
	if res["source"] != "embedded" || res["reason"] != live.ReasonNoCache || !strings.Contains(res["last_error"].(string), "HTTP 503") {
		t.Fatalf("status = %v", res)
	}
}

func TestPinnedToTheEmbeddedCatalog(t *testing.T) {
	a := newAPI(t, acceptAll)
	s := newSpecServer(t, nextSpec(t))
	env := catalogEnv(t, a, s)
	if r := runEnv(t, env, "catalog", "refresh", "--format", "json"); r.code != 0 {
		t.Fatalf("refresh: exit %d\n%s", r.code, r.stdout)
	}
	env[live.CatalogEnv] = "embedded"

	r := runEnv(t, env, remeshFinish...)
	if r.code != output.ExitUsage || s.hits.Load() != 1 {
		t.Fatalf("exit %d, %d fetches", r.code, s.hits.Load())
	}
	base, _ := catalog.Load()
	m := catalogMetaOf(t, r)
	if m["source"] != "embedded" || m["version"] != base.Spec.Version || m["sha256"] != base.Spec.SHA256 || m["url"] != nil {
		t.Fatalf("meta.catalog = %v", m)
	}
	r = runEnv(t, env, "catalog", "status", "--format", "json")
	if res := r.envelope(t)["result"].(map[string]any); res["reason"] != live.ReasonPinned || res["cached"] == nil {
		t.Fatalf("status = %v", res)
	}

	env[live.CatalogEnv] = "builtin"
	r = runEnv(t, env, "schema", "--format", "json")
	if r.code != output.ExitUsage || !strings.Contains(r.stdout, "MESHY_CATALOG must be") {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
}

func TestCatalogRefreshAndStatus(t *testing.T) {
	a := newAPI(t, acceptAll)
	s := newSpecServer(t, nextSpec(t))
	env := catalogEnv(t, a, s)

	r := runEnv(t, env, "catalog", "status", "--format", "json")
	res := r.envelope(t)["result"].(map[string]any)
	if r.code != 0 || res["source"] != "embedded" || res["reason"] != live.ReasonNoCache || res["cached"] != nil || res["refresh_due"] != true || s.hits.Load() != 0 {
		t.Fatalf("status before: exit %d %v", r.code, res)
	}

	r = runEnv(t, env, "catalog", "refresh", "--format", "json")
	res = r.envelope(t)["result"].(map[string]any)
	if r.code != 0 || res["changed"] != true || res["before"] != nil || res["after"].(map[string]any)["version"] != "v-next" ||
		!slices.Contains(res["added_commands"].([]any), any("gadgets create")) || res["in_use"] != "remote" {
		t.Fatalf("refresh: exit %d %v", r.code, res)
	}
	if !slices.ContainsFunc(res["notes"].([]any), func(n any) bool {
		m := n.(map[string]any)
		return m["kind"] == "billing_assumed" && m["command"] == "gadgets.create"
	}) {
		t.Fatalf("notes = %v", res["notes"])
	}

	r = runEnv(t, env, "catalog", "status", "--format", "json")
	res = r.envelope(t)["result"].(map[string]any)
	if res["source"] != "remote" || res["spec"].(map[string]any)["version"] != "v-next" || res["extensions"] != true ||
		res["refresh_due"] != false || res["cache_file"] == nil || !slices.Contains(res["added_commands"].([]any), any("gadgets create")) {
		t.Fatalf("status after: %v", res)
	}

	// The same spec again changes nothing.
	r = runEnv(t, env, "catalog", "refresh", "--format", "json")
	if res := r.envelope(t)["result"].(map[string]any); res["changed"] != false || res["before"] == nil {
		t.Fatalf("refresh again: %v", res)
	}

	// The login asks for the union of the new catalog's scopes.
	rc := loadRunCatalog(Options{Getenv: func(k string) string { return env[k] }})
	if scope := loginScope(rc.catalog()); !slices.Contains(strings.Fields(scope), "gadget:create") {
		t.Fatalf("login scope = %q", scope)
	}
}

func TestCatalogRefreshErrors(t *testing.T) {
	a := newAPI(t, acceptAll)
	s := newSpecServer(t, nextSpec(t))
	env := catalogEnv(t, a, s)

	for _, tc := range []struct {
		name   string
		body   []byte
		status int
		code   output.Code
	}{
		{"not answered", nil, http.StatusBadGateway, output.CodeNetwork},
		{"not a spec", []byte(`{"openapi": "3.1.0"`), http.StatusOK, output.CodeProtocol},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.set(tc.body, tc.status)
			r := runEnv(t, env, "catalog", "refresh", "--format", "json")
			e := r.envelope(t)["error"].(map[string]any)
			if r.code != output.ExitCode(tc.code) || e["code"] != string(tc.code) || !strings.Contains(e["hint"].(string), "keeps using the embedded catalog") {
				t.Fatalf("exit %d\n%s", r.code, r.stdout)
			}
		})
	}

	env[live.URLEnv] = "http://docs.example/openapi.json"
	r := runEnv(t, env, "catalog", "refresh", "--format", "json")
	if r.code != output.ExitUsage || !strings.Contains(r.stdout, "MESHY_SPEC_URL must be an https URL") {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
	r = runEnv(t, env, "catalog", "status", "--format", "json")
	if res := r.envelope(t)["result"].(map[string]any); res["reason"] != live.ReasonBadURL {
		t.Fatalf("status = %v", res)
	}
}

// A spec without the x-meshy-* extensions (the docs site before it
// publishes them) still gives every command, and --debug says what its
// build assumed.
func TestASpecWithoutExtensions(t *testing.T) {
	var strip func(v any) any
	strip = func(v any) any {
		switch x := v.(type) {
		case map[string]any:
			out := map[string]any{}
			for k, e := range x {
				if !strings.HasPrefix(k, "x-meshy-") {
					out[k] = strip(e)
				}
			}
			return out
		case []any:
			for i := range x {
				x[i] = strip(x[i])
			}
		}
		return v
	}
	var nextDoc map[string]any
	if err := json.Unmarshal(nextSpec(t), &nextDoc); err != nil {
		t.Fatal(err)
	}
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"data":[],"has_more":false}`)
	})
	s := newSpecServer(t, specJSON(t, strip(nextDoc).(map[string]any)))
	env := catalogEnv(t, a, s)
	if r := runEnv(t, env, "catalog", "refresh", "--format", "json"); r.code != 0 {
		t.Fatalf("refresh: exit %d\n%s", r.code, r.stdout)
	}

	r := runEnv(t, env, "tasks", "list", "--format", "json", "--debug")
	if r.code != 0 || catalogMetaOf(t, r)["source"] != "remote" {
		t.Fatalf("tasks list: exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	for _, want := range []string{"no x-meshy-* extensions", "kind=scopes_unknown command=gadgets.create", "kind=billing_assumed"} {
		if !strings.Contains(r.stderr, want) {
			t.Errorf("--debug lacks %q:\n%s", want, r.stderr)
		}
	}
	r = runEnv(t, env, "catalog", "status", "--format", "json")
	if res := r.envelope(t)["result"].(map[string]any); res["extensions"] != false {
		t.Fatalf("status = %v", res)
	}
}

// A run starts the background refresh when the cache is due, and not again
// while that one may still be running.
func TestBackgroundRefresh(t *testing.T) {
	a := newAPI(t, acceptAll)
	s := newSpecServer(t, nextSpec(t))
	env := catalogEnv(t, a, s)
	var started []string
	orig := startCatalogRefresh
	t.Cleanup(func() { startCatalogRefresh = orig })
	startCatalogRefresh = func(url string) error { started = append(started, url); return nil }

	// A run that neither sent a request to the API nor looked commands up
	// in meshy schema starts none: a local command, a dry run, a usage
	// error, doctor without --check-api.
	runEnv(t, env, "operations", "list", "--format", "json")
	runEnv(t, env, "remesh", "create", "--input-task-id", "x", "--dry-run", "--format", "json")
	runEnv(t, env, "schema", "--format", "bogus")
	runEnv(t, env, "balance", "get", "--format", "bogus")
	runEnv(t, env, "doctor", "--format", "json")
	if len(started) != 0 {
		t.Fatalf("started %q", started)
	}
	// meshy schema, where the commands are looked up, starts one, and the
	// runs that follow it start none while it may still run.
	runEnv(t, env, "schema", "--format", "json")
	if !slices.Equal(started, []string{env[live.URLEnv]}) {
		t.Fatalf("schema started %q", started)
	}
	runEnv(t, env, "balance", "get", "--format", "json")
	if len(started) != 1 || s.hits.Load() != 0 {
		t.Fatalf("started %q, %d fetches", started, s.hits.Load())
	}

	// The child it starts fetches and caches the spec, printing nothing.
	var out, errOut strings.Builder
	code := Execute(t.Context(), Options{Args: []string{live.RefreshCommand, started[0]}, Stdout: &out, Stderr: &errOut,
		Getenv: func(k string) string { return env[k] }})
	if code != 0 || out.Len() != 0 || errOut.Len() != 0 || s.hits.Load() != 1 {
		t.Fatalf("child: exit %d, %d fetches\n%s%s", code, s.hits.Load(), out.String(), errOut.String())
	}
	r := runEnv(t, env, "balance", "get", "--format", "json")
	if catalogMetaOf(t, r)["source"] != "remote" || len(started) != 1 {
		t.Fatalf("after the child: %v, started %q", catalogMetaOf(t, r), started)
	}

	env[live.CatalogEnv] = "embedded"
	os.RemoveAll(filepath.Join(env["MESHY_CONFIG_DIR"], "catalog"))
	runEnv(t, env, "balance", "get", "--format", "json")
	if len(started) != 1 {
		t.Fatalf("a pinned run started a refresh: %q", started)
	}
}

// catalog status names the cached spec as one read of the cache finds it:
// when another run replaced the cache after this run loaded its catalog
// from it, the version, digest and fetch time are all the new copy's.
func TestCatalogStatusNamesOneCopyOfTheCache(t *testing.T) {
	a := newAPI(t, acceptAll)
	s := newSpecServer(t, nextSpec(t))
	env := catalogEnv(t, a, s)
	getenv := func(k string) string { return env[k] }
	o := loadRunCatalog(Options{Getenv: getenv}).opts
	o.Now = func() time.Time { return time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC) }
	if _, err := live.Refresh(t.Context(), o, time.Minute); err != nil {
		t.Fatal(err)
	}
	rc := loadRunCatalog(Options{Getenv: getenv})
	// Another run caches the committed spec an hour later.
	s.set(specJSON(t, specDoc(t)), http.StatusOK)
	o.Now = func() time.Time { return time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC) }
	out, err := live.Refresh(t.Context(), o, time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	var stdout bytes.Buffer
	code := executeCatalog(t.Context(), Options{Args: []string{"catalog", "status", "--format", "json"}, Stdout: &stdout, Stderr: io.Discard, Getenv: getenv}, rc, false)
	res := run{code, stdout.String(), ""}.envelope(t)["result"].(map[string]any)
	spec, _ := res["spec"].(map[string]any)
	cached, _ := res["cached"].(map[string]any)
	if spec["version"] != "v-next" || cached["version"] != out.After.Version || cached["sha256"] != out.After.SHA256 ||
		cached["fetched_at"] != "2026-12-01T10:00:00Z" {
		t.Fatalf("status = %v; want the run's v-next and the cached %s of 10:00", res, out.After.Version)
	}
}

// catalog status names the cached spec from its cache file alone, without
// building it: one this CLI cannot build, cached by a CLI that requires
// fewer commands, included.
func TestCatalogStatusNamesACacheThatDoesNotBuild(t *testing.T) {
	doc := specDoc(t)
	doc["info"].(map[string]any)["version"] = "v-broken"
	delete(doc["paths"].(map[string]any), "/v2/balance")
	a := newAPI(t, acceptAll)
	s := newSpecServer(t, specJSON(t, doc))
	env := catalogEnv(t, a, s)
	o := loadRunCatalog(Options{Getenv: func(k string) string { return env[k] }}).opts
	o.Require = nil
	out, err := live.Refresh(t.Context(), o, time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	r := runEnv(t, env, "catalog", "status", "--format", "json")
	res := r.envelope(t)["result"].(map[string]any)
	cached, _ := res["cached"].(map[string]any)
	if res["reason"] != live.ReasonBuild || cached["version"] != "v-broken" || cached["sha256"] != out.After.SHA256 ||
		cached["fetched_at"] != out.After.FetchedAt.Format(time.RFC3339Nano) {
		t.Fatalf("status = %v; want the cached v-broken %s", res, out.After.SHA256)
	}
}

// A background refresh that could not start is recorded: catalog status
// shows why, and the runs that follow still wait before trying again.
func TestABackgroundRefreshThatDidNotStart(t *testing.T) {
	a := newAPI(t, acceptAll)
	s := newSpecServer(t, nextSpec(t))
	env := catalogEnv(t, a, s)
	o := loadRunCatalog(Options{Getenv: func(k string) string { return env[k] }}).opts
	tries := 0
	orig := startCatalogRefresh
	t.Cleanup(func() { startCatalogRefresh = orig })
	startCatalogRefresh = func(string) error {
		tries++
		if live.ReadState(o).StartedAt.IsZero() {
			t.Error("the refresh was started before it was marked started")
		}
		return errors.New("meshy-beta is not the meshy binary")
	}

	runEnv(t, env, "schema", "--format", "json")
	r := runEnv(t, env, "catalog", "status", "--format", "json")
	res := r.envelope(t)["result"].(map[string]any)
	// No refresh ended: last_tried stays empty, and an unknown command may
	// still fetch at once.
	if tries != 1 || res["last_error"] != "the background refresh did not start: meshy-beta is not the meshy binary" ||
		res["refresh_due"] != false || res["last_tried"] != nil {
		t.Fatalf("%d tries, status = %v", tries, res)
	}
	runEnv(t, env, "schema", "--format", "json")
	if tries != 1 {
		t.Fatalf("tried %d times within %v", tries, live.RetryAfter)
	}
}

// A hand-written command that sends a request to the API starts the
// background refresh too: doctor --check-api reads the balance.
func TestBackgroundRefreshAfterDoctorCheckAPI(t *testing.T) {
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"balance": 100}`)
	})
	s := newSpecServer(t, nextSpec(t))
	env := catalogEnv(t, a, s)
	var started []string
	orig := startCatalogRefresh
	t.Cleanup(func() { startCatalogRefresh = orig })
	startCatalogRefresh = func(url string) error { started = append(started, url); return nil }
	runEnv(t, env, "doctor", "--check-api", "--format", "json")
	if !slices.Contains(a.requests(), "GET /openapi/v2/balance") || len(started) != 1 {
		t.Fatalf("requests %q, started %q", a.requests(), started)
	}
}

func TestTheSpecFollowsTheSite(t *testing.T) {
	for _, tc := range []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{}, live.GlobalURL},
		{map[string]string{"MESHY_REGION": "cn"}, live.CNURL},
		{map[string]string{"MESHY_BASE_URL_V2": "https://api.meshy.cn/openapi/v2"}, live.CNURL},
		{map[string]string{"MESHY_REGION": "cn", live.URLEnv: "https://mirror.example/spec.json"}, "https://mirror.example/spec.json"},
	} {
		tc.env["MESHY_CONFIG_DIR"] = t.TempDir()
		rc := loadRunCatalog(Options{Getenv: func(k string) string { return tc.env[k] }})
		if rc.opts.URL != tc.want {
			t.Errorf("%v: URL %q, want %q", tc.env, rc.opts.URL, tc.want)
		}
	}
}

func TestRawFlag(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"tasks", "list", "--profile", "work"}, "work"},
		{[]string{"--profile=cn", "balance", "get"}, "cn"},
		{[]string{"--profile", "a", "--profile=b"}, "b"},
		{[]string{"api", "GET", "/v2/x", "--", "--profile", "x"}, ""},
		{[]string{"--profiles", "x"}, ""},
	} {
		if got, _ := rawFlag(tc.args, "profile"); got != tc.want {
			t.Errorf("rawFlag(%q) = %q, want %q", tc.args, got, tc.want)
		}
	}
}

// Every envelope names the catalog, failures and unparsed runs included.
func TestEveryEnvelopeNamesTheCatalog(t *testing.T) {
	a := newAPI(t, acceptAll)
	env := a.env(t)
	env[live.CatalogEnv] = "embedded"
	for _, args := range [][]string{
		{"schema", "--format", "json"},
		{"nosuch", "--format", "json"},
		{"tasks", "get", "--format", "ndjson"},
	} {
		r := runEnv(t, env, args...)
		if m := catalogMetaOf(t, r); m["source"] != "embedded" {
			t.Errorf("%q: meta.catalog = %v", args, m)
		}
	}
}

// A background refresh only started does not stop a run that meets an
// unknown command from fetching: the first run on a machine starts one,
// and the next may well ask for a command the docs site just added.
func TestAStartedRefreshDoesNotHoldBackAFetch(t *testing.T) {
	a := newAPI(t, acceptAll)
	s := newSpecServer(t, nextSpec(t))
	env := catalogEnv(t, a, s)
	orig := startCatalogRefresh
	t.Cleanup(func() { startCatalogRefresh = orig })
	startCatalogRefresh = func(string) error { return nil }

	runEnv(t, env, "balance", "get", "--format", "json")
	if st := live.ReadState(loadRunCatalog(Options{Getenv: func(k string) string { return env[k] }}).opts); st.StartedAt.IsZero() {
		t.Fatal("no background refresh was marked started")
	}
	r := runEnv(t, env, "gadgets", "create", "--help")
	if r.code != 0 || s.hits.Load() != 1 || !strings.Contains(r.stdout, "Create a gadget") {
		t.Fatalf("exit %d, %d fetches\n%s", r.code, s.hits.Load(), r.stdout)
	}
}

// A hand-written command's unknown flag fetches nothing: no spec adds one.
func TestAnUnknownFlagOfAHandWrittenCommand(t *testing.T) {
	a := newAPI(t, acceptAll)
	s := newSpecServer(t, nextSpec(t))
	r := runEnv(t, catalogEnv(t, a, s), "operations", "list", "--finish", "x", "--format", "json")
	if r.code != output.ExitUsage || s.hits.Load() != 0 {
		t.Fatalf("exit %d, %d fetches", r.code, s.hits.Load())
	}
}

func TestDebugAsked(t *testing.T) {
	for args, want := range map[string]bool{
		"tasks list --debug": true, "--debug=true schema": true, "--debug=false schema": false,
		"schema": false, "api GET /v2/x -- --debug": false,
	} {
		if got := debugAsked(strings.Fields(args)); got != want {
			t.Errorf("debugAsked(%q) = %v", args, got)
		}
	}
}

// auth login asks for the scopes of the run's catalog: after the spec adds
// an operation with a scope of its own, signing in again grants it.
func TestLoginAsksForTheScopesOfTheRunsCatalog(t *testing.T) {
	e, srv := oauthEnv(t)
	s := newSpecServer(t, nextSpec(t))
	e[live.URLEnv] = s.srv.URL + "/api/v2/openapi.json"
	if r, env := e.run(t, "catalog", "refresh"); r.code != 0 {
		t.Fatalf("refresh: exit %d %v", r.code, env)
	}
	if r, env := e.run(t, "auth", "login"); r.code != 0 {
		t.Fatalf("login: exit %d %v\n%s", r.code, env, r.stderr)
	}
	if asked := strings.Fields(srv.LastScope()); !slices.Contains(asked, "gadget:create") || !slices.Contains(asked, "asset:file:download") {
		t.Fatalf("the login asked for %q", srv.LastScope())
	}
}

// A spec whose scopes come to more than the authorization server keeps
// still leaves a login: it asks for the built-in commands' scopes and warns
// of the ones it left out.
func TestALoginScopeTooLongForTheServer(t *testing.T) {
	doc := specDoc(t)
	doc["info"].(map[string]any)["version"] = "v-many-scopes"
	var long []any
	for i := range 5 {
		long = append(long, fmt.Sprintf("gadget:%d:%s", i, strings.Repeat("x", 90)))
	}
	paths := doc["paths"].(map[string]any)
	gadget := map[string]any{}
	for k, v := range paths["/v2/remesh"].(map[string]any)["post"].(map[string]any) {
		gadget[k] = v
	}
	gadget["operationId"] = "createGadgetTask"
	gadget["x-meshy-scopes"] = long
	paths["/v2/gadgets"] = map[string]any{"post": gadget}
	for _, sc := range doc["components"].(map[string]any)["securitySchemes"].(map[string]any) {
		if have, ok := sc.(map[string]any)["x-meshy-scopes"].([]any); ok {
			sc.(map[string]any)["x-meshy-scopes"] = append(have, long...)
		}
	}
	e, srv := oauthEnv(t)
	s := newSpecServer(t, specJSON(t, doc))
	e[live.URLEnv] = s.srv.URL + "/api/v2/openapi.json"
	if r, env := e.run(t, "catalog", "refresh"); r.code != 0 {
		t.Fatalf("refresh: exit %d %v", r.code, env)
	}
	r, env := e.run(t, "auth", "login")
	if r.code != 0 {
		t.Fatalf("login: exit %d %v\n%s", r.code, env, r.stderr)
	}
	asked := srv.LastScope()
	if len(asked) > 512 || strings.Contains(asked, "gadget:") || !slices.Contains(strings.Fields(asked), "task:task:read") {
		t.Fatalf("the login asked for %d bytes: %q", len(asked), asked)
	}
	w, _ := env["warnings"].([]any)
	if len(w) != 1 || w[0].(map[string]any)["code"] != "scopes_not_requested" || !strings.Contains(w[0].(map[string]any)["message"].(string), long[4].(string)) {
		t.Fatalf("warnings %v", w)
	}
}

// An operation the spec no longer has is no longer a command: not in
// meshy schema, and refused as unknown.
func TestARemovedOperation(t *testing.T) {
	doc := specDoc(t)
	doc["info"].(map[string]any)["version"] = "v-less"
	delete(doc["paths"].(map[string]any), "/v2/print/analyze")
	a := newAPI(t, acceptAll)
	s := newSpecServer(t, specJSON(t, doc))
	env := catalogEnv(t, a, s)
	if r := runEnv(t, env, "catalog", "refresh", "--format", "json"); r.code != 0 ||
		!slices.Contains(r.envelope(t)["result"].(map[string]any)["removed_commands"].([]any), any("print analyze create")) {
		t.Fatalf("refresh: exit %d\n%s", r.code, r.stdout)
	}
	r := runEnv(t, env, "print", "analyze", "create", "--format", "json")
	if r.code != output.ExitUsage || !strings.Contains(r.stdout, `unknown command \"analyze\"`) || len(a.requests()) != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
	r = runEnv(t, env, "schema", "--format", "json")
	if strings.Contains(r.stdout, "print.analyze.create") {
		t.Fatal("meshy schema still lists print analyze create")
	}
}

// make keeps the catalog it was built with: a spec that renames the
// image-to-3d operation drops the overlay's media entry from the generated
// command, but make still sends a local image inline.
func TestMakeKeepsTheBuiltInCatalog(t *testing.T) {
	doc := specDoc(t)
	doc["info"].(map[string]any)["version"] = "v-renamed"
	doc["paths"].(map[string]any)["/v2/image-to-3d"].(map[string]any)["post"].(map[string]any)["operationId"] = "makeImageTo3D"
	a := newAPI(t, acceptAll)
	s := newSpecServer(t, specJSON(t, doc))
	env := catalogEnv(t, a, s)
	if r := runEnv(t, env, "catalog", "refresh", "--format", "json"); r.code != 0 {
		t.Fatalf("refresh: exit %d\n%s", r.code, r.stdout)
	}
	img := filepath.Join(t.TempDir(), "chair.png")
	if err := os.WriteFile(img, []byte("\x89PNG\r\n\x1a\n0000"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := runEnv(t, env, "make", img, "--dry-run", "--format", "json")
	if r.code != 0 || !strings.Contains(r.stdout, "data:image/png;base64") || strings.Contains(r.stdout, `"image_url": "`+jsonString(img)) {
		t.Fatalf("exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
}

// toServer sends every request to srv, whatever its host: a test can then
// fetch the default docs-site URLs.
type toServer struct{ srv *httptest.Server }

func (t toServer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Host = strings.TrimPrefix(t.srv.URL, "https://")
	return t.srv.Client().Transport.RoundTrip(r)
}

// A login takes its scopes from the catalog of the site it signs in on.
func TestALoginTakesTheCatalogOfItsSite(t *testing.T) {
	env := map[string]string{"MESHY_CONFIG_DIR": t.TempDir()}
	getenv := func(k string) string { return env[k] }
	s := newSpecServer(t, nextSpec(t))
	live.Transport = func(func(string) string) http.RoundTripper { return toServer{s.srv} }
	rc := loadRunCatalog(Options{Getenv: getenv})
	cn := rc.opts
	cn.URL = live.CNURL
	if _, err := live.Refresh(t.Context(), cn, time.Minute); err != nil {
		t.Fatal(err)
	}

	inv := &Invocation{Getenv: getenv, Log: newLogger(io.Discard, slog.LevelWarn), catalog: loadRunCatalog(Options{Getenv: getenv})}
	if inv.catalog.opts.URL != live.GlobalURL || inv.catalog.res.Info.Source != live.SourceEmbedded {
		t.Fatalf("the run's catalog: %+v", inv.catalog.res.Info)
	}
	cat, err := inv.catalogAt(auth.RegionBaseURL(auth.RegionCN))
	if err != nil || !slices.Contains(cat.Scopes, "gadget:create") {
		t.Fatalf("cn catalog scopes %v, %v", cat.Scopes, err)
	}
	if m := inv.catalog.meta(); m.Source != live.SourceRemote || m.URL != live.CNURL {
		t.Fatalf("meta = %+v", m)
	}
	cat, _ = inv.catalogAt(auth.RegionBaseURL(auth.RegionGlobal))
	if slices.Contains(cat.Scopes, "gadget:create") || inv.catalog.meta().URL != "" {
		t.Fatalf("back on the global site: %v %+v", cat.Scopes, inv.catalog.meta())
	}
}

// A run that may not fetch yet (a refresh just ended) still runs again on a
// spec another run cached after this one loaded its catalog.
func TestASpecAnotherRunCached(t *testing.T) {
	a := newAPI(t, acceptAll)
	s := newSpecServer(t, nextSpec(t))
	env := catalogEnv(t, a, s)
	getenv := func(k string) string { return env[k] }
	rc := loadRunCatalog(Options{Getenv: getenv})
	if rc.res.Info.Source != live.SourceEmbedded {
		t.Fatalf("%+v", rc.res.Info)
	}
	// Another run refreshes now: this one may not fetch for a minute.
	if _, err := live.Refresh(t.Context(), rc.opts, time.Minute); err != nil {
		t.Fatal(err)
	}
	next := rc.fetchNow(t.Context(), newLogger(io.Discard, 0))
	if next == nil || next.res.Info.Version != "v-next" || s.hits.Load() != 1 {
		t.Fatalf("next = %+v, %d fetches", next, s.hits.Load())
	}
	// Nothing newer than the catalog in use: no second run.
	if again := next.fetchNow(t.Context(), newLogger(io.Discard, 0)); again != nil {
		t.Fatalf("again = %+v", again.res.Info)
	}
}

// A spec fetched that cannot be written to the cache is a local error, not
// one a retry gets past.
func TestARefreshThatCannotCache(t *testing.T) {
	a := newAPI(t, acceptAll)
	s := newSpecServer(t, nextSpec(t))
	env := catalogEnv(t, a, s)
	if err := os.WriteFile(filepath.Join(env["MESHY_CONFIG_DIR"], "catalog"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r := runEnv(t, env, "catalog", "refresh", "--format", "json")
	if e := r.envelope(t)["error"].(map[string]any); r.code != output.ExitCode(output.CodeLocalIO) || e["code"] != "local_io" || e["retryable"] != false {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
}

// tasks stream, whose command is its own code, takes the parameters its
// operation gains.
func TestTasksStreamTakesNewParameters(t *testing.T) {
	doc := specDoc(t)
	doc["info"].(map[string]any)["version"] = "v-stream"
	op := doc["paths"].(map[string]any)["/v2/tasks/{id}/stream"].(map[string]any)["get"].(map[string]any)
	op["parameters"] = []any{map[string]any{"name": "since", "in": "query", "description": "Events after this one.", "schema": map[string]any{"type": "integer"}}}
	a := newAPI(t, acceptAll)
	s := newSpecServer(t, specJSON(t, doc))
	env := catalogEnv(t, a, s)
	r := runEnv(t, env, "tasks", "stream", "0193a1b2-0000-7000-8000-000000000001", "--since", "5", "--dry-run", "--format", "json")
	if r.code != 0 || !strings.Contains(r.stdout, "/stream?since=5") || s.hits.Load() != 1 {
		t.Fatalf("exit %d, %d fetches\n%s%s", r.code, s.hits.Load(), r.stdout, r.stderr)
	}
}

// doctor keeps the catalog it was built with: a spec in which balance get
// needs a new parameter does not change the request it checks the API with.
func TestDoctorKeepsTheBuiltInCatalog(t *testing.T) {
	doc := specDoc(t)
	doc["info"].(map[string]any)["version"] = "v-balance"
	op := doc["paths"].(map[string]any)["/v2/balance"].(map[string]any)["get"].(map[string]any)
	op["parameters"] = []any{map[string]any{"name": "currency", "in": "query", "required": true, "schema": map[string]any{"type": "string"}}}
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"balance": 100}`)
	})
	s := newSpecServer(t, specJSON(t, doc))
	env := catalogEnv(t, a, s)
	if r := runEnv(t, env, "catalog", "refresh", "--format", "json"); r.code != 0 {
		t.Fatalf("refresh: exit %d\n%s", r.code, r.stdout)
	}
	r := runEnv(t, env, "doctor", "--check-api", "--format", "json")
	if got := a.requests(); !slices.Contains(got, "GET /openapi/v2/balance") || slices.ContainsFunc(got, func(r string) bool { return strings.Contains(r, "currency") }) {
		t.Fatalf("exit %d, requests %q\n%s", r.code, got, r.stdout)
	}
}

// Nothing a redirect's Location carries reaches the output, the state file
// or --debug when the CLI will not follow it.
func TestARedirectsSecretStaysOut(t *testing.T) {
	a := newAPI(t, acceptAll)
	s := newSpecServer(t, nil)
	env := catalogEnv(t, a, s)
	s.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.hits.Add(1)
		w.Header().Set("Location", "https://mirror.example/%zz?token=SECRET-TOKEN")
		w.WriteHeader(http.StatusFound)
	})
	r := runEnv(t, env, append(slices.Clone(remeshFinish), "--debug")...)
	if r.code != output.ExitUsage || s.hits.Load() != 1 || !strings.Contains(r.stderr, "a Location that is not a URL") {
		t.Fatalf("exit %d, %d fetches\n%s", r.code, s.hits.Load(), r.stderr)
	}
	st := runEnv(t, env, "catalog", "status", "--format", "json")
	ref := runEnv(t, env, "catalog", "refresh", "--format", "json", "--debug")
	for _, out := range []string{r.stdout, r.stderr, st.stdout, ref.stdout, ref.stderr} {
		if strings.Contains(out, "SECRET-TOKEN") {
			t.Fatalf("the redirect's secret is in:\n%s", out)
		}
	}
}

// --debug names the catalog a login switched to.
func TestALoginsCatalogInTheDebugLog(t *testing.T) {
	env := map[string]string{"MESHY_CONFIG_DIR": t.TempDir()}
	getenv := func(k string) string { return env[k] }
	var log strings.Builder
	inv := &Invocation{Getenv: getenv, Log: newLogger(&log, slog.LevelDebug), catalog: loadRunCatalog(Options{Getenv: getenv})}
	if _, err := inv.catalogAt(auth.RegionBaseURL(auth.RegionCN)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), "msg=catalog source=embedded reason=not_fetched detail=\"\" url="+live.CNURL) {
		t.Fatalf("debug log:\n%s", log.String())
	}
}

// tasks stream sends its request on a path of its own; it starts the
// background refresh too.
func TestBackgroundRefreshAfterTasksStream(t *testing.T) {
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "event: message\ndata: {\"id\":\"t1\",\"type\":\"remesh\",\"status\":\"SUCCEEDED\",\"progress\":100,\"output\":null}\n\n")
	})
	s := newSpecServer(t, nextSpec(t))
	env := catalogEnv(t, a, s)
	var started []string
	orig := startCatalogRefresh
	t.Cleanup(func() { startCatalogRefresh = orig })
	startCatalogRefresh = func(url string) error { started = append(started, url); return nil }
	runEnv(t, env, "tasks", "stream", "t1", "--format", "json")
	if len(a.requests()) != 1 || len(started) != 1 {
		t.Fatalf("requests %q, started %q", a.requests(), started)
	}
}

// Ctrl-C while a run fetches the spec for an unknown command, a group's
// --help with one, or meshy schema of one: the run is interrupted (130),
// not a usage error or the help.
func TestAnInterruptedFetch(t *testing.T) {
	for _, args := range [][]string{
		{"gadgets", "create", "--format", "json"},
		{"gadgets", "--help"},
		{"schema", "gadgets", "create", "--format", "json"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				cancel() // Ctrl-C while the spec is on its way
				<-r.Context().Done()
			}))
			t.Cleanup(srv.Close)
			orig := live.Transport
			t.Cleanup(func() { live.Transport = orig })
			live.Transport = func(func(string) string) http.RoundTripper { return srv.Client().Transport }
			env := newAPI(t, acceptAll).env(t)
			env[live.URLEnv] = srv.URL + "/api/v2/openapi.json"
			var out, errOut bytes.Buffer
			code := Execute(ctx, Options{Args: args, Stdout: &out, Stderr: &errOut, Getenv: func(k string) string { return env[k] }})
			if code != output.ExitInterrupted || !strings.Contains(out.String(), `"interrupted"`) {
				t.Fatalf("exit %d\n%s%s", code, out.String(), errOut.String())
			}
		})
	}
}

// bySite sends every spec request to srv, saying which docs site it was
// for in X-Docs-Site.
type bySite struct{ srv *httptest.Server }

func (b bySite) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("X-Docs-Site", r.URL.Host)
	r.URL.Host = strings.TrimPrefix(b.srv.URL, "https://")
	return b.srv.Client().Transport.RoundTrip(r)
}

// twoSites is a machine with a login on each site, profiles "cn" (China)
// and "default" (global, active), whose docs sites serve the specs given;
// hits counts the spec requests to each, and during, when set, runs inside
// the next one.
type twoSites struct {
	env    map[string]string
	hits   map[string]int
	during func()
	mu     sync.Mutex
}

func newTwoSites(t *testing.T, ai, cn map[string]any) *twoSites {
	t.Helper()
	ts := &twoSites{env: map[string]string{"MESHY_CONFIG_DIR": t.TempDir(), "MESHY_KEYRING": "file"}, hits: map[string]int{}}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		site := r.Header.Get("X-Docs-Site")
		ts.mu.Lock()
		ts.hits[site]++
		during := ts.during
		ts.during = nil
		ts.mu.Unlock()
		if during != nil {
			during()
		}
		doc := ai
		if site == "docs.meshy.cn" {
			doc = cn
		}
		w.Write(specJSON(t, doc))
	}))
	t.Cleanup(srv.Close)
	orig := live.Transport
	t.Cleanup(func() { live.Transport = orig })
	live.Transport = func(func(string) string) http.RoundTripper { return bySite{srv} }
	for _, args := range [][]string{
		{"auth", "login", "--with-key", "msy_cn_key_0000000000", "--region", "cn", "--profile", "cn"},
		{"auth", "login", "--with-key", "msy_ai_key_0000000000", "--region", "global", "--profile", "default"},
	} {
		if r := runEnv(t, ts.env, args...); r.code != 0 {
			t.Fatalf("%v: exit %d\n%s", args, r.code, r.stdout)
		}
	}
	return ts
}

// activate makes profile the active one, as a login in another process
// does.
func (ts *twoSites) activate(t *testing.T, profile string) {
	path := filepath.Join(ts.env["MESHY_CONFIG_DIR"], "credentials.v2.json")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Error(err)
		return
	}
	var f map[string]any
	if err := json.Unmarshal(b, &f); err != nil {
		t.Error(err)
		return
	}
	f["active_profile"] = profile
	b, _ = json.Marshal(f)
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Error(err)
	}
}

// cache fetches the spec of a site ("global" or "cn") into the cache.
func (ts *twoSites) cache(t *testing.T, region string) {
	t.Helper()
	env := maps.Clone(ts.env)
	env["MESHY_REGION"] = region
	if r := runEnv(t, env, "catalog", "refresh"); r.code != 0 {
		t.Fatalf("%s refresh: exit %d\n%s", region, r.code, r.stdout)
	}
	ts.mu.Lock()
	clear(ts.hits)
	ts.mu.Unlock()
}

// sent is the URL of a dry run's request and the spec its catalog came
// from.
func sent(t *testing.T, r run) (string, string) {
	t.Helper()
	env := r.envelope(t)
	res, _ := env["result"].(map[string]any)
	req, _ := res["request"].(map[string]any)
	url, _ := req["url"].(string)
	spec, _ := catalogMetaOf(t, r)["url"].(string)
	return url, spec
}

// withField is the committed spec under another info.version, with a
// string field added to a request schema when schema is set.
func withField(t *testing.T, version, schema, field string) map[string]any {
	t.Helper()
	doc := specDoc(t)
	doc["info"].(map[string]any)["version"] = version
	if schema != "" {
		doc["components"].(map[string]any)["schemas"].(map[string]any)[schema].(map[string]any)["properties"].(map[string]any)[field] = map[string]any{"type": "string"}
	}
	return doc
}

// A run's commands, its requests and meta.catalog follow one read of its
// site: a login another process makes while the run fetches the spec, and
// a flag whose value is "--profile", leave them on one site.
func TestOneSitePerRun(t *testing.T) {
	ts := newTwoSites(t, withField(t, "v-ai", "RemeshRequest", "finish"), withField(t, "v-cn", "", ""))

	// A login during the fetch for --finish, which only the docs site's
	// spec has: the run goes on with the site it started with.
	ts.during = func() { ts.activate(t, "cn") }
	r := runEnv(t, ts.env, "remesh", "create", "--input-task-id", "0193a1b2-0000-7000-8000-0000000000aa", "--target-polycount", "30000", "--finish", "matte", "--dry-run", "--format", "json")
	if url, spec := sent(t, r); r.code != 0 || !strings.HasPrefix(url, "https://api.meshy.ai/") || spec != live.GlobalURL {
		t.Fatalf("exit %d, request %q, spec %q\n%s", r.code, url, spec, r.stdout)
	}

	// --prompt's value is "--profile": the raw arguments take the last
	// --profile for another profile than the parsed flags do.
	ts.activate(t, "default")
	ts.cache(t, "cn")
	r = runEnv(t, ts.env, "--profile", "cn", "text-to-3d", "create", "--prompt", "--profile", "--texture-model", "meshy-7", "--dry-run", "--format", "json")
	if url, spec := sent(t, r); r.code != 0 || !strings.HasPrefix(url, "https://api.meshy.cn/") || spec != live.CNURL {
		t.Fatalf("exit %d, request %q, spec %q\n%s", r.code, url, spec, r.stdout)
	}

	// --prompt's value is "--base-url-v2": the raw arguments take
	// "--texture-model" for the base, the parsed flags the China site.
	r = runEnv(t, ts.env, "--base-url-v2=https://api.meshy.cn/openapi/v2", "text-to-3d", "create", "--prompt", "--base-url-v2", "--texture-model", "meshy-7", "--dry-run", "--format", "json")
	if url, spec := sent(t, r); r.code != 0 || !strings.HasPrefix(url, "https://api.meshy.cn/") || spec != live.CNURL {
		t.Fatalf("--base-url-v2: exit %d, request %q, spec %q\n%s", r.code, url, spec, r.stdout)
	}
}

// The parsed --profile chooses the site before anything uses it: the fetch
// for a flag the catalog lacks goes to that site's docs site only, and
// --help shows that site's flags.
func TestTheParsedProfileChoosesTheSiteFirst(t *testing.T) {
	ambiguous := []string{"--profile", "cn", "text-to-3d", "create", "--prompt", "--profile", "--texture-model", "meshy-7"}
	for name, ai := range map[string]map[string]any{
		"a flag only the China site has": withField(t, "v-ai", "", ""),
		"a flag both sites have":         withField(t, "v-ai", "TextTo3DRequest", "finish"),
	} {
		t.Run(name, func(t *testing.T) {
			for _, args := range [][]string{
				append(ambiguous, "--finish", "matte", "--dry-run", "--format", "json"),
				// A flag the catalog does not know yet whose value looks like
				// a flag: written --flag=value, as D-103 asks.
				{"--profile", "cn", "text-to-3d", "create", "--prompt", "a cactus", "--texture-model", "meshy-7", "--finish=--profile", "--dry-run", "--format", "json"},
			} {
				ts := newTwoSites(t, ai, withField(t, "v-cn", "TextTo3DRequest", "finish"))
				r := runEnv(t, ts.env, args...)
				url, spec := sent(t, r)
				if r.code != 0 || !strings.HasPrefix(url, "https://api.meshy.cn/") || spec != live.CNURL ||
					ts.hits["docs.meshy.cn"] != 1 || ts.hits["docs.meshy.ai"] != 0 {
					t.Fatalf("%v: exit %d, request %q, spec %q, fetches %v\n%s", args, r.code, url, spec, ts.hits, r.stdout)
				}
			}
		})
	}

	ts := newTwoSites(t, withField(t, "v-ai", "TextTo3DRequest", "ai-only"), withField(t, "v-cn", "TextTo3DRequest", "cn-only"))
	ts.cache(t, "global")
	ts.cache(t, "cn")
	for _, args := range [][]string{
		append(ambiguous, "--help"),
		{"text-to-3d", "create", "--help", "--profile", "cn"},
		{"text-to-3d", "create", "-h", "--profile", "cn"},
	} {
		r := runEnv(t, ts.env, args...)
		if r.code != 0 || !strings.Contains(r.stdout, "--cn-only") || strings.Contains(r.stdout, "--ai-only") {
			t.Fatalf("%v: exit %d\n%s", args, r.code, r.stdout)
		}
	}
	r := runEnv(t, ts.env, "text-to-3d", "create", "--help=false", "--profile", "cn", "--prompt", "a cactus", "--texture-model", "meshy-7", "--dry-run", "--format", "json")
	if url, spec := sent(t, r); r.code != 0 || !strings.HasPrefix(url, "https://api.meshy.cn/") || spec != live.CNURL {
		t.Fatalf("--help=false: exit %d, request %q, spec %q\n%s", r.code, url, spec, r.stdout)
	}
	// A group's help, of a group only the China site's spec has.
	cn := withField(t, "v-cn2", "", "")
	gadget := map[string]any{}
	for k, v := range cn["paths"].(map[string]any)["/v2/remesh"].(map[string]any)["post"].(map[string]any) {
		gadget[k] = v
	}
	gadget["operationId"] = "createGadgetTask"
	cn["paths"].(map[string]any)["/v2/gadgets"] = map[string]any{"post": gadget}
	ts = newTwoSites(t, withField(t, "v-ai", "", ""), cn)
	ts.cache(t, "global")
	ts.cache(t, "cn")
	for _, args := range [][]string{
		{"--profile", "cn", "--format", "--profile", "gadgets", "--help"},
		{"gadgets", "missing-subcommand", "--help", "--profile", "cn"},
	} {
		r = runEnv(t, ts.env, args...)
		if r.code != 0 || !strings.Contains(r.stdout, "Commands for the gadgets API") || ts.hits["docs.meshy.ai"] != 0 {
			t.Fatalf("%v: exit %d, fetches %v\n%s\n---\n%s", args, r.code, ts.hits, r.stdout, r.stderr)
		}
	}
}

// doctor reports, and --check-api sends to, the run's site: the read its
// catalog was chosen for, not a second read of the credentials file.
func TestDoctorUsesTheRunsSite(t *testing.T) {
	ts := newTwoSites(t, withField(t, "v-ai", "", ""), withField(t, "v-cn", "", ""))
	inv := &Invocation{Getenv: func(k string) string { return ts.env[k] }, Log: newLogger(io.Discard, slog.LevelWarn)}
	cn := &auth.Site{BaseURL: auth.RegionBaseURL(auth.RegionCN), From: "profile"}
	inv.runSite = func() (*auth.Site, error) { return cn, nil } // the active profile became "default" since
	res, _, _ := runDoctor(t.Context(), inv, false)
	var detail string
	for _, c := range res.(*doctorReport).Checks {
		if c.ID == "base_url" {
			detail = c.Detail
		}
	}
	if !strings.Contains(detail, "api.meshy.cn") {
		t.Fatalf("base_url: %q", detail)
	}
}

// A run takes the site its catalog was chosen for, and refuses to run on
// it with flags that parsed another --profile or --base-url-v2.
func TestARunAdoptsItsSite(t *testing.T) {
	env := map[string]string{"MESHY_CONFIG_DIR": t.TempDir()}
	getenv := func(k string) string { return env[k] }
	rc := loadRunCatalogFor(Options{Getenv: getenv}, siteFlags{profile: "work"}, true)
	inv := &Invocation{Getenv: getenv, Log: newLogger(io.Discard, slog.LevelWarn), catalog: rc}
	inv.Globals.Profile = "home"
	if err := inv.adoptSite(); err == nil || output.Classify(err).Code != output.CodeUsage {
		t.Fatalf("another profile: %v", err)
	}
	inv.Globals.Profile, inv.Globals.BaseURL = "work", "https://api.meshy.cn/openapi/v2"
	if err := inv.adoptSite(); err == nil || output.Classify(err).Code != output.CodeUsage {
		t.Fatalf("another --base-url-v2: %v", err)
	}
	inv.Globals.BaseURL = ""
	if err := inv.adoptSite(); err != nil || inv.Auth() != rc.resolver {
		t.Fatalf("its profile: %v", err)
	}
	if site, _ := inv.site()(); site != rc.site {
		t.Fatal("the run reads its site again")
	}
}
