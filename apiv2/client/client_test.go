package client

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type seen struct {
	Method, Path, Query string
	Header              http.Header
	Body                string
}

func server(t *testing.T, h http.HandlerFunc) (*httptest.Server, *[]seen) {
	t.Helper()
	var got []seen
	var mu sync.Mutex
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, seen{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Clone(), string(b)})
		mu.Unlock()
		h(w, r)
	}))
	t.Cleanup(s.Close)
	return s, &got
}

func TestDoSends(t *testing.T) {
	s, got := server(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Request-Id", "req-1")
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `{"id":"t1"}`)
	})
	var agentFor []string
	sends := 0
	// A request body the transport could get again would let it resend a
	// create it had started to write.
	noReplay := roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Body != nil && r.GetBody != nil {
			t.Errorf("%s %s reaches the transport with GetBody set", r.Method, r.URL.Path)
		}
		return http.DefaultTransport.RoundTrip(r)
	})
	c := &Client{
		Transport: noReplay,
		BaseURL:   s.URL + "/openapi/v2/",
		UserAgent: func(u string) string { agentFor = append(agentFor, u); return "meshy-test/1" },
		OnSend:    func() { sends++ },
	}
	call := Call{
		Method: "POST",
		Path:   "/v2/text-to-3d",
		Query:  url.Values{"b": {"2"}, "a": {"1 x"}},
		Header: http.Header{"X-Meshy-Locale": {"en"}, "Authorization": {"Bearer not-this"}},
		Body:   []byte(`{"prompt":"a chair"}`),
	}
	resp, err := c.Do(t.Context(), "msy_token", call)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Status != 201 || resp.Header.Get("X-Request-Id") != "req-1" || string(resp.Body) != `{"id":"t1"}` {
		t.Fatalf("response %d %v %s", resp.Status, resp.Header, resp.Body)
	}
	if len(*got) != 1 || sends != 1 {
		t.Fatalf("%d requests, %d OnSend calls", len(*got), sends)
	}
	r := (*got)[0]
	if r.Method != "POST" || r.Path != "/openapi/v2/text-to-3d" || r.Query != "a=1+x&b=2" || r.Body != `{"prompt":"a chair"}` {
		t.Fatalf("request %+v", r)
	}
	for k, want := range map[string]string{
		"Authorization":  "Bearer msy_token",
		"User-Agent":     "meshy-test/1",
		"Accept":         "application/json",
		"Content-Type":   "application/json",
		"X-Meshy-Locale": "en",
	} {
		if v := r.Header.Values(k); len(v) != 1 || v[0] != want {
			t.Errorf("%s: %q, want %q", k, v, want)
		}
	}
	if want := s.URL + "/openapi/v2/text-to-3d?a=1+x&b=2"; len(agentFor) != 1 || agentFor[0] != want {
		t.Errorf("UserAgent asked for %q, want %q", agentFor, want)
	}

	// No body: no Content-Type, and Go's User-Agent when none is set.
	c = &Client{Transport: http.DefaultTransport, BaseURL: s.URL}
	if _, err := c.Do(t.Context(), "k", Call{Method: "GET", Path: "/v2/balance"}); err != nil {
		t.Fatal(err)
	}
	r = (*got)[1]
	if r.Path != "/balance" || r.Header.Get("Content-Type") != "" || r.Body != "" || !strings.HasPrefix(r.Header.Get("User-Agent"), "Go-http-client/") {
		t.Fatalf("request %+v", r)
	}
}

func TestURL(t *testing.T) {
	c := &Client{BaseURL: "https://api.example.com/openapi/v2"}
	if u, err := c.URL(Call{Path: "/v2/tasks/a%2Fb"}); err != nil || u != "https://api.example.com/openapi/v2/tasks/a%2Fb" {
		t.Fatalf("%q, %v", u, err)
	}
	sends := 0
	c.OnSend = func() { sends++ }
	_, err := c.Do(t.Context(), "k", Call{Method: "GET", Path: "/v1/tasks"})
	if err == nil || err.Error() != `API path "/v1/tasks" does not start with /v2/` || sends != 0 {
		t.Fatalf("err %v, %d sends", err, sends)
	}
	c.Resolve = func(call Call) (string, error) { return "https://other.example.com" + call.Path, nil }
	if u, err := c.URL(Call{Path: "/v1/tasks"}); err != nil || u != "https://other.example.com/v1/tasks" {
		t.Fatalf("%q, %v", u, err)
	}
}

