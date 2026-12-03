package files

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/output"
	"github.com/meshy-dev/meshy-cli/internal/proxy"
	"github.com/meshy-dev/meshy-cli/internal/version"
)

// Limits of one asset transfer. Neither is an API limit: they stop a
// transfer that would fill the disk or hang.
var (
	// maxAssetBytes caps the size of one file.
	maxAssetBytes int64 = 2 << 30
	// idleTimeout gives up on a transfer that sends no bytes for this long.
	idleTimeout = 60 * time.Second
	// maxRedirects caps the redirects one transfer follows.
	maxRedirects = 5
)

// assetClient is the client that fetches task files. It is not the API's
// client: it carries no API key or token and keeps no cookies, so a file's
// host never sees a Meshy credential. It goes through the proxy getenv
// names (nil: the process's environment), as the API's client does.
func assetClient(getenv func(string) string) *http.Client {
	return &http.Client{
		Transport: proxy.Transport(getenv),
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			// The client names the previous link, signature included, in
			// Referer; the next host has no business seeing it.
			req.Header.Del("Referer")
			if len(via) > maxRedirects {
				return output.Errorf(output.CodeNetwork, "more than %d redirects fetching %s", maxRedirects, redact(via[0].URL))
			}
			if via[len(via)-1].URL.Scheme == "https" && req.URL.Scheme != "https" {
				return output.Errorf(output.CodeValidation, "refusing the redirect from %s to plain http", redact(via[len(via)-1].URL))
			}
			return checkURL(req.URL)
		},
	}
}

