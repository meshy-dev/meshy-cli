package proxy_test

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/proxy"
	"github.com/meshy-dev/meshy-cli/internal/proxy/proxytest"
)

func env(kv ...string) func(string) string {
	m := map[string]string{}
	for i := 0; i < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return func(k string) string { return m[k] }
}

// via is the proxy a request to rawURL goes through ("" for direct), or
// the error that stops it.
func via(t *testing.T, s proxy.Settings, rawURL string) (string, error) {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.Proxy(u)
	if p == nil {
		return "", err
	}
	return p.String(), err
}

func TestNoProxyVariableChangesNothing(t *testing.T) {
	for _, e := range []func(string) string{
		env(),
		env("HTTPS_PROXY", "  ", "http_proxy", "\t", "NO_PROXY", "example.com"),
	} {
		for _, u := range []string{"https://api.meshy.ai/openapi/v2", "http://api.example.com/"} {
			if p, err := via(t, proxy.FromEnv(e), u); p != "" || err != nil {
				t.Errorf("%s goes through %q (%v), want direct", u, p, err)
			}
		}
	}
}

func TestBothSpellingsLowercaseFirst(t *testing.T) {
	s := proxy.FromEnv(env(
		"https_proxy", "http://lower:1", "HTTPS_PROXY", "http://upper:1",
		"http_proxy", "http://lower:2", "HTTP_PROXY", "http://upper:2",
		"no_proxy", "lower.example", "NO_PROXY", "upper.example",
	))
	for u, want := range map[string]string{
		"https://api.example.com/": "http://lower:1",
		"http://api.example.com/":  "http://lower:2",
		"https://lower.example/":   "",
		"https://upper.example/":   "http://lower:1",
	} {
		if got, err := via(t, s, u); got != want || err != nil {
			t.Errorf("%s: via %q (%v), want %q", u, got, err, want)
		}
	}
	s = proxy.FromEnv(env("HTTPS_PROXY", " http://upper:1 ", "NO_PROXY", "upper.example"))
	if got, _ := via(t, s, "https://api.example.com/"); got != "http://upper:1" {
		t.Errorf("uppercase alone: via %q", got)
	}
	if got, _ := via(t, s, "https://upper.example/"); got != "" {
		t.Errorf("uppercase NO_PROXY alone: via %q", got)
	}
}

func TestHTTPSFallsBackToHTTPProxyAndHTTPDoesNot(t *testing.T) {
	for _, c := range []struct {
		env          func(string) string
		https, plain string
	}{
		{env("HTTP_PROXY", "http://p:3128"), "http://p:3128", "http://p:3128"},
		{env("HTTPS_PROXY", "https://s:3129"), "https://s:3129", ""},
		{env("HTTPS_PROXY", "https://s:3129", "HTTP_PROXY", "http://p:3128"), "https://s:3129", "http://p:3128"},
	} {
		s := proxy.FromEnv(c.env)
		if got, _ := via(t, s, "https://api.meshy.ai/x"); got != c.https {
			t.Errorf("https: via %q, want %q", got, c.https)
		}
		if got, _ := via(t, s, "http://api.example.com/x"); got != c.plain {
			t.Errorf("http: via %q, want %q", got, c.plain)
		}
	}
}

func TestAnInvalidProxyStopsEveryRequestAndNamesOnlyTheVariable(t *testing.T) {
	for _, value := range []string{
		"http://user:s3cret@proxy.example:notaport",
		"proxy.example:3128",
		"ftp://proxy.example:21",
		"socks5://proxy.example:1080",
		"http://user:%E0%A4%A@proxy.example:8080",
		"http://user:%FF@proxy.example:8080",
		"http://proxy.example:8080/?x=1",
		"http://proxy.example:8080/path",
		"http://proxy.example:8080#x",
		"http://proxy.example:65536",
		"http://:3128",
		"::",
		// A host whose last label is a number is an IPv4 address to 0.8.
		"http://192.168.1.999:3128",
		"http://1.2.3.4.5:3128",
		"http://foo.123:3128",
		"http://08.0.0.1:3128",
		"http://4294967296:3128",
		"http://0xffffffffffffffffffff:3128",
		`http://user:a\b@proxy.example:3128`,
		// A WHATWG URL refuses a % left in a host, an IPv6 zone included,
		// also once a tab is dropped.
		"http://user:s3cret@[fe80::1%25en0]:3128",
		"http://[::\t1%25lo0]:3128",
		"http://100%25.example:3128",
	} {
		s := proxy.FromEnv(env("HTTPS_PROXY", value, "HTTP_PROXY", "http://fine:3128", "NO_PROXY", "*"))
		for _, u := range []string{"https://api.meshy.ai/x", "http://127.0.0.1:1/x", "http://api.example.com/"} {
			p, err := via(t, s, u)
			if p != "" || err == nil || err.Error() != "HTTPS_PROXY is not a valid proxy URL (expected http://host:port or https://host:port); fix or unset it" {
				t.Errorf("HTTPS_PROXY=%q, %s: via %q, error %v", value, u, p, err)
			}
		}
	}
	_, err := via(t, proxy.FromEnv(env("http_proxy", "s3cret")), "http://api.example.com/")
	if err == nil || !strings.HasPrefix(err.Error(), "http_proxy is not") || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("error %v", err)
	}
}