func TestDoAnswersRedirects(t *testing.T) {
	var followed bool
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed = true }))
	defer other.Close()
	s, _ := server(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/steal", http.StatusFound)
	})
	resp, err := (&Client{Transport: http.DefaultTransport, BaseURL: s.URL}).Do(t.Context(), "k", Call{Method: "GET", Path: "/v2/balance"})
	if err != nil || resp.Status != 302 || followed {
		t.Fatalf("resp %+v, err %v, followed %v", resp, err, followed)
	}
}

func TestDoBodyLimit(t *testing.T) {
	var status int
	var body string
	s, _ := server(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		io.WriteString(w, body)
	})
	c := &Client{Transport: http.DefaultTransport, BaseURL: s.URL, MaxBodyBytes: 10}
	call := Call{Method: "GET", Path: "/v2/x"}

	status, body = 200, "0123456789"
	if resp, err := c.Do(t.Context(), "k", call); err != nil || string(resp.Body) != body {
		t.Fatalf("10 bytes: %v, %v", resp, err)
	}
	status, body = 200, "0123456789A"
	_, err := c.Do(t.Context(), "k", call)
	var se *SendError
	if !errors.As(err, &se) || !se.Sent || err.Error() != "the 200 response body exceeds 10 bytes" {
		t.Fatalf("11 bytes: %v", err)
	}
	// A refusal stands, its body cut at the limit.
	status = 429
	if resp, err := c.Do(t.Context(), "k", call); err != nil || resp.Status != 429 || string(resp.Body) != "0123456789" {
		t.Fatalf("429: %+v, %v", resp, err)
	}

	if DefaultMaxBodyBytes != 16777216 {
		t.Fatalf("DefaultMaxBodyBytes = %d", DefaultMaxBodyBytes)
	}
	c.MaxBodyBytes = 0
	status, body = 200, strings.Repeat("x", 16777217)
	if _, err := c.Do(t.Context(), "k", call); err == nil || err.Error() != "the 200 response body exceeds 16777216 bytes" {
		t.Fatalf("default limit: %v", err)
	}
}