// checkURL refuses a file URL the CLI will not fetch: anything but https
// (plain http only to this machine, for local test servers), a URL with a
// user name or password in it, and an address on a private network.
func checkURL(u *url.URL) error {
	if u.Scheme != "https" && u.Scheme != "http" {
		return output.Errorf(output.CodeValidation, "file URL %s is not http(s)", redact(u))
	}
	if u.User != nil {
		return output.Errorf(output.CodeValidation, "file URL %s carries a user name or password; refused", redact(u))
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	loopback := host == "localhost" || (ip != nil && ip.IsLoopback())
	if ip != nil && !loopback && (ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified()) {
		return output.Errorf(output.CodeValidation, "file URL %s points at a private network address; refused", redact(u))
	}
	if u.Scheme == "http" && !loopback {
		return output.Errorf(output.CodeValidation, "file URL %s is plain http; only https is fetched", redact(u))
	}
	return nil
}

// redact is a URL without its query: signed links carry their signature
// there, and it must not reach messages or logs.
func redact(u *url.URL) string {
	return u.Scheme + "://" + u.Host + u.EscapedPath()
}

// fetched is a file transferred to a temporary file beside its target.
type fetched struct {
	tmp         string
	bytes       int64
	sha256      string
	contentType string
}

var errIdle = errors.New("idle")

// fetch transfers rawURL into a temporary file beside target. Any failure
// removes the temporary file.
//
// beforeWrite runs once the response has arrived, before the temporary file
// is created: the wait for the response may be long, and the paths are
// checked again after it.
func fetch(ctx context.Context, client *http.Client, rawURL, target string, beforeWrite func() error) (*fetched, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		// The parse error quotes the link, signature and all.
		return nil, output.Errorf(output.CodeValidation, "the task has a file link that does not parse")
	}
	if err := checkURL(u); err != nil {
		return nil, err
	}
	where := redact(u)

	// Every byte, the response headers included, must come within
	// idleTimeout of the one before.
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	timer := time.AfterFunc(idleTimeout, func() { cancel(errIdle) })
	defer timer.Stop()
	failure := func(err error) error {
		switch {
		case errors.Is(context.Cause(ctx), errIdle):
			return &output.Error{Code: output.CodeNetwork, Message: fmt.Sprintf("fetching %s: nothing arrived for %s", where, idleTimeout), Err: err}
		case ctx.Err() != nil:
			return &output.Error{Code: output.CodeInterrupted, Message: "interrupted while fetching " + where, Err: err}
		}
		if e, ok := errors.AsType[*output.Error](err); ok {
			return e
		}
		return &output.Error{Code: output.CodeNetwork, Message: fmt.Sprintf("fetching %s: %s", where, safeCause(err)), Err: err}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, failure(err)
	}
	req.Header.Set("User-Agent", version.UserAgent())
	req.Header.Set("Accept", "*/*")
	resp, err := client.Do(req)
	if err != nil {
		return nil, failure(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, statusError(where, resp.StatusCode)
	}
	if resp.ContentLength > maxAssetBytes {
		return nil, output.Errorf(output.CodeLocalIO, "%s is %d bytes, more than the CLI saves (%d)", where, resp.ContentLength, maxAssetBytes)
	}

	if err := beforeWrite(); err != nil {
		return nil, err
	}
	f, err := createTemp(target)
	if err != nil {
		return nil, err
	}
	keep := false
	defer func() {
		if !keep {
			f.Close()
			os.Remove(f.Name())
		}
	}()
	h := sha256.New()
	body := &idleReader{r: io.LimitReader(resp.Body, maxAssetBytes+1), timer: timer}
	n, err := io.Copy(io.MultiWriter(f, h), body)
	switch {
	case body.readErr != nil:
		return nil, failure(body.readErr)
	case err != nil:
		return nil, pathError("write", f.Name(), err)
	case n > maxAssetBytes:
		return nil, output.Errorf(output.CodeLocalIO, "%s is more than the %d bytes the CLI saves", where, maxAssetBytes)
	}
	if err := f.Close(); err != nil {
		return nil, pathError("write", f.Name(), err)
	}
	keep = true
	return &fetched{tmp: f.Name(), bytes: n, sha256: hex.EncodeToString(h.Sum(nil)), contentType: resp.Header.Get("Content-Type")}, nil
}

// safeCause says why a request failed without quoting any link: the errors
// net/http returns can hold the URL or a redirect's Location, signature and
// all, so only causes known to carry neither are described.
func safeCause(err error) string {
	var dns *net.DNSError
	var op *net.OpError
	switch pe := proxy.Failure(err); {
	case pe != nil:
		return pe.Error()
	case errors.As(err, &dns):
		return "the host name did not resolve"
	case errors.As(err, &op) && op.Err != nil:
		return op.Op + ": " + op.Err.Error()
	case errors.Is(err, context.DeadlineExceeded):
		return "it timed out"
	case errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF):
		return "the connection closed early"
	}
	return "the request failed"
}

// statusError classifies a file host's error status. A link that is
// refused or gone has most likely expired.
func statusError(where string, status int) *output.Error {
	e := &output.Error{Code: output.CodeNetwork, HTTPStatus: status, Message: fmt.Sprintf("fetching %s: HTTP %d", where, status)}
	switch status {
	case http.StatusNotFound:
		e.Code = output.CodeNotFound
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusGone:
		e.Code = output.CodeValidation
		e.Message += " (the link may have expired: a task's files stay until its expires_at)"
	}
	return e
}

// idleReader pushes the idle deadline back on every read that returns
// bytes, and keeps the read error apart from the write error.
type idleReader struct {
	r       io.Reader
	timer   *time.Timer
	readErr error
}

func (r *idleReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if n > 0 {
		r.timer.Reset(idleTimeout)
	}
	if err != nil && err != io.EOF {
		r.readErr = err
	}
	return n, err
}

// isHTML reports a body that is a web page, which an expired or refused
// link often serves in place of the file.
func isHTML(contentType string, head []byte) bool {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(contentType)), "text/html") {
		return true
	}
	h := strings.ToLower(strings.TrimSpace(string(head)))
	return strings.HasPrefix(h, "<!doctype html") || strings.HasPrefix(h, "<html")
}
