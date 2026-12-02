// Package viewer is the local model viewer behind meshy view, ported from
// meshy-cli 0.8.8.
//
// One read-only HTTP server on 127.0.0.1 shows one model: / is the viewer
// page, /model.glb (or /model.gltf) the file, /env.hdr the lighting
// environment shipped in the binary, and for a .gltf the files in its
// directory that its buffers and images name. Nothing else on disk is
// reachable, and the model never leaves the machine.
//
// The page is a few lines of three.js (pinned, SRI-checked, from jsDelivr)
// with a neutral studio look: Neutral tone mapping, a studio environment, a
// key light and fills, a soft ground shadow and a dark radial backdrop.
package viewer

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/meshy-dev/meshy-cli/assets"
	"github.com/meshy-dev/meshy-cli/internal/files"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

// IdleTimeout is how long the server runs without a request.
const IdleTimeout = 30 * time.Minute

// The media types of the model and of what a .gltf may reference beside it.
var (
	modelTypes = map[string]string{".glb": "model/gltf-binary", ".gltf": "model/gltf+json"}
	sideTypes  = map[string]string{
		".bin":  "application/octet-stream",
		".png":  "image/png",
		".jpg":  "image/jpeg",
		".jpeg": "image/jpeg",
		".webp": "image/webp",
		".ktx2": "image/ktx2",
	}
)

// Model is the file a viewer shows.
type Model struct {
	// Path is the model's real path: absolute, with symbolic links
	// resolved.
	Path string
	// Ext is ".glb" or ".gltf".
	Ext   string
	Bytes int64
}

// Resolve checks the model the caller named: an existing .glb (with the
// binary glTF magic) or .gltf file, judged by its real path, so a link
// named car.glb to some other file is refused.
func Resolve(input string) (*Model, error) {
	abs, err := files.Abs(input)
	if err == nil {
		abs, err = filepath.EvalSymlinks(abs)
	}
	if err != nil {
		return nil, output.Errorf(output.CodeUsage, "model not found: %s", input)
	}
	fi, err := os.Stat(abs)
	if err != nil || !fi.Mode().IsRegular() {
		return nil, output.Errorf(output.CodeUsage, "not a file: %s", input)
	}
	ext := strings.ToLower(filepath.Ext(abs))
	if ext != ".glb" && ext != ".gltf" {
		got := filepath.Ext(abs)
		if got == "" {
			got = filepath.Base(abs)
		}
		return nil, output.Errorf(output.CodeUsage, "meshy view shows .glb and .gltf models (got '%s'); convert other formats first", got)
	}
	if ext == ".glb" {
		var head [4]byte
		f, err := os.Open(abs)
		if err == nil {
			_, _ = io.ReadFull(f, head[:])
			f.Close()
		}
		if string(head[:]) != "glTF" {
			return nil, output.Errorf(output.CodeUsage, "%s is not a binary glTF file", filepath.Base(abs))
		}
	}
	return &Model{Path: abs, Ext: ext, Bytes: fi.Size()}, nil
}

// Server serves one model until it has been idle for IdleTimeout or is
// closed.
type Server struct {
	// URL is the page's address, http://127.0.0.1:<port>/.
	URL string

	srv  *http.Server
	done chan struct{}
	once sync.Once
	// mu guards timer, which the idle timeout may read (in Close) before
	// Start has stored it.
	mu    sync.Mutex
	timer *time.Timer
}

// Start serves m on a free port of 127.0.0.1.
func Start(m *Model, idle time.Duration) (*Server, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, output.Errorf(output.CodeUsage, "cannot start the viewer server: %v", err)
	}
	port := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	s := &Server{URL: "http://127.0.0.1:" + port + "/", done: make(chan struct{})}
	h := &handler{model: m, dir: filepath.Dir(m.Path), page: Page(m), hosts: [2]string{"127.0.0.1:" + port, "localhost:" + port}}
	h.refs = gltfRefs(m, h.dir)
	s.srv = &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s.timer.Reset(idle)
			h.ServeHTTP(w, r)
		}),
		ReadHeaderTimeout: 30 * time.Second,
	}
	s.mu.Lock()
	s.timer = time.AfterFunc(idle, s.Close)
	s.mu.Unlock()
	go func() {
		_ = s.srv.Serve(ln)
		s.Close()
	}()
	return s, nil
}

// Done is closed once the server has stopped.
func (s *Server) Done() <-chan struct{} { return s.done }

// Close stops the server at once, dropping open connections.
func (s *Server) Close() {
	s.once.Do(func() {
		s.mu.Lock()
		s.timer.Stop()
		s.mu.Unlock()
		_ = s.srv.Close()
		close(s.done)
	})
}

type handler struct {
	model *Model
	dir   string
	page  string
	hosts [2]string
	// refs are the files a .gltf's buffers and images name, read when the
	// server starts.
	refs []string
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	// The Host check keeps a web page in the browser from reaching the
	// server under another name (DNS rebinding).
	if r.Host != h.hosts[0] && r.Host != h.hosts[1] {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	path, ok := requestPath(r)
	if !ok {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if path == "/" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Length", strconv.Itoa(len(h.page)))
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, h.page)
		}
		return
	}
	if path == "/env.hdr" {
		w.Header().Set("Content-Type", "image/vnd.radiance")
		w.Header().Set("Content-Length", strconv.Itoa(len(assets.ViewerEnv)))
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write(assets.ViewerEnv)
		}
		return
	}
	file, typ := h.lookup(path)
	if file == "" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	f, err := os.Open(file)
	if err != nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || (file != h.model.Path && !h.referenced(fi)) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", typ)
	w.Header().Set("Content-Length", strconv.FormatInt(fi.Size(), 10))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = io.Copy(w, f)
	}
}