// hijack answers with a status line that promises 100 bytes, sends 5 and
// closes the connection; status 0 closes it before any answer.
func hijack(t *testing.T, status int) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body)
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		if status != 0 {
			fmt.Fprintf(buf, "HTTP/1.1 %d %s\r\nContent-Length: 100\r\nRetry-After: 7\r\n\r\nhello", status, http.StatusText(status))
			buf.Flush()
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func TestDoBrokenResponse(t *testing.T) {
	call := Call{Method: "POST", Path: "/v2/x", Body: []byte(`{}`)}

	_, err := (&Client{Transport: http.DefaultTransport, BaseURL: hijack(t, 200).URL}).Do(t.Context(), "k", call)
	var se *SendError
	if !errors.As(err, &se) || !se.Sent || err.Error() != "reading the 200 response: the connection closed before a response arrived: unexpected EOF" {
		t.Fatalf("200 cut short: %v", err)
	}
	resp, err := (&Client{Transport: http.DefaultTransport, BaseURL: hijack(t, 503).URL}).Do(t.Context(), "k", call)
	if err != nil || resp.Status != 503 || string(resp.Body) != "hello" || resp.Header.Get("Retry-After") != "7" {
		t.Fatalf("503 cut short: %+v, %v", resp, err)
	}
	_, err = (&Client{Transport: http.DefaultTransport, BaseURL: hijack(t, 0).URL}).Do(t.Context(), "k", call)
	if !errors.As(err, &se) || !se.Sent || !errors.Is(err, io.EOF) || !strings.HasPrefix(err.Error(), "the connection closed before a response arrived") {
		t.Fatalf("no answer: %#v", err)
	}

	described := 0
	c := &Client{Transport: http.DefaultTransport, BaseURL: hijack(t, 0).URL, DescribeError: func(err error) error { described++; return fmt.Errorf("mine: %w", err) }}
	if _, err = c.Do(t.Context(), "k", call); described != 1 || !strings.HasPrefix(err.Error(), "mine: ") {
		t.Fatalf("DescribeError: %v (%d calls)", err, described)
	}
}

func TestDoNotSent(t *testing.T) {
	create := Call{Method: "POST", Path: "/v2/x", Body: []byte(`{}`)}
	sent := func(c *Client) (bool, error) {
		t.Helper()
		_, err := c.Do(t.Context(), "k", create)
		se, ok := errors.AsType[*SendError](err)
		if !ok {
			t.Fatalf("err %#v", err)
		}
		return se.Sent, err
	}

	// Nothing listens: an *http.Transport says it wrote nothing.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := "http://" + ln.Addr().String()
	ln.Close()
	if s, err := sent(&Client{BaseURL: closed, Transport: http.DefaultTransport}); s {
		t.Fatalf("refused dial: sent (%v)", err)
	}
	// A handler in the same process that took the request and then failed
	// on a request of its own, made with the same context: the hooks that
	// request fires say nothing of this one, which was handled.
	nested := 0
	handler := roundTrip(func(r *http.Request) (*http.Response, error) {
		io.ReadAll(r.Body)
		nested++
		down, _ := http.NewRequestWithContext(r.Context(), "GET", closed, nil)
		if _, err := http.DefaultTransport.RoundTrip(down); err == nil {
			t.Error("the downstream dial succeeded")
		}
		return nil, errors.New("handler failed")
	})
	s, err := sent(&Client{BaseURL: "http://api.invalid", Transport: handler})
	if !s || nested != 1 {
		t.Fatalf("nested request: sent %v after %d", s, nested)
	}
	if out := ClassifyCreate(nil, err); out.Outcome != Unknown {
		t.Fatalf("nested request: %+v", out)
	}
	// Any other transport may have handed the request on: it counts as
	// sent, and a create it lost the answer to is unknown.
	handled := 0
	silent := roundTrip(func(r *http.Request) (*http.Response, error) {
		io.ReadAll(r.Body)
		handled++
		return nil, errors.New("response lost")
	})
	s, err = sent(&Client{BaseURL: "http://api.invalid", Transport: silent})
	if !s || handled != 1 {
		t.Fatalf("silent transport: sent %v after %d", s, handled)
	}
	if out := ClassifyCreate(nil, err); out.Outcome != Unknown {
		t.Fatalf("silent transport: %+v", out)
	}
}

// Goroutines may share a Client from its first request on.
func TestDoConcurrentFirstUse(t *testing.T) {
	s, _ := server(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") })
	c := &Client{Transport: http.DefaultTransport, BaseURL: s.URL}
	errs := make(chan error, 8)
	for range 8 {
		go func() {
			_, err := c.Do(t.Context(), "k", Call{Method: "GET", Path: "/v2/x"})
			errs <- err
		}()
	}
	for range 8 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
}

func TestDoWithoutTransport(t *testing.T) {
	s, got := server(t, func(http.ResponseWriter, *http.Request) {})
	_, err := (&Client{BaseURL: s.URL}).Do(t.Context(), "k", Call{Method: "GET", Path: "/v2/x"})
	var se *SendError
	if !errors.As(err, &se) || se.Sent || err.Error() != "the client has no Transport" || len(*got) != 0 {
		t.Fatalf("err %v, %d requests", err, len(*got))
	}
}

func TestDoTimeout(t *testing.T) {
	release := make(chan struct{})
	s, _ := server(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	})
	defer close(release)
	// Whether the request was written by then depends on how fast the
	// connection is; TestDoBrokenResponse covers Sent.
	_, err := (&Client{Transport: http.DefaultTransport, BaseURL: s.URL, Timeout: 50 * time.Millisecond}).Do(t.Context(), "k", Call{Method: "GET", Path: "/v2/x"})
	var se *SendError
	if !errors.As(err, &se) || !strings.HasPrefix(err.Error(), "no response within 50ms: ") {
		t.Fatalf("err %v", err)
	}
}

func TestDoContextEnded(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	s, got := server(t, func(http.ResponseWriter, *http.Request) {})
	_, err := (&Client{Transport: http.DefaultTransport, BaseURL: s.URL}).Do(ctx, "k", Call{Method: "GET", Path: "/v2/x"})
	var se *SendError
	if !errors.As(err, &se) || se.Sent || !errors.Is(err, context.Canceled) || len(*got) != 0 {
		t.Fatalf("cancelled before: %v", err)
	}

	// Ended while the body arrives: an interruption even on a 2xx.
	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	body := roundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(readFunc(func([]byte) (int, error) {
			cancel()
			return 0, errors.New("stream reset")
		}))}, nil
	})
	_, err = (&Client{BaseURL: "http://api.invalid", Transport: body}).Do(ctx, "k", Call{Method: "GET", Path: "/v2/x"})
	if !errors.As(err, &se) || !se.Sent || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled during the body: %v", err)
	}
}

