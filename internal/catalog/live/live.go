// Package live gives a run the command catalog of the API spec the docs site
// publishes now, so a parameter or operation the API adds reaches the CLI
// without a release.
//
// The spec is fetched over https from the docs site of the run's site
// (MESHY_SPEC_URL replaces it) and cached in the configuration directory
// with its digest and the time it was fetched. Each run builds its catalog
// from the cached spec with the overlay and builder the binary carries
// (build.Runtime), so a spec is read by the code that reads it today. When
// there is no cache, or it is damaged, or it does not build, the run uses
// the catalog the binary embeds; MESHY_CATALOG=embedded asks for that one
// outright.
//
// A run never waits for the docs site to answer except when it asked for a
// command or flag the catalog lacks: then it fetches once, with a short
// timeout, and runs again on the new catalog. Otherwise a cache older than
// TTL is refreshed by a detached child (meshy __refresh-catalog <url>)
// after the run.
//
// The spec decides commands and parameters, never where requests go: its
// servers are not read, only its /v2/ operations become commands, and the
// API base stays the one the CLI chose.
package live

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/meshy-dev/meshy-cli/apiv2/spec"
	"github.com/meshy-dev/meshy-cli/internal/catalog"
	"github.com/meshy-dev/meshy-cli/internal/catalog/build"
	"github.com/meshy-dev/meshy-cli/internal/proxy"
	"github.com/meshy-dev/meshy-cli/internal/version"
)

const (
	// CatalogEnv set to "embedded" pins a run to the catalog the binary
	// embeds; any other value is a usage error the run reports.
	CatalogEnv = "MESHY_CATALOG"
	// URLEnv replaces the spec's URL. It must be https.
	URLEnv = "MESHY_SPEC_URL"
	// RefreshCommand is the argument that runs a background refresh, in a
	// child the CLI starts itself; the spec URL follows it.
	RefreshCommand = "__refresh-catalog"

	// Pinned is CatalogEnv's one value.
	Pinned = "embedded"

	// MaxSize is the largest spec accepted, about thirty times today's: the
	// largest spec.Parse reads.
	MaxSize = spec.MaxSize
	// TTL is how old a cached spec may get before a run refreshes it in the
	// background.
	TTL = 6 * time.Hour
	// RetryAfter is how long after a refresh was tried another is not
	// started in the background, so an offline machine tries a few times a
	// day rather than on every run.
	RetryAfter = 15 * time.Minute
	// SyncAfter is how long after a refresh was tried an unknown command
	// or flag does not fetch again: a typo costs one fetch a minute at most.
	SyncAfter = time.Minute
	// SyncTimeout bounds the fetch a run waits for.
	SyncTimeout = 5 * time.Second
	// BackgroundTimeout bounds the fetch of a background or manual refresh.
	BackgroundTimeout = 30 * time.Second
)

// Default spec URLs, by site.
const (
	GlobalURL = "https://docs.meshy.ai/api/v2/openapi.json"
	CNURL     = "https://docs.meshy.cn/api/v2/openapi.json"
)

// Sources of a run's catalog.
const (
	SourceEmbedded = "embedded"
	SourceRemote   = "remote"
)

// Why a run uses the embedded catalog.
const (
	ReasonPinned  = "pinned"        // MESHY_CATALOG=embedded
	ReasonNoCache = "not_fetched"   // no spec fetched yet
	ReasonBadURL  = "bad_url"       // MESHY_SPEC_URL is not usable
	ReasonDamaged = "cache_damaged" // the cache file does not read or match its digest
	ReasonBuild   = "build_failed"  // the cached spec does not build
)

// Transport is the HTTP transport of a fetch; tests replace it.
var Transport = func(getenv func(string) string) http.RoundTripper { return proxy.Transport(getenv) }

// URL is the spec URL of a run on the global site or, when cn, the China
// site: MESHY_SPEC_URL when set. That must be an https URL with a host and
// no credentials, query or fragment; anything else is an error, never a
// fall-back to the default, since it was set to fetch from somewhere else.
func URL(getenv func(string) string, cn bool) (string, error) {
	raw := strings.TrimSpace(getenv(URLEnv))
	if raw == "" {
		if cn {
			return CNURL, nil
		}
		return GlobalURL, nil
	}
	if u, err := url.Parse(raw); err != nil || !fetchable(u) {
		return "", fmt.Errorf("%s must be an https URL without credentials, a query or a fragment", URLEnv)
	}
	return raw, nil
}

