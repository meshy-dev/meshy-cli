package live

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/catalog"
	"github.com/meshy-dev/meshy-cli/overlay"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

// repoSpec is the committed spec, which builds into the embedded catalog.
func repoSpec(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "spec", "openapi.v2.json"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// withParam is the committed spec with one more body field on remesh.
func withParam(t *testing.T) []byte {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(repoSpec(t), &doc); err != nil {
		t.Fatal(err)
	}
	doc["info"].(map[string]any)["version"] = "v-next"
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	schemas["RemeshRequest"].(map[string]any)["properties"].(map[string]any)["finish"] = map[string]any{"type": "string"}
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// specServer serves body at /spec over TLS and counts the requests.
type specServer struct {
	srv  *httptest.Server
	hits atomic.Int32
	mu   sync.Mutex
	body []byte
	// handle, when set, answers instead.
	handle func(w http.ResponseWriter, r *http.Request)
}

func newSpecServer(t *testing.T, body []byte) *specServer {
	t.Helper()
	s := &specServer{body: body}
	s.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.hits.Add(1)
		s.mu.Lock()
		h, b := s.handle, s.body
		s.mu.Unlock()
		if h != nil {
			h(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(b)
	}))
	t.Cleanup(s.srv.Close)
	orig := Transport
	t.Cleanup(func() { Transport = orig })
	Transport = func(func(string) string) http.RoundTripper { return s.srv.Client().Transport }
	return s
}

func (s *specServer) set(body []byte) {
	s.mu.Lock()
	s.body = body
	s.mu.Unlock()
}

func (s *specServer) url() string { return s.srv.URL + "/spec" }

func options(t *testing.T, url string) Options {
	t.Helper()
	base, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	return Options{Getenv: env(nil), Dir: t.TempDir(), URL: url, Overlay: overlay.CLI, Base: base, Require: []string{"tasks.get", "balance.get"}}
}

func TestURL(t *testing.T) {
	for _, tc := range []struct {
		env     string
		cn      bool
		want    string
		wantErr bool
	}{
		{"", false, GlobalURL, false},
		{"", true, CNURL, false},
		{" https://mirror.example/v2/openapi.json ", true, "https://mirror.example/v2/openapi.json", false},
		{"http://docs.meshy.ai/api/v2/openapi.json", false, "", true},
		{"file:///tmp/spec.json", false, "", true},
		{"https://user:pass@mirror.example/spec.json", false, "", true},
		{"https://mirror.example/spec.json?token=x", false, "", true},
		{"https:///spec.json", false, "", true},
	} {
		got, err := URL(env(map[string]string{URLEnv: tc.env}), tc.cn)
		if got != tc.want || (err != nil) != tc.wantErr {
			t.Errorf("URL(%q, cn=%v) = %q, %v", tc.env, tc.cn, got, err)
		}
		if err != nil && strings.Contains(err.Error(), "pass") {
			t.Errorf("the error echoes the URL's credentials: %v", err)
		}
	}
}

func TestPinnedTo(t *testing.T) {
	for v, want := range map[string]bool{"": false, "embedded": true, " embedded ": true} {
		if got, err := PinnedTo(env(map[string]string{CatalogEnv: v})); got != want || err != nil {
			t.Errorf("PinnedTo(%q) = %v, %v", v, got, err)
		}
	}
	if _, err := PinnedTo(env(map[string]string{CatalogEnv: "builtin"})); err == nil {
		t.Error("PinnedTo(builtin) is not an error")
	}
}

func TestLoad(t *testing.T) {
	s := newSpecServer(t, withParam(t))
	o := options(t, s.url())

	r := Load(o)
	if r.Info.Source != SourceEmbedded || r.Info.Reason != ReasonNoCache || r.Catalog != o.Base {
		t.Fatalf("no cache: %+v", r.Info)
	}
	if _, err := Refresh(t.Context(), o, time.Minute); err != nil {
		t.Fatal(err)
	}
	r = Load(o)
	if r.Info.Source != SourceRemote || r.Info.Version != "v-next" || r.Info.FetchedAt.IsZero() ||
		r.Catalog.Find([]string{"remesh", "create"}).Param("finish") == nil {
		t.Fatalf("cached: %+v", r.Info)
	}

	pinned := o
	pinned.Pinned = true
	if r := Load(pinned); r.Info.Source != SourceEmbedded || r.Info.Reason != ReasonPinned {
		t.Fatalf("pinned: %+v", r.Info)
	}
	bad := o
	bad.URL, bad.URLErr = "", errors.New("MESHY_SPEC_URL must be https")
	if r := Load(bad); r.Info.Reason != ReasonBadURL || !strings.Contains(r.Info.Detail, "https") {
		t.Fatalf("bad URL: %+v", r.Info)
	}
	other := o
	other.URL = s.srv.URL + "/other"
	if r := Load(other); r.Info.Reason != ReasonNoCache {
		t.Fatalf("another URL's cache was used: %+v", r.Info)
	}

	// A cache file whose spec no longer matches its digest is not used.
	file := CachePath(o.Dir, o.URL)
	b, _ := os.ReadFile(file)
	os.WriteFile(file, bytes.Replace(b, []byte(`"finish"`), []byte(`"fnish!"`), 1), 0o600)
	if r := Load(o); r.Info.Source != SourceEmbedded || r.Info.Reason != ReasonDamaged {
		t.Fatalf("damaged: %+v", r.Info)
	}
	os.WriteFile(file, []byte("not a cache"), 0o600)
	if r := Load(o); r.Info.Reason != ReasonDamaged {
		t.Fatalf("damaged: %+v", r.Info)
	}
}

func TestRefresh(t *testing.T) {
	s := newSpecServer(t, repoSpec(t))
	o := options(t, s.url())
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	o.Now = func() time.Time { return now }

	out, err := Refresh(t.Context(), o, time.Minute)
	if err != nil || !out.Changed || out.Before.SHA256 != "" || out.After.SHA256 != o.Base.Spec.SHA256 || !out.After.FetchedAt.Equal(now) {
		t.Fatalf("first refresh: %+v, %v", out, err)
	}
	out, err = Refresh(t.Context(), o, time.Minute)
	if err != nil || out.Changed {
		t.Fatalf("same spec: %+v, %v", out, err)
	}
	s.set(withParam(t))
	out, err = Refresh(t.Context(), o, time.Minute)
	if err != nil || !out.Changed || out.Before.SHA256 != o.Base.Spec.SHA256 || out.After.Version != "v-next" {
		t.Fatalf("new spec: %+v, %v", out, err)
	}
	if st := ReadState(o); !st.CheckedAt.Equal(now) || st.Error != "" {
		t.Fatalf("state = %+v", st)
	}
	if got := out.Catalog.Find([]string{"remesh", "create"}); got == nil || got.Param("finish") == nil {
		t.Fatal("the new catalog has no --finish")
	}
}

// A spec that cannot be fetched or used leaves the cache as it was and
// records why.
func TestRefreshFailures(t *testing.T) {
	big := bytes.Repeat([]byte(" "), MaxSize+1)
	cases := []struct {
		name     string
		handle   func(w http.ResponseWriter, r *http.Request)
		unusable bool
		want     string
	}{
		{"bad JSON", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"openapi":`)) }, true, "spec:"},
		{"a spec without the commands the CLI needs", func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"openapi":"3.1.0","info":{"version":"x"},"paths":{"/v2/a":{"get":{"operationId":"a","responses":{"200":{"description":"ok"}}}}}}`))
		}, true, "no tasks get, balance get command"},
		{"too large, by Content-Length", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", strconv.Itoa(len(big)))
			w.Write(big)
		}, true, "more than"},
		{"too large, chunked", func(w http.ResponseWriter, r *http.Request) {
			for i := 0; i < len(big); i += 1 << 20 {
				w.Write(big[i:min(i+1<<20, len(big))])
				w.(http.Flusher).Flush()
			}
		}, true, "more than"},
		{"a redirect to http", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://docs.example/spec", http.StatusFound)
		}, true, "not an https URL"},
		{"HTTP 503", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }, false, "HTTP 503"},
		{"a redirect to a URL with a query", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/spec" {
				http.Redirect(w, r, "/signed?token=SECRET-TOKEN", http.StatusFound)
			}
		}, true, "without credentials, a query or a fragment"},
		{"a redirect whose Location is not a URL", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "https://mirror.example/%zz?token=SECRET-TOKEN")
			w.WriteHeader(http.StatusFound)
		}, true, "a Location that is not a URL"},
		{"a redirect status without a Location", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusFound)
		}, false, "HTTP 302"},
		{"more than five redirects", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/again", http.StatusFound)
		}, false, "more than 5 redirects"},
		{"a redirect to a URL with credentials", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://user:SECRET-TOKEN@"+r.Host+"/other", http.StatusFound)
		}, true, "without credentials, a query or a fragment"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newSpecServer(t, repoSpec(t))
			o := options(t, s.url())
			if _, err := Refresh(t.Context(), o, time.Minute); err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(CachePath(o.Dir, o.URL))
			s.mu.Lock()
			s.handle = tc.handle
			s.mu.Unlock()
			_, err := Refresh(t.Context(), o, time.Minute)
			_, unusable := errors.AsType[*UnusableError](err)
			if err == nil || !strings.Contains(err.Error(), tc.want) || unusable != tc.unusable {
				t.Fatalf("err = %v (unusable %v), want %q (unusable %v)", err, unusable, tc.want, tc.unusable)
			}
			after, _ := os.ReadFile(CachePath(o.Dir, o.URL))
			if !bytes.Equal(before, after) {
				t.Fatal("a failed refresh changed the cache")
			}
			if st := ReadState(o); !strings.Contains(st.Error, tc.want) || st.CheckedAt.IsZero() {
				t.Fatalf("state = %+v", st)
			}
			if strings.Contains(err.Error(), "SECRET-TOKEN") || strings.Contains(ReadState(o).Error, "SECRET-TOKEN") {
				t.Fatalf("the error repeats the redirect's secret: %v", err)
			}
			if r := Load(o); r.Info.Source != SourceRemote || r.Info.SHA256 != o.Base.Spec.SHA256 {
				t.Fatalf("the run no longer uses the cached spec: %+v", r.Info)
			}
		})
	}

	t.Run("offline", func(t *testing.T) {
		s := newSpecServer(t, repoSpec(t))
		o := options(t, s.url())
		s.srv.Close()
		if _, err := Refresh(t.Context(), o, time.Minute); err == nil {
			t.Fatal("no error")
		} else if _, unusable := errors.AsType[*UnusableError](err); unusable {
			t.Fatalf("offline is unusable: %v", err)
		}
		if r := Load(o); r.Info.Source != SourceEmbedded {
			t.Fatalf("%+v", r.Info)
		}
	})

	t.Run("a URL the spec may not be fetched from", func(t *testing.T) {
		s := newSpecServer(t, repoSpec(t))
		for _, u := range []string{"http://docs.example/spec", s.url() + "?token=SECRET-TOKEN", strings.Replace(s.url(), "https://", "https://u:SECRET-TOKEN@", 1)} {
			_, err := Fetch(t.Context(), env(nil), u)
			if _, unusable := errors.AsType[*UnusableError](err); !unusable || strings.Contains(err.Error(), "SECRET-TOKEN") {
				t.Errorf("Fetch(%s) = %v", u, err)
			}
		}
		if s.hits.Load() != 0 {
			t.Fatalf("%d requests sent", s.hits.Load())
		}
	})

	// A failed refresh that cannot record its state says so, and keeps its
	// kind.
	t.Run("state not recorded", func(t *testing.T) {
		s := newSpecServer(t, nil)
		s.handle = func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }
		o := options(t, s.url())
		if err := os.MkdirAll(filepath.Join(statePath(o.Dir, o.URL), "taken"), 0o700); err != nil {
			t.Fatal(err)
		}
		_, err := Refresh(t.Context(), o, time.Minute)
		_, unusable := errors.AsType[*UnusableError](err)
		if err == nil || unusable || !strings.Contains(err.Error(), "HTTP 503") || !strings.Contains(err.Error(), "recording it for meshy catalog status failed") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		s := newSpecServer(t, repoSpec(t))
		release := make(chan struct{})
		defer close(release)
		s.handle = func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}
		o := options(t, s.url())
		start := time.Now()
		_, err := Refresh(t.Context(), o, 200*time.Millisecond)
		if err == nil || time.Since(start) > 5*time.Second || !strings.Contains(err.Error(), "deadline exceeded") || !strings.Contains(err.Error(), "/spec") {
			t.Fatalf("err = %v after %v", err, time.Since(start))
		}
	})
}