type readFunc func([]byte) (int, error)

func (f readFunc) Read(p []byte) (int, error) { return f(p) }

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

var _ net.Error = timeoutErr{}

func TestDescribe(t *testing.T) {
	wrap := func(err error) error { return &url.Error{Op: "Get", URL: "https://secret.example.com/x", Err: err} }
	for _, tc := range []struct {
		err     error
		timeout time.Duration
		want    string
	}{
		{wrap(context.DeadlineExceeded), 2 * time.Second, "no response within 2s: context deadline exceeded"},
		{wrap(context.DeadlineExceeded), 0, "no response in time: context deadline exceeded"},
		{wrap(timeoutErr{}), 0, "no response in time: i/o timeout"},
		{wrap(io.EOF), 0, "the connection closed before a response arrived: EOF"},
		{wrap(io.ErrUnexpectedEOF), 0, "the connection closed before a response arrived: unexpected EOF"},
		{wrap(os.ErrPermission), 0, "permission denied"},
		{errors.New("plain"), 0, "plain"},
	} {
		if got := Describe(tc.err, tc.timeout).Error(); got != tc.want {
			t.Errorf("Describe(%v, %s) = %q, want %q", tc.err, tc.timeout, got, tc.want)
		}
	}
}

func respond(status int, header ...string) *Response {
	h := http.Header{}
	for i := 0; i+1 < len(header); i += 2 {
		h.Set(header[i], header[i+1])
	}
	return &Response{Status: status, Header: h}
}

type result struct {
	resp *Response
	err  error
}

// run is what replay saw.
type run struct {
	resp    *Response
	err     error
	sends   int
	retries []Attempt
	waits   []time.Duration
}

// replay sends the results in order and records the tries and the waits.
func replay(ctx context.Context, results ...result) run {
	var r run
	r.resp, r.err = Retry(ctx, func() (*Response, error) {
		next := results[r.sends]
		r.sends++
		return next.resp, next.err
	}, RetryOptions{
		OnRetry: func(a Attempt) { r.retries = append(r.retries, a) },
		Sleep:   func(_ context.Context, d time.Duration) error { r.waits = append(r.waits, d); return nil },
	})
	return r
}

func TestRetry(t *testing.T) {
	ctx := t.Context()
	r := replay(ctx, result{resp: respond(503)}, result{resp: respond(429, "Retry-After", "2")}, result{resp: respond(200)})
	if r.err != nil || r.resp.Status != 200 || r.sends != 3 {
		t.Fatalf("got %v %v after %d sends", r.resp, r.err, r.sends)
	}
	if len(r.retries) != 2 || r.retries[0].N != 1 || r.retries[0].Response.Status != 503 || r.retries[0].Wait != time.Second ||
		r.retries[1].N != 2 || r.retries[1].Wait != 2*time.Second || fmt.Sprint(r.waits) != "[1s 2s]" {
		t.Fatalf("retries %+v, waits %v", r.retries, r.waits)
	}

	// Three tries at most; the last answer comes back.
	r = replay(ctx, result{resp: respond(500)}, result{resp: respond(502)}, result{resp: respond(504)})
	if r.resp.Status != 504 || r.sends != 3 || len(r.retries) != 2 || MaxAttempts != 3 {
		t.Fatalf("got %d after %d sends", r.resp.Status, r.sends)
	}

	sendErr := &SendError{Sent: true, Err: io.EOF}
	for _, tc := range []struct {
		name  string
		first result
		sends int
	}{
		{"a 4xx", result{resp: respond(404)}, 1},
		{"a 3xx", result{resp: respond(302)}, 1},
		{"Retry-After past 30s", result{resp: respond(503, "Retry-After", "31")}, 1},
		{"Retry-After of 30s", result{resp: respond(503, "Retry-After", "30")}, 2},
		{"no response", result{err: sendErr}, 2},
		{"an error that is not a send", result{err: errors.New("bad URL")}, 1},
		{"a cancelled send", result{err: &SendError{Err: context.Canceled}}, 1},
	} {
		if r := replay(ctx, tc.first, result{resp: respond(200)}); r.sends != tc.sends {
			t.Errorf("%s: %d sends, want %d", tc.name, r.sends, tc.sends)
		}
	}
	r = replay(ctx, result{err: sendErr}, result{resp: respond(200)})
	if r.err != nil || len(r.retries) != 1 || r.retries[0].Err != sendErr || r.retries[0].Response != nil || r.retries[0].Wait != time.Second {
		t.Fatalf("retries %+v", r.retries)
	}

	// A wait that ends early ends the retries with its error.
	stop := errors.New("stopped")
	n := 0
	resp, err := Retry(ctx, func() (*Response, error) { n++; return respond(503), nil }, RetryOptions{
		Sleep: func(context.Context, time.Duration) error { return stop },
	})
	if resp != nil || err != stop || n != 1 {
		t.Fatalf("sleep error: %v %v after %d sends", resp, err, n)
	}
	// The default wait ends with the context.
	done, cancel := context.WithCancel(ctx)
	cancel()
	n = 0
	if _, err = Retry(done, func() (*Response, error) { n++; return respond(503), nil }, RetryOptions{}); !errors.Is(err, context.Canceled) || n != 1 {
		t.Fatalf("ended context: %v after %d sends", err, n)
	}
}