// fetchable reports whether a spec may be fetched from u, or a fetch
// redirected to it: https, a host, and no credentials, query or fragment,
// so the URL can be shown and recorded as it is.
func fetchable(u *url.URL) bool {
	return u.Scheme == "https" && u.Host != "" && u.User == nil && u.RawQuery == "" && !u.ForceQuery &&
		u.Fragment == "" && u.Opaque == ""
}

// shown is u as an error may name it: without credentials, query or
// fragment.
func shown(u *url.URL) string {
	c := *u
	c.User, c.RawQuery, c.ForceQuery, c.Fragment, c.RawFragment = nil, "", false, "", ""
	return c.String()
}

// PinnedTo reads CatalogEnv: true for "embedded", false when unset, an
// error for anything else.
func PinnedTo(getenv func(string) string) (bool, error) {
	switch v := strings.TrimSpace(getenv(CatalogEnv)); v {
	case "":
		return false, nil
	case Pinned:
		return true, nil
	default:
		return false, fmt.Errorf("%s must be %q or unset, got %q", CatalogEnv, Pinned, v)
	}
}

// Info says which catalog a run uses and where it came from.
type Info struct {
	// Source is SourceRemote (a spec fetched from URL) or SourceEmbedded.
	Source string `json:"source"`
	// Reason says why the embedded catalog is used; empty for a remote one.
	Reason string `json:"reason,omitempty"`
	// Detail adds what went wrong to Reason.
	Detail string `json:"detail,omitempty"`
	// URL is the spec's URL; empty when it is not usable.
	URL string `json:"url,omitempty"`
	// Version and SHA256 name the spec: its info.version and the digest of
	// its bytes. For the embedded catalog, those of the spec it was built
	// from.
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
	// FetchedAt is when the spec in use was fetched; zero for the embedded
	// catalog.
	FetchedAt time.Time `json:"fetched_at,omitzero"`
}

// Options are what choosing and refreshing a catalog read.
type Options struct {
	Getenv func(string) string
	// Dir is the configuration directory; the cache lives under it.
	Dir string
	// URL is the spec's URL, from URL. Empty with URLErr set when that
	// failed.
	URL    string
	URLErr error
	// Pinned is CatalogEnv's answer.
	Pinned bool
	// Overlay, Base, Require and Streams are build.RuntimeInputs'.
	Overlay []byte
	Base    *catalog.Catalog
	Require []string
	Streams []string
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

func (o *Options) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

// Result is a run's catalog.
type Result struct {
	Catalog *catalog.Catalog
	Info    Info
	// Report is what the build of a remote catalog left out or assumed;
	// nil for the embedded one.
	Report *build.Report
}

// Load returns the catalog a run uses: the cached spec's, built now, or the
// embedded one (o.Base) with the reason. It reads no network.
func Load(o Options) *Result {
	embedded := func(reason, detail string) *Result {
		return &Result{Catalog: o.Base, Info: Info{Source: SourceEmbedded, Reason: reason, Detail: detail, URL: o.URL,
			Version: o.Base.Spec.Version, SHA256: o.Base.Spec.SHA256}}
	}
	switch {
	case o.Pinned:
		return embedded(ReasonPinned, "")
	case o.URLErr != nil:
		return embedded(ReasonBadURL, o.URLErr.Error())
	case o.Dir == "":
		return embedded(ReasonNoCache, "no configuration directory")
	}
	e, err := readCache(o.Dir, o.URL)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return embedded(ReasonNoCache, "")
	case err != nil:
		return embedded(ReasonDamaged, err.Error())
	}
	cat, report, err := build.Runtime(build.RuntimeInputs{Spec: e.spec, Overlay: o.Overlay, Base: o.Base, Require: o.Require, Streams: o.Streams})
	if err != nil {
		return embedded(ReasonBuild, err.Error())
	}
	return &Result{Catalog: cat, Report: report, Info: Info{Source: SourceRemote, URL: o.URL,
		Version: cat.Spec.Version, SHA256: cat.Spec.SHA256, FetchedAt: e.FetchedAt}}
}

