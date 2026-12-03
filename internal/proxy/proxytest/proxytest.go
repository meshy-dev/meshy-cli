// Package proxytest is a forward proxy on loopback for tests. It sends
// every host to one target on this machine, so a request for a host that
// never resolves, such as api.example.invalid, reaches the target only
// through the proxy.
package proxytest

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// Options say how the proxy answers.
type Options struct {
	// Connect is the status a CONNECT is answered with; 0 opens the tunnel.
	Connect int
	// Forward is the status a plain forwarded request is answered with; 0
	// forwards it.
	Forward int
}

// Proxy is a running test proxy.
type Proxy struct {
	// URL is the proxy's URL, http://127.0.0.1:port.
	URL string

	mu        sync.Mutex
	forwarded []string // host of every plain request forwarded
	connects  []string // host:port of every CONNECT, opened or refused
}

// Start runs a proxy that sends every request to target (host:port on
// loopback) until the test ends.
func Start(t testing.TB, target string, o Options) *Proxy {
	t.Helper()
	p := &Proxy{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect {
			p.record(&p.connects, r.Host)
			if o.Connect != 0 {
				w.Header().Set("Proxy-Authenticate", "Basic")
				w.WriteHeader(o.Connect)
				return
			}
			tunnel(w, target)
			return
		}
		p.record(&p.forwarded, r.Host)
		if o.Forward != 0 {
			w.Header().Set("Proxy-Authenticate", "Basic")
			w.WriteHeader(o.Forward)
			return
		}
		forward(w, r, target)
	}))
	t.Cleanup(srv.Close)
	p.URL = srv.URL
	return p
}

func (p *Proxy) record(list *[]string, host string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	*list = append(*list, host)
}

// Forwarded is the host of every plain request the proxy forwarded.
func (p *Proxy) Forwarded() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.forwarded...)
}

// Connects is the host:port of every CONNECT the proxy got.
func (p *Proxy) Connects() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.connects...)
}

// tunnel joins the client's connection to target.
func tunnel(w http.ResponseWriter, target string) {
	up, err := net.Dial("tcp", target)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	client, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		up.Close()
		return
	}
	io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n")
	go func() {
		defer up.Close()
		io.Copy(up, buf)
	}()
	go func() {
		defer client.Close()
		io.Copy(client, up)
	}()
}

// forward sends a plain request on to target and copies its answer back.
func forward(w http.ResponseWriter, r *http.Request, target string) {
	up, err := net.Dial("tcp", target)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer up.Close()
	out := r.Clone(r.Context())
	out.RequestURI = ""
	out.Header.Del("Proxy-Authorization")
	out.Close = true
	if err := out.Write(up); err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	resp, err := http.ReadResponse(bufio.NewReader(up), out)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	for k, vs := range resp.Header {
		w.Header()[k] = vs
	}
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, resp.Body)
}