func TestValidProxyValues(t *testing.T) {
	for value, want := range map[string]string{
		"http://proxy:3128":             "http://proxy:3128",
		"http://proxy:3128/":            "http://proxy:3128/",
		"https://proxy":                 "https://proxy",
		"HTTP://proxy:3128":             "http://proxy:3128",
		"http://user:p%40ss@proxy:3128": "http://user:p%40ss@proxy:3128",
		"http://[2001:db8::1]:3128":     "http://[2001:db8::1]:3128",
		"http://proxy:3128/?":           "http://proxy:3128/?",
		"http://user:contraseña@proxy":  "http://user:contrase%C3%B1a@proxy",
		"http://usér:p@proxy":           "http://us%C3%A9r:p@proxy",
		// 0.8 read these hosts as IPv4 addresses and connected there.
		"http://10.1:3128":       "http://10.0.0.1:3128",
		"http://010.0.0.1:3128":  "http://8.0.0.1:3128",
		"http://0x0a.0.0.1":      "http://10.0.0.1",
		"http://1.2.3.4.:3128":   "http://1.2.3.4:3128",
		"http://4294967295:3128": "http://255.255.255.255:3128",
		"http://123.foo:3128":    "http://123.foo:3128",
		// 0.8 dropped tabs and line breaks wherever they were.
		"ht\ntp://pro\txy:31\r\n28": "http://proxy:3128",
	} {
		if got, err := via(t, proxy.FromEnv(env("HTTP_PROXY", value)), "http://api.example.com/"); got != want || err != nil {
			t.Errorf("%q: via %q (%v), want %q", value, got, err, want)
		}
	}
	// The user and password the proxy gets, as 0.8 sent them: characters as
	// typed, escapes decoded, literal tabs and line breaks dropped; nothing
	// unless both are given.
	for value, want := range map[string]string{
		"http://user:demo[42]@proxy:3128":            "user:demo[42]",
		"http://user:demo word@proxy:3128":           "user:demo word",
		"http://us er:a\"b<c>d^e`f{g|h}i@proxy:3128": "us er:a\"b<c>d^e`f{g|h}i",
		"http://user:a@b@proxy:3128":                 "user:a@b",
		"http://user:pa%20ss@proxy:3128":             "user:pa ss",
		"http://user:p'w(x)*!$&+,;=~@proxy:3128":     "user:p'w(x)*!$&+,;=~",
		"http://user:contraseña@proxy:3128":          "user:contraseña",
		"http://us\ter:demo\r\nword@proxy:3128":      "user:demoword",
		"http://user:pa%0A%09ss@proxy:3128":          "user:pa\n\tss",
		"http://user@proxy:3128":                     "",
		"http://user:@proxy:3128":                    "",
		"http://:fixture@proxy:3128":                 "",
		"http://:@proxy:3128":                        "",
		"http://us\ner:\n@proxy:31\n28":              "",
	} {
		p, err := proxy.FromEnv(env("HTTPS_PROXY", value)).Proxy(&url.URL{Scheme: "https", Host: "api.example.com"})
		if err != nil || p == nil || p.Host != "proxy:3128" {
			t.Errorf("%q: proxy %v (%v)", value, p, err)
			continue
		}
		got := "" // no credentials
		if p.User != nil {
			password, _ := p.User.Password()
			got = p.User.Username() + ":" + password
		}
		if got != want {
			t.Errorf("%q: credentials %q, want %q", value, got, want)
		}
	}
}

func TestThisMachineGoesDirect(t *testing.T) {
	s := proxy.FromEnv(env("HTTP_PROXY", "http://p:3128"))
	for _, u := range []string{
		"http://localhost:8080/", "http://LOCALHOST/", "https://localhost/",
		"http://127.0.0.1:1/", "http://127.0.0.2/", "http://127.255.255.254/",
		"http://[::1]:1/", "http://[::ffff:127.0.0.1]/",
	} {
		if got, err := via(t, s, u); got != "" || err != nil {
			t.Errorf("%s: via %q (%v), want direct", u, got, err)
		}
	}
	for _, u := range []string{"http://128.0.0.1/", "http://10.0.0.1/", "http://[::2]/", "http://localhost.example/", "http://0.0.0.0/"} {
		if got, _ := via(t, s, u); got == "" {
			t.Errorf("%s goes direct, want the proxy", u)
		}
	}
}

