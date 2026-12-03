// Package proxy sends the CLI's requests through the proxy the environment
// names, as 0.8 did (D-093, D-099). Every client that leaves this machine
// takes its transport from Transport: the API, sign-in and file downloads.
//
// Go's own http.ProxyFromEnvironment differs from 0.8 where it matters
// behind a proxy: an https: URL uses HTTPS_PROXY alone, never HTTP_PROXY; a
// value it cannot parse is ignored, so the request goes direct, or read with
// http:// put in front; and it reads the process environment once, whatever
// environment the run was given.
package proxy

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Hint is what to check when a request failed at the proxy.
const Hint = "Check HTTPS_PROXY, HTTP_PROXY and NO_PROXY (or unset them)"

// Settings are the proxy variables of one environment.
type Settings struct {
	// https is the proxy of https: URLs; nil sends them to http.
	https *url.URL
	// http is the proxy of http: URLs, and of https: ones when https is
	// nil; nil is none.
	http *url.URL
	// direct lists the hosts NO_PROXY sends direct.
	direct noProxy
	// invalid names the variable whose value is not a usable proxy URL:
	// every request then fails, rather than going direct.
	invalid string
}

// first is the first of names with a non-blank value: lowercase first, as
// curl and 0.8 read them.
func first(getenv func(string) string, names ...string) (name, value string) {
	for _, n := range names {
		if v := strings.TrimSpace(getenv(n)); v != "" {
			return n, v
		}
	}
	return "", ""
}

// FromEnv reads the proxy variables of getenv; nil reads the process's.
func FromEnv(getenv func(string) string) Settings {
	if getenv == nil {
		getenv = os.Getenv
	}
	var s Settings
	for _, v := range []struct {
		names [2]string
		dst   **url.URL
	}{
		{[2]string{"https_proxy", "HTTPS_PROXY"}, &s.https},
		{[2]string{"http_proxy", "HTTP_PROXY"}, &s.http},
	} {
		name, value := first(getenv, v.names[:]...)
		if value == "" {
			continue
		}
		u, ok := parse(value)
		if !ok {
			return Settings{invalid: name}
		}
		*v.dst = u
	}
	if s.https != nil || s.http != nil {
		_, list := first(getenv, "no_proxy", "NO_PROXY")
		s.direct = parseNoProxy(list)
	}
	return s
}

// parse reads a proxy URL as 0.8 accepted one: http or https, a host, a
// port that is a port, a user and password that decode to UTF-8, and
// nothing after the host but "/". Anything else, such as host:port without
// a scheme or a socks5:// URL, is not a proxy this CLI uses.
func parse(value string) (*url.URL, bool) {
	// 0.8 took letters outside ASCII in a user or password as typed and
	// percent-encoded them; Go refuses them unencoded.
	var b strings.Builder
	for i := range len(value) {
		if c := value[i]; c >= utf8.RuneSelf {
			fmt.Fprintf(&b, "%%%02X", c)
		} else {
			b.WriteByte(c)
		}
	}
	u, err := url.Parse(b.String())
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Opaque != "" || u.Hostname() == "" {
		return nil, false
	}
	if password, _ := u.User.Password(); !utf8.ValidString(u.User.Username()) || !utf8.ValidString(password) {
		return nil, false
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n > 65535 {
			return nil, false
		}
	}
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, false
	}
	return u, true
}

// Proxy is the proxy of a request to u: nil for none. It fails when a
// proxy variable is not usable.
func (s Settings) Proxy(u *url.URL) (*url.URL, error) {
	if s.invalid != "" {
		return nil, &Error{msg: fmt.Sprintf("%s is not a valid proxy URL (expected http://host:port or https://host:port); fix or unset it", s.invalid)}
	}
	var p *url.URL
	switch u.Scheme {
	case "https":
		p = cmp.Or(s.https, s.http)
	case "http":
		p = s.http
	}
	if p == nil || s.goesDirect(u) {
		return nil, nil
	}
	return p, nil
}

// goesDirect is whether a request to u skips the proxy: one to this
// machine (localhost, 127.0.0.0/8, ::1), so a credential for a local API
// never crosses the proxy, or to a host NO_PROXY lists.
func (s Settings) goesDirect(u *url.URL) bool {
	host := strings.ToLower(u.Hostname())
	if host == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(host)
	ip = ip.Unmap()
	if err == nil && ip.IsLoopback() {
		return true
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	return s.direct.match(host, port, ip, err == nil)
}

// Transport is a clone of http.DefaultTransport whose requests go through
// the proxy getenv names; nil getenv reads the process's environment.
func Transport(getenv func(string) string) *http.Transport {
	s := FromEnv(getenv)
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = func(r *http.Request) (*url.URL, error) { return s.Proxy(r.URL) }
	// Go turns a CONNECT the proxy refused into an error that is just the
	// status text ("Forbidden"), which reads as the API's answer.
	t.OnProxyConnectResponse = func(_ context.Context, _ *url.URL, _ *http.Request, resp *http.Response) error {
		if resp.StatusCode == http.StatusOK {
			return nil
		}
		return &Error{msg: fmt.Sprintf("the proxy refused the request: CONNECT answered HTTP %d (%s)", resp.StatusCode, http.StatusText(resp.StatusCode))}
	}
	return t
}

// Through is whether c sends req through a proxy, or would fail it for
// an unusable proxy setting.
func Through(c *http.Client, req *http.Request) bool {
	t, ok := c.Transport.(*http.Transport)
	if !ok || t.Proxy == nil {
		return false
	}
	u, err := t.Proxy(req)
	return u != nil || err != nil
}

// Error is a request that failed at the proxy, before it reached its
// target: nothing was sent there.
type Error struct {
	msg string
	err error
}

func (e *Error) Error() string { return e.msg }
func (e *Error) Unwrap() error { return e.err }

// Failure is err's failure at the proxy, or nil when it did not fail there:
// a proxy variable is not usable, the proxy refused to open a tunnel, or
// the connection to the proxy itself failed (a refused dial, a certificate
// an https:// proxy presented). The message names the proxy's address at
// most, never its user or password.
func Failure(err error) *Error {
	if e, ok := errors.AsType[*Error](err); ok {
		return e
	}
	if op, ok := errors.AsType[*net.OpError](err); ok && op.Op == "proxyconnect" && op.Err != nil {
		return &Error{msg: "the connection to the proxy failed: " + op.Err.Error(), err: err}
	}
	return nil
}