// State is what the cache knows about refreshes of one URL.
type State struct {
	// StartedAt is when a refresh was last started, in the background or
	// not.
	StartedAt time.Time `json:"started_at,omitzero"`
	// CheckedAt is when a refresh last ended, answered or not.
	CheckedAt time.Time `json:"checked_at,omitzero"`
	// Error is why the last refresh failed, or why the last background
	// refresh did not start (MarkNotStarted); empty when it succeeded.
	Error string `json:"error,omitempty"`
}

// ReadState is the refresh state of o.URL; zero when there is none.
func ReadState(o Options) State {
	var s State
	if b, err := readFile(statePath(o.Dir, o.URL)); err == nil {
		_ = json.Unmarshal(b, &s) // a damaged file reads as never tried
	}
	return s
}

// Cached names the cached spec of o.URL, whether or not it builds: its
// version, digest and fetch time, all from one read of the cache file, so
// another run replacing it meanwhile cannot mix two. False when there is no
// cache file or it is damaged.
func Cached(o Options) (Info, bool) {
	e, err := readCache(o.Dir, o.URL)
	if err != nil {
		return Info{}, false
	}
	return Info{Source: SourceRemote, URL: o.URL, Version: e.Version, SHA256: e.SHA256, FetchedAt: e.FetchedAt}, true
}

// Due reports whether a run should start a background refresh: the cache is
// missing or older than TTL (or dated ahead of the clock), and no refresh
// was started or ended in the last RetryAfter.
func Due(o Options) bool {
	if o.Pinned || o.URLErr != nil || o.URL == "" || o.Dir == "" {
		return false
	}
	now := o.now()
	if c, ok := Cached(o); ok && !c.FetchedAt.After(now) && now.Sub(c.FetchedAt) < TTL {
		return false
	}
	st := ReadState(o)
	return !recent(st.StartedAt, now, RetryAfter) && !recent(st.CheckedAt, now, RetryAfter)
}

// MayFetchNow reports whether a run that met an unknown command or flag
// may fetch: no refresh ended in the last SyncAfter. One only started (a
// background refresh still running, perhaps) does not hold it back.
func MayFetchNow(o Options) bool {
	if o.Pinned || o.URLErr != nil || o.URL == "" || o.Dir == "" {
		return false
	}
	return !recent(ReadState(o).CheckedAt, o.now(), SyncAfter)
}

func recent(at, now time.Time, within time.Duration) bool {
	return !at.IsZero() && !at.After(now) && now.Sub(at) < within
}

// MarkStarted records that a refresh starts now, so the runs that follow
// it do not start their own in the background.
func MarkStarted(o Options) error {
	s := ReadState(o)
	s.StartedAt = o.now().UTC()
	return writeState(o, s)
}

// MarkNotStarted records why the background refresh MarkStarted marked did
// not start, as the last refresh's error, so catalog status shows it. The
// mark stays: the runs that follow do not try again for RetryAfter.
func MarkNotStarted(o Options, err error) error {
	s := ReadState(o)
	s.Error = "the background refresh did not start: " + err.Error()
	return writeState(o, s)
}

// Outcome is what a refresh did.
type Outcome struct {
	// Changed says whether the cached spec is now another one.
	Changed bool
	// Before is the cached spec before the refresh (zero without one);
	// After the one cached now.
	Before, After Info
	Catalog       *catalog.Catalog
	Report        *build.Report
}