func TestNoProxy(t *testing.T) {
	for _, c := range []struct {
		list           string
		direct, proxed []string
	}{
		{"*", []string{"https://api.meshy.ai/", "http://10.0.0.1/"}, nil},
		{"a.example, *", []string{"https://api.meshy.ai/"}, nil},
		{"example.com", []string{"https://example.com/", "https://api.example.com/", "https://EXAMPLE.com/"}, []string{"https://notexample.com/", "https://example.com.evil/"}},
		{" .example.com ", []string{"https://api.example.com/", "https://example.com/"}, []string{"https://notexample.com/"}},
		{"*.example.com", []string{"https://api.example.com/", "https://example.com/"}, []string{"https://notexample.com/"}},
		{"*example.com", nil, []string{"https://example.com/", "https://api.example.com/"}},
		{"a.example b.example\tc.example", []string{"https://a.example/", "https://x.b.example/", "https://c.example/"}, []string{"https://d.example/"}},
		{"EXAMPLE.com:8443", []string{"https://example.com:8443/", "https://a.example.com:8443/"}, []string{"https://example.com/", "http://example.com:8080/"}},
		{"example.com:443", []string{"https://example.com/"}, []string{"http://example.com/"}},
		{"10.0.0.0/8,192.168.1.1", []string{"http://10.1.2.3/", "http://192.168.1.1:8080/"}, []string{"http://11.0.0.1/", "http://192.168.1.2/", "http://ten.example/"}},
		{"192.168.1.1:8080", []string{"http://192.168.1.1:8080/"}, []string{"http://192.168.1.1/"}},
		{"[2001:db8::1]:443,2001:db8::2,2001:db9::/32,[2001:db8::3]", []string{"https://[2001:db8::1]/", "https://[2001:db8::2]:8443/", "https://[2001:db9::5]/", "https://[2001:db8::3]/"}, []string{"http://[2001:db8::1]/"}},
		{"::ffff:10.0.0.0/104", []string{"http://10.1.2.3/", "http://[::ffff:10.1.2.3]/"}, []string{"http://11.0.0.1/"}},
		// Each reading is applied to the whole list; neither takes these.
		{"intranet.example *", []string{"https://intranet.example/"}, []string{"https://api.meshy.ai/"}},
		{"intranet.example 10.0.0.0/8", []string{"https://intranet.example/"}, []string{"http://10.1.2.3/"}},
		{"[intranet.example]", nil, []string{"https://intranet.example/"}},
		// 0.8 compares a bracketed IPv4-mapped entry with the URL's host in
		// WHATWG's hex form; Go reads a bracketed entry without a port as a
		// domain.
		{"[::ffff:a01:203]", []string{"http://[::ffff:10.1.2.3]/", "http://[::ffff:a01:203]/"}, []string{"http://10.1.2.3/"}},
		{"[::ffff:10.1.2.3]", nil, []string{"http://[::ffff:10.1.2.3]/", "http://[::ffff:a01:203]/"}},
		// A WHATWG URL has no IPv6 zone; Go reads the entry as a domain.
		{"[fe80::1%en0]", nil, []string{"http://[fe80::1%25en0]/"}},
		// Go matches a zoned address by its bytes, and reads a zoned entry
		// as a domain.
		{"fe80::/10", []string{"http://[fe80::1%25eth0]:8080/", "http://[fe80::1]/"}, []string{"http://[2001:db8::1]/"}},
		{"fe80::1%eth0", nil, []string{"http://[fe80::1]/", "http://[fe80::1%25eth0]/"}},
		// 0.8 compares ports as numbers, Go as text.
		{"example.com:08443", []string{"https://example.com:8443/", "https://a.example.com:08443/"}, []string{"https://example.com:8444/", "https://example.com/"}},
		{"example.com:8443", []string{"https://example.com:08443/"}, []string{"https://example.com:08444/"}},
		{",, ,", nil, []string{"https://api.meshy.ai/"}},
	} {
		s := proxy.FromEnv(env("HTTP_PROXY", "http://p:3128", "NO_PROXY", c.list))
		for _, u := range c.direct {
			if got, _ := via(t, s, u); got != "" {
				t.Errorf("NO_PROXY=%q: %s goes through %q, want direct", c.list, u, got)
			}
		}
		for _, u := range c.proxed {
			if got, _ := via(t, s, u); got == "" {
				t.Errorf("NO_PROXY=%q: %s goes direct, want the proxy", c.list, u)
			}
		}
	}
}

// target is a server on loopback that counts the requests it answers.
type target struct {
	srv  *httptest.Server
	hits atomic.Int64
}