func TestRetryAfter(t *testing.T) {
	for _, tc := range []struct {
		v    string
		want time.Duration
		ok   bool
	}{
		{"5", 5 * time.Second, true},
		{" 0 ", 0, true},
		{"", 0, false},
		{"-1", 0, false},
		{"1.5", 0, false},
		{"soon", 0, false},
		{"Wed, 21 Oct 2015 07:28:00 GMT", 0, true},
	} {
		d, ok := RetryAfter(http.Header{"Retry-After": {tc.v}})
		if d != tc.want || ok != tc.ok {
			t.Errorf("RetryAfter(%q) = %s, %v; want %s, %v", tc.v, d, ok, tc.want, tc.ok)
		}
	}
	if d, ok := RetryAfter(http.Header{"Retry-After": {"Fri, 01 Jan 2999 00:00:00 GMT"}}); !ok || d < 24*time.Hour {
		t.Errorf("a date to come: %s, %v", d, ok)
	}
}

func TestParseError(t *testing.T) {
	doc := "https://docs.example.com/errors/x"
	for _, tc := range []struct {
		name   string
		resp   *Response
		v2     bool
		fields [3]string // type, code, message
		doc    *string
		text   string
	}{
		{"v2 body", &Response{Status: 402, Body: []byte(`{"type":"billing","code":"insufficient_credits","message":"Not enough credits.","doc_url":"` + doc + `"}`)},
			true, [3]string{"billing", "insufficient_credits", "Not enough credits."}, &doc, "HTTP 402 insufficient_credits: Not enough credits."},
		{"null doc_url", &Response{Status: 400, Body: []byte(`{"type":"invalid_request","code":"bad","message":"m","doc_url":null}`)},
			true, [3]string{"invalid_request", "bad", "m"}, nil, "HTTP 400 bad: m"},
		{"message alone", &Response{Status: 401, Body: []byte(`{"message":"Invalid API key."}`)},
			false, [3]string{"", "", "Invalid API key."}, nil, "HTTP 401: Invalid API key."},
		{"type without code", &Response{Status: 400, Body: []byte(`{"type":"t","message":"m"}`)},
			false, [3]string{"t", "", "m"}, nil, "HTTP 400: m"},
		{"a field of the wrong type", &Response{Status: 400, Body: []byte(`{"message":"m","type":"t","code":5}`)},
			false, [3]string{"t", "", "m"}, nil, "HTTP 400: m"},
		{"not JSON", &Response{Status: 502, Body: []byte(`<html>bad gateway</html>`)},
			false, [3]string{}, nil, "HTTP 502: Bad Gateway"},
	} {
		e := ParseError(tc.resp)
		if e.V2() != tc.v2 || [3]string{e.Type, e.Code, e.Message} != tc.fields || e.Error() != tc.text || !bytes.Equal(e.Body, tc.resp.Body) || e.Status != tc.resp.Status {
			t.Errorf("%s: %+v, %q", tc.name, e, e.Error())
		}
		if (e.DocURL == nil) != (tc.doc == nil) || (e.DocURL != nil && *e.DocURL != *tc.doc) {
			t.Errorf("%s: doc_url %v", tc.name, e.DocURL)
		}
		if e.HasRetryAfter {
			t.Errorf("%s: a Retry-After that was not sent", tc.name)
		}
	}
	// The permissions a 403 names; a list of another shape is left out and
	// the body stays a v2 error body.
	for list, want := range map[string][]string{
		`["task:task:create","task:task:read"]`: {"task:task:create", "task:task:read"},
		`"task:task:create"`:                    nil,
		`[1]`:                                   nil,
		`null`:                                  nil,
	} {
		e := ParseError(&Response{Status: 403, Body: []byte(`{"type":"permission_denied","code":"scope_not_granted","message":"m","required_scopes":` + list + `}`)})
		if !slices.Equal(e.RequiredScopes, want) || !e.V2() || e.Code != "scope_not_granted" {
			t.Errorf("required_scopes %s: %+v, want %q", list, e, want)
		}
	}
	e := ParseError(&Response{Status: 429, Header: http.Header{"Retry-After": {"12"}}, Body: []byte(`{}`)})
	if !e.HasRetryAfter || e.RetryAfter != 12*time.Second {
		t.Fatalf("Retry-After: %+v", e)
	}
}

