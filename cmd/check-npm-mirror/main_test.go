package main

import (
	"context"
	"crypto/sha1"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

const (
	win       = "@meshy-ai/cli-win32-x64"
	next      = "2.0.0-beta.1"
	published = "2026-01-02T03:04:05.678Z"
)

type transport func(*http.Request) *http.Response

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r), nil
}

func release() manifest {
	return manifest{Name: "meshy-cli", Version: next, OptionalDependencies: map[string]string{
		win: next, "@meshy-ai/cli-new-target": next,
	}}
}

func response(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}

// Serve full documents with an unrelated latest tag. No sockets or package manager.
func registry(t *testing.T, change func(*http.Request, *manifest, *string) *http.Response) *http.Client {
	t.Helper()
	c := newClient()
	c.Transport = transport(func(r *http.Request) *http.Response {
		if r.Method != "GET" || r.Header.Get("Authorization") != "" || r.URL.Scheme != "https" || r.URL.User != nil {
			t.Fatalf("unexpected request %v", r)
		}
		switch r.URL.Host {
		case "registry.npmjs.org", "registry.npmmirror.com", "cdn.npmmirror.com":
		default:
			t.Fatalf("unexpected host %s", r.URL.Host)
		}
		name, _, archive := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/-/")
		m := release()
		m.Name = name
		if strings.HasPrefix(name, "@meshy-ai/cli-") {
			m.OptionalDependencies = nil
		}
		body := "archive"
		sum := sha512.Sum512([]byte(body))
		short := sha1.Sum([]byte(body))
		m.Dist.Integrity = "sha512-" + base64.StdEncoding.EncodeToString(sum[:])
		m.Dist.Shasum = hex.EncodeToString(short[:])
		m.Dist.Tarball = "https://" + r.URL.Host + "/" + name + "/-/" + strings.TrimPrefix(name, "@meshy-ai/") + "-" + next + ".tgz"
		stamp := published
		if res := change(r, &m, &stamp); res != nil {
			return res
		}
		if archive || r.URL.Host == "cdn.npmmirror.com" {
			return response(200, body)
		}
		data, _ := json.Marshal(map[string]any{
			"dist-tags": map[string]string{"latest": "1.0.0"},
			"versions":  map[string]manifest{next: m},
			"time":      map[string]string{next: stamp},
		})
		return response(200, string(data))
	})
	return c
}

func TestReleaseSet(t *testing.T) {
	downloads := map[string]int{}
	c := registry(t, func(r *http.Request, m *manifest, _ *string) *http.Response {
		if strings.HasSuffix(r.URL.Path, ".tgz") {
			downloads[m.Name]++
		}
		return nil
	})
	if err := check(context.Background(), c, release(), nil); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"meshy-cli", "@meshy-ai/cli", win, "@meshy-ai/cli-new-target"} {
		if downloads[name] != 2 {
			t.Errorf("%s: got %d downloads", name, downloads[name])
		}
	}
}

func TestUnsynced(t *testing.T) {
	for _, problem := range []string{"version", "time", "stale", "integrity", "shasum", "tarball", "redirect", "download", "hash"} {
		t.Run(problem, func(t *testing.T) {
			c := registry(t, func(r *http.Request, m *manifest, stamp *string) *http.Response {
				if r.URL.Host != "registry.npmmirror.com" || m.Name != win {
					return nil
				}
				if strings.HasSuffix(r.URL.Path, ".tgz") {
					switch problem {
					case "download":
						return response(503, "")
					case "hash":
						return response(200, "corrupt")
					case "redirect":
						res := response(302, "")
						res.Header.Set("Location", "https://example.org/untrusted")
						return res
					}
					return nil
				}
				switch problem {
				case "version":
					return response(200, `{"versions":{"1.0.0":{}}}`)
				case "time":
					*stamp = ""
				case "stale":
					*stamp = "2026-01-01T00:00:00Z"
				case "integrity":
					m.Dist.Integrity = ""
				case "shasum":
					m.Dist.Shasum = "different"
				case "tarball":
					m.Dist.Tarball = "https://example.org/untrusted"
				}
				return nil
			})
			err := check(context.Background(), c, release(), nil)
			if err == nil || !strings.Contains(err.Error(), win+"@"+next) {
				t.Fatalf("want failing Windows pin, got %v", err)
			}
		})
	}
}

func TestDelay(t *testing.T) {
	misses, alias := 0, 0
	c := registry(t, func(r *http.Request, m *manifest, _ *string) *http.Response {
		if r.URL.Host != "registry.npmmirror.com" {
			return nil
		}
		switch m.Name {
		case "@meshy-ai/cli":
			if !strings.HasSuffix(r.URL.Path, ".tgz") {
				alias++
			}
		case win:
			if strings.HasSuffix(r.URL.Path, ".tgz") {
				res := response(302, "")
				res.Header.Set("Location", "https://cdn.npmmirror.com/packages/%40meshy-ai/cli-win32-x64/"+next+"/cli-win32-x64-"+next+".tgz")
				return res
			}
			misses++
			if misses < 3 {
				return response(404, "")
			}
		}
		return nil
	})
	if err := check(context.Background(), c, release(), []time.Duration{0, 0}); err != nil {
		t.Fatal(err)
	}
	if misses != 3 || alias != 1 {
		t.Fatalf("attempts: Windows %d, alias %d", misses, alias)
	}
}

func TestAliasMustListAllPlatforms(t *testing.T) {
	c := registry(t, func(r *http.Request, m *manifest, _ *string) *http.Response {
		if m.Name == "@meshy-ai/cli" && r.URL.Host == "registry.npmmirror.com" {
			delete(m.OptionalDependencies, win)
		}
		return nil
	})
	if err := check(context.Background(), c, release(), nil); err == nil || !strings.Contains(err.Error(), "@meshy-ai/cli@") {
		t.Fatal(err)
	}
}

func TestRetryLimit(t *testing.T) {
	attempts := 0
	c := registry(t, func(r *http.Request, m *manifest, _ *string) *http.Response {
		if m.Name == win && r.URL.Host == "registry.npmmirror.com" {
			attempts++
			return response(404, "private response body")
		}
		return nil
	})
	err := check(context.Background(), c, release(), []time.Duration{0, 0})
	if attempts != 3 || err == nil || err.Error() != win+"@"+next+": npmmirror: HTTP 404" {
		t.Fatalf("attempts %d, error %v", attempts, err)
	}
}

func TestReleaseJob(t *testing.T) {
	b, err := os.ReadFile("../../.github/workflows/release.yml")
	if err != nil {
		t.Fatal(err)
	}
	workflow := strings.ReplaceAll(string(b), "\r\n", "\n")
	_, job, ok := strings.Cut(workflow, "\n  mirror:\n")
	job, _, _ = strings.Cut(job, "\n  github:\n")
	if !ok || !strings.Contains(job, "needs: [plan, npm]") || !strings.Contains(job, "needs.plan.outputs.version") ||
		!strings.Contains(job, "go run ./cmd/check-npm-mirror") || strings.Contains(job, "write") || strings.Contains(job, "environment:") ||
		!strings.Contains(workflow, "\n  github:\n    needs: [plan, npm]") {
		t.Fatal("expected independent read-only mirror verification after npm publication")
	}
}