// lookup maps a request path to the file it may serve and its type, or "".
// Besides the model, only a .gltf's neighbours of the listed types qualify,
// and only when their real path is inside the model's directory; the file
// opened must then be one the model references.
func (h *handler) lookup(path string) (file, typ string) {
	if path == "/model"+h.model.Ext {
		return h.model.Path, modelTypes[h.model.Ext]
	}
	if h.model.Ext != ".gltf" {
		return "", ""
	}
	typ = sideTypes[strings.ToLower(filepath.Ext(path))]
	if typ == "" {
		return "", ""
	}
	real, err := filepath.EvalSymlinks(filepath.Join(h.dir, filepath.FromSlash("."+path)))
	if err != nil || !strings.HasPrefix(real, h.dir+string(filepath.Separator)) {
		return "", ""
	}
	return real, typ
}

// referenced reports whether fi is, on disk now, one of the files the
// model's buffers and images name: however the request spelled it, and
// after an editor has replaced the file.
func (h *handler) referenced(fi fs.FileInfo) bool {
	for _, ref := range h.refs {
		if rfi, err := os.Stat(ref); err == nil && os.SameFile(fi, rfi) {
			return true
		}
	}
	return false
}

// uriScheme matches a URI that names its scheme (data:, https:…).
var uriScheme = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)

// gltfRefs lists the files in dir that a .gltf's buffers and images name by
// a relative URI, resolved as the page's requests for them are: against
// /model.gltf, then as requestPath reads the request.
func gltfRefs(m *Model, dir string) []string {
	if m.Ext != ".gltf" {
		return nil
	}
	b, err := os.ReadFile(m.Path)
	if err != nil {
		return nil
	}
	var doc struct {
		Buffers []struct{ URI string } `json:"buffers"`
		Images  []struct{ URI string } `json:"images"`
	}
	if json.Unmarshal(b, &doc) != nil {
		return nil
	}
	var refs []string
	for _, list := range [][]struct{ URI string }{doc.Buffers, doc.Images} {
		for _, item := range list {
			uri := strings.ReplaceAll(item.URI, `\`, "/")
			if uri == "" || strings.HasPrefix(uri, "//") || uriScheme.MatchString(uri) {
				continue
			}
			if p, ok := normalizePath("/" + strings.TrimPrefix(uri, "/")); ok {
				refs = append(refs, filepath.Join(dir, filepath.FromSlash("."+p)))
			}
		}
	}
	return refs
}

// requestPath is the request's path as the browser's URL parser and
// decodeURIComponent read it, the way 0.8.8 matched routes: "\" separates
// segments like "/", "." and ".." segments (also spelled with %2e) are
// resolved, and percent escapes are decoded afterwards, so an escaped
// "%2F" or "%5C" stays inside its segment until the file system sees it. A
// decoded path that is not UTF-8 is a bad request.
func requestPath(r *http.Request) (string, bool) {
	raw := r.RequestURI
	if !strings.HasPrefix(raw, "/") {
		// An absolute-form request target (http://host:port/path), whose
		// path may be empty.
		raw = "/" + strings.TrimPrefix(r.URL.EscapedPath(), "/")
	}
	return normalizePath(raw)
}

// normalizePath is requestPath for a raw path that starts with "/".
func normalizePath(raw string) (string, bool) {
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		raw = raw[:i]
	}
	var out []string
	segments := splitSegments(raw[1:])
	for i, seg := range segments {
		last := i == len(segments)-1
		switch strings.ToLower(seg) {
		case ".", "%2e":
			if last {
				out = append(out, "")
			}
		case "..", ".%2e", "%2e.", "%2e%2e":
			if len(out) > 0 {
				out = out[:len(out)-1]
			}
			if last {
				out = append(out, "")
			}
		default:
			out = append(out, seg)
		}
	}
	decoded, err := unescape("/" + strings.Join(out, "/"))
	if err != nil || !utf8.ValidString(decoded) {
		return "", false
	}
	return decoded, true
}

// splitSegments splits a path at "/" and "\", keeping empty segments.
func splitSegments(p string) []string {
	var segs []string
	start := 0
	for i := 0; i < len(p); i++ {
		if p[i] == '/' || p[i] == '\\' {
			segs = append(segs, p[start:i])
			start = i + 1
		}
	}
	return append(segs, p[start:])
}

// unescape is decodeURIComponent: every %XX is decoded, anything else is
// kept, and a malformed escape is an error.
func unescape(s string) (string, error) {
	if !strings.Contains(s, "%") {
		return s, nil
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '%' {
			b.WriteByte(s[i])
			continue
		}
		if i+2 >= len(s) {
			return "", errors.New("malformed escape")
		}
		n, err := strconv.ParseUint(s[i+1:i+3], 16, 8)
		if err != nil {
			return "", fmt.Errorf("malformed escape %q", s[i:i+3])
		}
		b.WriteByte(byte(n))
		i += 2
	}
	return b.String(), nil
}