// Refresh fetches the spec, checks that it builds, and caches it. A spec
// that does not build leaves the cache as it was. When the attempt started
// and ended, and its error, are recorded either way.
func Refresh(ctx context.Context, o Options, timeout time.Duration) (*Outcome, error) {
	if o.URLErr != nil {
		return nil, o.URLErr
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	_ = MarkStarted(o)
	out, err := refresh(ctx, o)
	s := ReadState(o)
	s.CheckedAt = o.now().UTC()
	s.Error = ""
	if err != nil {
		s.Error = err.Error()
	}
	if serr := writeState(o, s); serr != nil && err != nil {
		// catalog status will not show this failure: say so now.
		err = &unrecordedError{err, serr}
	}
	return out, err
}

// unrecordedError is a failed refresh whose failure could not be recorded
// in the state file either. It is the refresh's error otherwise.
type unrecordedError struct{ err, state error }

func (e *unrecordedError) Error() string {
	return e.err.Error() + " (and recording it for meshy catalog status failed: " + e.state.Error() + ")"
}
func (e *unrecordedError) Unwrap() error { return e.err }

func refresh(ctx context.Context, o Options) (*Outcome, error) {
	out := &Outcome{}
	out.Before, _ = Cached(o)
	spec, err := Fetch(ctx, o.Getenv, o.URL)
	if err != nil {
		return nil, err
	}
	cat, report, err := build.Runtime(build.RuntimeInputs{Spec: spec, Overlay: o.Overlay, Base: o.Base, Require: o.Require, Streams: o.Streams})
	if err != nil {
		return nil, &UnusableError{fmt.Errorf("%s: %w", o.URL, err)}
	}
	e := &entry{URL: o.URL, SHA256: cat.Spec.SHA256, Version: cat.Spec.Version, FetchedAt: o.now().UTC(), spec: spec}
	if err := writeCache(o.Dir, e); err != nil {
		return nil, &CacheError{err}
	}
	out.Changed = out.Before.SHA256 != e.SHA256
	out.After = Info{Source: SourceRemote, URL: o.URL, Version: e.Version, SHA256: e.SHA256, FetchedAt: e.FetchedAt}
	out.Catalog, out.Report = cat, report
	return out, nil
}

// Fetch gets the spec at rawURL: an https URL without credentials, a query
// or a fragment (fetchable), as is every redirect, at most five; 200 only;
// at most MaxSize bytes. Each request goes straight to the transport and
// redirects are followed here, not by an http.Client, which parses a
// Location before any check and names it in its error: no error names a
// URL that was not checked, since one that does not parse, or is not
// fetchable, may carry a token.
func Fetch(ctx context.Context, getenv func(string) string, rawURL string) ([]byte, error) {
	u, err := url.Parse(rawURL)
	if err != nil || !fetchable(u) {
		return nil, &UnusableError{errors.New("the spec URL is not an https URL without credentials, a query or a fragment")}
	}
	rt := Transport(getenv)
	ua := version.UserAgent(getenv)
	for redirects := 0; ; redirects++ {
		resp, err := get(ctx, rt, u, ua)
		if err != nil {
			return nil, err
		}
		if !isRedirect(resp.StatusCode) || resp.Header.Get("Location") == "" {
			defer resp.Body.Close()
			return readSpec(resp, u)
		}
		next, lerr := resp.Location()
		resp.Body.Close()
		switch {
		case redirects == 5:
			return nil, fmt.Errorf("%s: more than 5 redirects", u)
		case lerr != nil:
			return nil, &UnusableError{fmt.Errorf("%s: HTTP %d with a Location that is not a URL", u, resp.StatusCode)}
		case !fetchable(next):
			return nil, &UnusableError{fmt.Errorf("%s: redirected to %s, which is not an https URL without credentials, a query or a fragment",
				u, shown(next))}
		}
		u = next
	}
}

// get sends one GET of u, which is fetchable, so an error may name it.
func get(ctx context.Context, rt http.RoundTripper, u *url.URL, userAgent string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	resp, err := rt.RoundTrip(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", u, err)
	}
	return resp, nil
}

func isRedirect(status int) bool {
	switch status {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	}
	return false
}

// readSpec reads a spec's response from u.
func readSpec(resp *http.Response, u *url.URL) ([]byte, error) {
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: HTTP %d", u, resp.StatusCode)
	}
	if resp.ContentLength > MaxSize {
		return nil, &UnusableError{fmt.Errorf("%s: %d bytes, more than the %d a spec may have", u, resp.ContentLength, MaxSize)}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, MaxSize+1))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", u, err)
	}
	if len(b) > MaxSize {
		return nil, &UnusableError{fmt.Errorf("%s: more than the %d bytes a spec may have", u, MaxSize)}
	}
	return b, nil
}