func TestClassifyCreate(t *testing.T) {
	sent := &SendError{Sent: true, Err: io.EOF}
	unsent := &SendError{Err: errors.New("connection refused")}
	withID := func(status int, body string) *Response {
		return &Response{Status: status, Header: http.Header{"X-Request-Id": {"req-9"}}, Body: []byte(body)}
	}
	for _, tc := range []struct {
		name    string
		resp    *Response
		err     error
		want    Outcome
		task    string
		reason  string
		request string
		hasErr  bool
	}{
		{"not written", nil, unsent, NotSent, "", "", "", true},
		{"not written, wrapped", nil, fmt.Errorf("create: %w", unsent), NotSent, "", "", "", true},
		{"no response once written", nil, sent, Unknown, "", "EOF", "", true},
		{"an error that is not a send", nil, errors.New("odd"), Unknown, "", "odd", "", true},
		{"400", withID(400, `{}`), nil, Rejected, "", "", "req-9", false},
		{"404", withID(404, ``), nil, Rejected, "", "", "req-9", false},
		{"429", withID(429, ``), nil, Rejected, "", "", "req-9", false},
		{"408", withID(408, ``), nil, Unknown, "", "HTTP 408", "req-9", false},
		{"498", withID(498, ``), nil, Rejected, "", "", "req-9", false},
		{"499", withID(499, ``), nil, Unknown, "", "HTTP 499", "req-9", false},
		{"302", withID(302, ``), nil, Unknown, "", "HTTP 302", "req-9", false},
		{"500", withID(500, `{"id":"t"}`), nil, Unknown, "", "HTTP 500", "req-9", false},
		{"id", withID(200, `{"id":" t1 ","result":"t0"}`), nil, Created, "t1", "", "req-9", false},
		{"result alone", withID(202, `{"result":"t2"}`), nil, Created, "t2", "", "req-9", false},
		{"no id", withID(200, ` {} `), nil, Unknown, "", "the 200 response holds no task id: {}", "req-9", false},
		{"blank id", withID(201, `{"id":"  "}`), nil, Unknown, "", `the 201 response holds no task id: {"id":"  "}`, "req-9", false},
		{"not JSON", withID(200, `ok`), nil, Unknown, "", "the 200 response holds no task id: ok", "req-9", true},
	} {
		got := ClassifyCreate(tc.resp, tc.err)
		if got.Outcome != tc.want || got.TaskID != tc.task || got.Reason != tc.reason || got.RequestID != tc.request || (got.Err != nil) != tc.hasErr {
			t.Errorf("%s: %+v", tc.name, got)
		}
		if tc.err != nil && got.Err != tc.err {
			t.Errorf("%s: Err %v, want the send's", tc.name, got.Err)
		}
	}

	long := strings.Repeat("é", 150) // 300 bytes
	got := ClassifyCreate(withID(200, long), nil)
	if want := "the 200 response holds no task id: " + strings.Repeat("é", 100) + "…"; got.Reason != want {
		t.Fatalf("long body: %q", got.Reason)
	}
	odd := "a" + strings.Repeat("é", 150) // 301 bytes: the cut falls inside a rune
	got = ClassifyCreate(withID(200, odd), nil)
	if want := "the 200 response holds no task id: a" + strings.Repeat("é", 99) + "…"; got.Reason != want {
		t.Fatalf("cut inside a rune: %q", got.Reason)
	}
}
