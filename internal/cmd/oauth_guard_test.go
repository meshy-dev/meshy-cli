package cmd

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/auth"
)

// No test of this package may reach a real authorization server: every
// OAuth request goes through a transport that refuses any host but the
// loopback one the fake servers listen on. A device login's polls are not
// spaced out.
func init() {
	configureResolver = func(r *auth.Resolver) {
		// A device login polls without waiting out its interval.
		r.Sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
		r.HTTPClient = &http.Client{
			Transport:     loopbackOnly{http.DefaultTransport},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
}

type loopbackOnly struct{ next http.RoundTripper }

func (l loopbackOnly) RoundTrip(req *http.Request) (*http.Response, error) {
	if ip := net.ParseIP(req.URL.Hostname()); ip == nil || !ip.IsLoopback() {
		return nil, fmt.Errorf("test transport: refusing a request to %s", req.URL.Host)
	}
	return l.next.RoundTrip(req)
}