// CacheError is a spec fetched and usable that could not be cached.
type CacheError struct{ Err error }

func (e *CacheError) Error() string { return e.Err.Error() }
func (e *CacheError) Unwrap() error { return e.Err }

// UnusableError is a spec the CLI will not use whatever the network does:
// not over https, too large, or one it cannot build commands from.
type UnusableError struct{ Err error }

func (e *UnusableError) Error() string { return e.Err.Error() }
func (e *UnusableError) Unwrap() error { return e.Err }

// The cache: one file per URL under <config>/catalog, the header line (an
// entry's metadata, JSON) then the spec's bytes as fetched, replaced whole
// so a reader never sees half of one; and a small state file beside it.

const cacheDir = "catalog"

type entry struct {
	URL       string    `json:"url"`
	SHA256    string    `json:"sha256"`
	Version   string    `json:"version"`
	FetchedAt time.Time `json:"fetched_at"`
	spec      []byte
}

var unsafeName = regexp.MustCompile(`[^a-z0-9.-]+`)

// key names the files of a URL: its host, for a person reading the
// directory, and a digest of the whole URL.
func key(rawURL string) string {
	host := "spec"
	if u, err := url.Parse(rawURL); err == nil && u.Host != "" {
		host = unsafeName.ReplaceAllString(strings.ToLower(u.Host), "_")
	}
	h := sha256.Sum256([]byte(rawURL))
	return host + "-" + hex.EncodeToString(h[:6])
}

// CachePath is the cache file of rawURL.
func CachePath(dir, rawURL string) string {
	return filepath.Join(dir, cacheDir, key(rawURL)+".spec")
}

func statePath(dir, rawURL string) string {
	return filepath.Join(dir, cacheDir, key(rawURL)+".state.json")
}

func readCache(dir, rawURL string) (*entry, error) {
	b, err := readFile(CachePath(dir, rawURL))
	if err != nil {
		return nil, err
	}
	head, spec, ok := bytes.Cut(b, []byte("\n"))
	if !ok {
		return nil, errors.New("the cache file has no header")
	}
	var e entry
	if err := json.Unmarshal(head, &e); err != nil {
		return nil, fmt.Errorf("the cache file's header: %w", err)
	}
	if e.URL != rawURL {
		return nil, fmt.Errorf("the cache file holds the spec of %s", e.URL)
	}
	if got := sha256Hex(spec); got != e.SHA256 {
		return nil, fmt.Errorf("the cached spec hashes to %s, not %s", got, e.SHA256)
	}
	e.spec = spec
	return &e, nil
}

func writeCache(dir string, e *entry) error {
	head, err := json.Marshal(e)
	if err != nil {
		return err
	}
	return replace(CachePath(dir, e.URL), slicesConcat(head, []byte("\n"), e.spec))
}

func writeState(o Options, s State) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return replace(statePath(o.Dir, o.URL), b)
}

// retryable says whether a failed read is tried again (busy); tests
// replace it, and osReadFile, which is os.ReadFile.
var (
	retryable  = busy
	osReadFile = os.ReadFile
)

// readFile reads a cache or state file. On Windows a file another run is
// replacing (replace's rename) cannot be opened for a moment, so a read
// refused for that is tried a few times, as replace tries its rename,
// rather than taken for a damaged cache. Any other error is returned at
// once.
func readFile(name string) ([]byte, error) {
	for try := 0; ; try++ {
		b, err := osReadFile(name)
		if err == nil || !retryable(err) || try == 9 {
			return b, err
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// replace writes file whole through a temporary file in its directory. The
// rename is tried a few times: on Windows it fails while another run has
// the file open to read it, which takes a moment.
func replace(file string, b []byte) error {
	dir := filepath.Dir(file)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(file)+".tmp-*")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(b)
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	for try := 0; werr == nil; try++ {
		if werr = os.Rename(tmp.Name(), file); werr == nil || try == 9 {
			break
		}
		werr = nil
		time.Sleep(20 * time.Millisecond)
	}
	if werr != nil {
		os.Remove(tmp.Name())
	}
	return werr
}

func sha256Hex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func slicesConcat(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