// Runs refreshing at once all end with a whole cache file.
func TestConcurrentRefresh(t *testing.T) {
	s := newSpecServer(t, withParam(t))
	o := options(t, s.url())
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Go(func() {
			if _, err := Refresh(context.Background(), o, time.Minute); err != nil {
				errs <- err
			}
			if r := Load(o); r.Info.Source == SourceEmbedded && r.Info.Reason == ReasonDamaged {
				errs <- errors.New(r.Info.Detail)
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if r := Load(o); r.Info.Version != "v-next" {
		t.Fatalf("%+v", r.Info)
	}
	entries, _ := os.ReadDir(filepath.Join(o.Dir, cacheDir))
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Errorf("left %s behind", e.Name())
		}
	}
}

func TestDue(t *testing.T) {
	s := newSpecServer(t, repoSpec(t))
	o := options(t, s.url())
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	o.Now = func() time.Time { return now }

	if !Due(o) || !MayFetchNow(o) {
		t.Fatal("no cache: not due")
	}
	// A background refresh started: the next runs start none, but one
	// that meets an unknown command still fetches.
	if err := MarkStarted(o); err != nil {
		t.Fatal(err)
	}
	if Due(o) || !MayFetchNow(o) {
		t.Fatal("just started: due, or no fetch for an unknown command")
	}
	now = now.Add(RetryAfter)
	if !Due(o) {
		t.Fatal("started long ago without a cache: not due")
	}
	// A refresh that ended (here, failed) holds back both.
	s.srv.Close()
	if _, err := Refresh(t.Context(), o, time.Minute); err == nil {
		t.Fatal("no error")
	}
	if Due(o) || MayFetchNow(o) {
		t.Fatal("just failed: due, or a fetch for an unknown command")
	}
	now = now.Add(2 * time.Minute)
	if Due(o) || !MayFetchNow(o) {
		t.Fatal("failed 2 minutes ago: background due, or no fetch for an unknown command")
	}
	now = now.Add(RetryAfter)
	s = newSpecServer(t, repoSpec(t))
	o.URL = s.url()
	if _, err := Refresh(t.Context(), o, time.Minute); err != nil {
		t.Fatal(err)
	}
	now = now.Add(TTL - time.Minute)
	if Due(o) {
		t.Fatal("fresh cache: due")
	}
	now = now.Add(2 * time.Minute)
	if !Due(o) {
		t.Fatal("cache older than TTL: not due")
	}
	pinned := o
	pinned.Pinned = true
	if Due(pinned) || MayFetchNow(pinned) {
		t.Fatal("pinned: due")
	}
	// A clock set back leaves a cache dated ahead of it: refreshed.
	now = now.Add(-48 * time.Hour)
	if !Due(o) {
		t.Fatal("cache dated ahead of the clock: not due")
	}
}

// A cache another run is replacing cannot be opened for a moment on
// Windows: the read is tried again, and the run still uses the cached spec
// rather than taking the cache for damaged. Any other error, such as a
// missing file or a permission refused, is returned at once.
func TestAReadDuringAReplace(t *testing.T) {
	s := newSpecServer(t, withParam(t))
	o := options(t, s.url())
	if _, err := Refresh(t.Context(), o, time.Minute); err != nil {
		t.Fatal(err)
	}
	errBusy := errors.New("the process cannot access the file because it is being used by another process")
	origRetryable, origRead := retryable, osReadFile
	t.Cleanup(func() { retryable, osReadFile = origRetryable, origRead })
	retryable = func(err error) bool { return errors.Is(err, errBusy) }
	calls := 0
	var fail error
	osReadFile = func(name string) ([]byte, error) {
		calls++
		if strings.HasSuffix(name, ".spec") && calls <= 2 && fail != nil {
			return nil, &fs.PathError{Op: "open", Path: name, Err: fail}
		}
		return origRead(name)
	}
	fail = errBusy
	if r := Load(o); r.Info.Source != SourceRemote || r.Info.Version != "v-next" || calls != 3 {
		t.Fatalf("busy: %d reads, %+v", calls, r.Info)
	}
	calls, fail = 0, fs.ErrPermission
	if r := Load(o); r.Info.Source != SourceEmbedded || calls != 1 {
		t.Fatalf("permission: %d reads, %+v", calls, r.Info)
	}
	calls, fail = 0, nil
	if _, err := readFile(filepath.Join(o.Dir, "no-such-file")); !errors.Is(err, fs.ErrNotExist) || calls != 1 {
		t.Fatalf("missing: %d reads, err %v", calls, err)
	}
}

// Cached takes the version, digest and fetch time of the cached spec from
// one read of the cache file: another run replacing the file meanwhile
// cannot give catalog status the version of one copy and the fetch time of
// another.
func TestCachedIsOneRead(t *testing.T) {
	s := newSpecServer(t, withParam(t))
	o := options(t, s.url())
	if _, ok := Cached(o); ok {
		t.Fatal("no cache, but Cached named one")
	}
	first := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	o.Now = func() time.Time { return first }
	if _, err := Refresh(t.Context(), o, time.Minute); err != nil {
		t.Fatal(err)
	}
	copyA, err := os.ReadFile(CachePath(o.Dir, o.URL))
	if err != nil {
		t.Fatal(err)
	}
	// Another run caches the committed spec an hour later.
	s.set(repoSpec(t))
	o.Now = func() time.Time { return first.Add(time.Hour) }
	if _, err := Refresh(t.Context(), o, time.Minute); err != nil {
		t.Fatal(err)
	}
	// The first read finds the first copy; any read after it, the second.
	origRead := osReadFile
	t.Cleanup(func() { osReadFile = origRead })
	reads := 0
	osReadFile = func(name string) ([]byte, error) {
		if strings.HasSuffix(name, ".spec") {
			if reads++; reads == 1 {
				return copyA, nil
			}
		}
		return origRead(name)
	}
	c, ok := Cached(o)
	if !ok || c.Version != "v-next" || c.SHA256 != sha256Hex(withParam(t)) || !c.FetchedAt.Equal(first) {
		t.Fatalf("Cached = %+v, %v; want v-next fetched at %v", c, ok, first)
	}
}