func newTarget(t *testing.T, tls bool) *target {
	tg := &target{}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tg.hits.Add(1)
		io.WriteString(w, "ok")
	})
	if tls {
		tg.srv = httptest.NewTLSServer(h)
	} else {
		tg.srv = httptest.NewServer(h)
	}
	t.Cleanup(tg.srv.Close)
	return tg
}

func (tg *target) addr() string { return tg.srv.Listener.Addr().String() }

// client goes through the proxy getenv names and trusts tg's certificate
// under any name.
func client(getenv func(string) string, tg *target) *http.Client {
	t := proxy.Transport(getenv)
	if tg != nil && tg.srv.Certificate() != nil {
		roots := x509.NewCertPool()
		roots.AddCert(tg.srv.Certificate())
		t.TLSClientConfig = &tls.Config{RootCAs: roots, ServerName: "example.com"}
	}
	return &http.Client{Transport: t}
}

func get(c *http.Client, u string) (string, error) {
	resp, err := c.Get(u)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.Status + " " + string(b), err
}

func TestAnHTTPSRequestTunnelsThroughHTTPProxy(t *testing.T) {
	tg := newTarget(t, true)
	p := proxytest.Start(t, tg.addr(), proxytest.Options{})
	got, err := get(client(env("HTTP_PROXY", p.URL), tg), "https://api.example.invalid/x")
	if err != nil || got != "200 OK ok" {
		t.Fatalf("got %q, %v", got, err)
	}
	if c := p.Connects(); !slices.Equal(c, []string{"api.example.invalid:443"}) || len(p.Forwarded()) != 0 {
		t.Errorf("CONNECTs %q, forwarded %q", c, p.Forwarded())
	}
}

func TestAnHTTPRequestIsForwardedAndThisMachineGoesDirect(t *testing.T) {
	tg := newTarget(t, false)
	p := proxytest.Start(t, tg.addr(), proxytest.Options{Connect: http.StatusForbidden})
	c := client(env("HTTP_PROXY", p.URL), nil)
	if got, err := get(c, "http://api.example.invalid/x"); err != nil || got != "200 OK ok" {
		t.Fatalf("got %q, %v", got, err)
	}
	if f := p.Forwarded(); !slices.Equal(f, []string{"api.example.invalid"}) {
		t.Errorf("forwarded %q", f)
	}
	_, port, _ := net.SplitHostPort(tg.addr())
	for _, host := range []string{"127.0.0.1", "localhost"} {
		if got, err := get(c, "http://"+net.JoinHostPort(host, port)+"/x"); err != nil || got != "200 OK ok" {
			t.Errorf("%s: got %q, %v", host, got, err)
		}
	}
	if len(p.Forwarded()) != 1 || len(p.Connects()) != 0 || tg.hits.Load() != 3 {
		t.Errorf("forwarded %q, CONNECTs %q, hits %d: this machine must go direct", p.Forwarded(), p.Connects(), tg.hits.Load())
	}
}

func TestAnInvalidProxySendsNothing(t *testing.T) {
	tg := newTarget(t, false)
	c := client(env("HTTP_PROXY", "http://user:s3cret@proxy.example:notaport"), nil)
	_, err := get(c, tg.srv.URL+"/x")
	pe := proxy.Failure(err)
	if pe == nil || !strings.Contains(pe.Error(), "HTTP_PROXY is not a valid proxy URL") || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("error %v", err)
	}
	if tg.hits.Load() != 0 {
		t.Error("the request went direct")
	}
}

func TestFailuresAtTheProxy(t *testing.T) {
	tg := newTarget(t, true)
	refusing := proxytest.Start(t, tg.addr(), proxytest.Options{Connect: http.StatusProxyAuthRequired})
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedURL := "http://" + closed.Addr().String()
	closed.Close()
	untrusted := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(untrusted.Close)

	for _, c := range []struct {
		name, proxyURL, want string
	}{
		{"CONNECT refused", refusing.URL, "the proxy refused the request: CONNECT answered HTTP 407 (Proxy Authentication Required)"},
		{"nothing listens", closedURL, "the connection to the proxy failed: dial tcp "},
		{"untrusted https:// proxy", untrusted.URL, "the connection to the proxy failed: tls: failed to verify certificate"},
	} {
		// The client trusts no test certificate (httptest's servers share
		// one), so the https:// proxy's is not trusted either.
		_, err := get(client(env("HTTPS_PROXY", c.proxyURL), nil), "https://api.example.invalid/x")
		pe := proxy.Failure(err)
		if pe == nil || !strings.HasPrefix(pe.Error(), c.want) {
			t.Errorf("%s: error %v, want %q", c.name, err, c.want)
		}
	}
	if tg.hits.Load() != 0 {
		t.Error("a request reached the target")
	}
	if proxy.Failure(&net.OpError{Op: "dial", Err: io.EOF}) != nil || proxy.Failure(io.EOF) != nil {
		t.Error("a failure elsewhere is not the proxy's")
	}
}
