package viewer

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/meshy-dev/meshy-cli/assets"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

func dir(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func put(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestResolve(t *testing.T) {
	d := dir(t)
	glb := put(t, filepath.Join(d, "car.GLB"), "glTF\x02\x00\x00\x00rest")
	m, err := Resolve(glb)
	if err != nil || m.Path != glb || m.Ext != ".glb" || m.Bytes != 12 {
		t.Fatalf("got %+v, %v", m, err)
	}
	gltf := put(t, filepath.Join(d, "car.gltf"), "{}")
	if m, err := Resolve(gltf); err != nil || m.Ext != ".gltf" {
		t.Fatalf("got %+v, %v", m, err)
	}

	obj := put(t, filepath.Join(d, "car.obj"), "v 0 0 0")
	noExt := put(t, filepath.Join(d, "car"), "glTF")
	fake := put(t, filepath.Join(d, "fake.glb"), "{}")
	// As Node's extname reads them, these names have no extension.
	dotGLB := put(t, filepath.Join(d, ".glb"), "glTF\x02\x00\x00\x00rest")
	dotGLTF := put(t, filepath.Join(d, ".gltf"), "{}")
	cases := map[string]string{
		filepath.Join(d, "none.glb"): "model not found: ",
		d:                            "not a file: ",
		obj:                          "meshy view shows .glb and .gltf models (got '.obj'); convert other formats first",
		noExt:                        "(got 'car')",
		fake:                         "fake.glb is not a binary glTF file",
		dotGLB:                       "(got '.glb')",
		dotGLTF:                      "(got '.gltf')",
	}
	if runtime.GOOS != "windows" {
		// A link named like a model is judged by what it points to.
		link := filepath.Join(d, "link.glb")
		if err := os.Symlink(obj, link); err != nil {
			t.Fatal(err)
		}
		cases[link] = "(got '.obj')"
	}
	for input, want := range cases {
		_, err := Resolve(input)
		var e *output.Error
		if !errors.As(err, &e) || e.Code != output.CodeUsage || !strings.Contains(e.Message, want) {
			t.Errorf("%s: got %v, want a usage error containing %q", input, err, want)
		}
	}
}

func TestPage(t *testing.T) {
	m := &Model{Path: filepath.Join(dir(t), `a<b>&"c'<x.gltf`), Ext: ".gltf"}
	page := Page(m)
	if strings.Contains(page, "@@") {
		t.Errorf("a marker is left in the page")
	}
	for _, want := range []string{
		"<title>a&#60;b&#62;&#38;&#34;c&#39;&#60;x.gltf</title>",
		"note.textContent = \"a\\u003cb>&\\\"c'\\u003cx.gltf\";",
		`<script type="importmap">{"imports":{"three":"https://cdn.jsdelivr.net/npm/three@0.170.0/build/three.module.min.js",` +
			`"three/addons/":"https://cdn.jsdelivr.net/npm/three@0.170.0/examples/jsm/"},"integrity":{` +
			`"https://cdn.jsdelivr.net/npm/three@0.170.0/build/three.module.min.js":"sha384-IDC7sAMAIMB/TZ6dgKKPPAKZ2bXXXP8+FBMBC8cU319eBhKITx+PaalhfDkDNH28",`,
		`.load("/model.gltf"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
	if strings.Count(page, "sha384-") != len(modules) {
		t.Errorf("want one integrity hash per module")
	}
}

// get sends one raw request, so the target reaches the server as written.
func get(t *testing.T, s *Server, method, target, host string) (int, http.Header, []byte) {
	t.Helper()
	addr := strings.TrimSuffix(strings.TrimPrefix(s.URL, "http://"), "/")
	if host == "" {
		host = addr
	}
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := io.WriteString(c, method+" "+target+" HTTP/1.1\r\nHost: "+host+"\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	res, err := http.ReadResponse(bufio.NewReader(c), &http.Request{Method: method})
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, res.Header, body
}

func start(t *testing.T, m *Model, idle time.Duration) *Server {
	t.Helper()
	s, err := Start(m, idle)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func TestServeGLB(t *testing.T) {
	d := dir(t)
	body := "glTF\x02\x00\x00\x00rest"
	m, err := Resolve(put(t, filepath.Join(d, "car.glb"), body))
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(d, "tex.png"), "png")
	s := start(t, m, time.Minute)
	if !strings.HasPrefix(s.URL, "http://127.0.0.1:") || !strings.HasSuffix(s.URL, "/") {
		t.Fatalf("url %s", s.URL)
	}
	port := strings.TrimSuffix(s.URL[len("http://127.0.0.1:"):], "/")

	code, h, b := get(t, s, "GET", "/", "")
	if code != 200 || string(b) != Page(m) || h.Get("Content-Type") != "text/html; charset=utf-8" || h.Get("Cache-Control") != "no-store" {
		t.Errorf("page: %d %v", code, h)
	}
	code, h, b = get(t, s, "GET", "/env.hdr", "localhost:"+port)
	sum := sha256.Sum256(b)
	if code != 200 || h.Get("Content-Type") != "image/vnd.radiance" || hex.EncodeToString(sum[:]) != "691641fa569382613397b5c92b617fa39d1867b1e6426ba5142c9f4079f459b2" || len(b) != len(assets.ViewerEnv) {
		t.Errorf("env: %d %v", code, h)
	}
	code, h, b = get(t, s, "GET", "/model.glb", "")
	if code != 200 || string(b) != body || h.Get("Content-Type") != "model/gltf-binary" || h.Get("Content-Length") != "12" {
		t.Errorf("model: %d %v %q", code, h, b)
	}
	code, h, b = get(t, s, "HEAD", "/model.glb", "")
	if code != 200 || len(b) != 0 || h.Get("Content-Length") != "12" {
		t.Errorf("HEAD: %d %v %q", code, h, b)
	}

	for _, c := range []struct {
		method, target, host string
		code                 int
	}{
		{"GET", "/model.glb", "evil.example:" + port, 403},
		{"GET", "/model.glb", "127.0.0.1", 403},
		{"GET", "/model.glb", "localhost:1", 403},
		{"POST", "/model.glb", "", 405},
		{"OPTIONS", "/model.glb", "", 405},
		{"GET", "/model.gltf", "", 404},
		{"GET", "/car.glb", "", 404},
		// Only a .gltf's neighbours are served.
		{"GET", "/tex.png", "", 404},
		{"GET", "/a/../model.glb", "", 200},
		{"GET", "/a/%2E%2e/model.glb?x#y", "", 200},
		{"GET", `/a\..\model.glb`, "", 200},
		{"GET", "/%6Dodel.glb", "", 200},
		{"GET", "/model.glb/..", "", 200},
		{"GET", "http://127.0.0.1:" + port + "/model.glb", "", 200},
		{"GET", "/%FF", "", 400},
	} {
		if code, _, _ := get(t, s, c.method, c.target, c.host); code != c.code {
			t.Errorf("%s %s (Host %s): %d, want %d", c.method, c.target, c.host, code, c.code)
		}
	}
}

func TestServeGLTFNeighbours(t *testing.T) {
	root := dir(t)
	d := filepath.Join(root, "model")
	m, err := Resolve(put(t, filepath.Join(d, "car.gltf"), `{"buffers":[{"uri":"buf.bin"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(d, "buf.bin"), "bin")
	put(t, filepath.Join(d, "tex", "a b.PNG"), "png")
	put(t, filepath.Join(d, "notes.txt"), "secret")
	put(t, filepath.Join(root, "outside.png"), "outside")
	put(t, filepath.Join(d, ".png"), "png")
	put(t, filepath.Join(d, "tex", ".png"), "png")
	if runtime.GOOS != "windows" {
		if err := os.Symlink(filepath.Join(root, "outside.png"), filepath.Join(d, "out.png")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(d, "buf.bin"), filepath.Join(d, "in.bin")); err != nil {
			t.Fatal(err)
		}
	}
	s := start(t, m, time.Minute)
	for _, c := range []struct {
		target, typ, body string
		code              int
	}{
		{"/model.gltf", "model/gltf+json", `{"buffers":[{"uri":"buf.bin"}]}`, 200},
		{"/buf.bin", "application/octet-stream", "bin", 200},
		{"/tex/a%20b.PNG", "image/png", "png", 200},
		{"/notes.txt", "", "", 404},
		{"/car.gltf", "", "", 404},
		{"/../outside.png", "", "", 404},
		{"/..%2Foutside.png", "", "", 404},
		{"/..%5Coutside.png", "", "", 404},
		{"/tex", "", "", 404},
		{"/.png", "", "", 404},
		{"/tex/.png", "", "", 404},
		{"/tex/a%20b.PNG/", "image/png", "png", 200},
		{"/%2Ftex/a%20b.PNG", "image/png", "png", 200},
		{"/%2Ftex/a%20b.PNG/", "image/png", "png", 200},
	} {
		code, h, b := get(t, s, "GET", c.target, "")
		if code != c.code || (code == 200 && (h.Get("Content-Type") != c.typ || string(b) != c.body)) {
			t.Errorf("%s: %d %s %q, want %d %s %q", c.target, code, h.Get("Content-Type"), b, c.code, c.typ, c.body)
		}
	}
	if runtime.GOOS != "windows" {
		if code, _, _ := get(t, s, "GET", "/out.png", ""); code != 404 {
			t.Errorf("a link out of the model's directory: %d", code)
		}
		if code, _, b := get(t, s, "GET", "/in.bin", ""); code != 200 || string(b) != "bin" {
			t.Errorf("a link inside the model's directory: %d %q", code, b)
		}
	}
}

func TestIdleTimeout(t *testing.T) {
	m, err := Resolve(put(t, filepath.Join(dir(t), "car.gltf"), "{}"))
	if err != nil {
		t.Fatal(err)
	}
	s := start(t, m, 100*time.Millisecond)
	select {
	case <-s.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the server is still running after its idle timeout")
	}
	if _, err := net.Dial("tcp", strings.TrimSuffix(strings.TrimPrefix(s.URL, "http://"), "/")); err == nil {
		t.Error("the port still accepts connections")
	}
	s.Close() // a second Close is harmless
}

// Each request starts the idle timeout over: a page in use is never cut
// off, however long it stays open.
func TestRequestsKeepTheServerUp(t *testing.T) {
	m, err := Resolve(put(t, filepath.Join(dir(t), "car.gltf"), "{}"))
	if err != nil {
		t.Fatal(err)
	}
	const idle = 500 * time.Millisecond
	s := start(t, m, idle)
	for end := time.Now().Add(3 * idle); time.Now().Before(end); time.Sleep(idle / 5) {
		select {
		case <-s.Done():
			t.Fatal("the server stopped while it was being used")
		default:
		}
		if code, _, _ := get(t, s, "GET", "/", ""); code != http.StatusOK {
			t.Fatalf("GET / = %d", code)
		}
	}
	select {
	case <-s.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the server is still running after its idle timeout")
	}
}

func TestRequestPath(t *testing.T) {
	for raw, want := range map[string]string{
		"/":                   "/",
		"/model.glb":          "/model.glb",
		"/a/../model.glb":     "/model.glb",
		"/../../model.glb":    "/model.glb",
		"/a/%2e%2E/model.glb": "/model.glb",
		"/a/.%2e/model.glb":   "/model.glb",
		"/./model.glb":        "/model.glb",
		"/%2e/model.glb":      "/model.glb",
		`/a\..\model.glb`:     "/model.glb",
		"/model.glb?a=/../b":  "/model.glb",
		"/model.glb#x":        "/model.glb",
		"/model.glb/..":       "/",
		"/model.glb/.":        "/model.glb/",
		"/a/b/..":             "/a/",
		"//model.glb":         "//model.glb",
		"/%6Dodel.glb":        "/model.glb",
		"/..%2Fmodel.glb":     "/../model.glb",
		"/%2e%2e%2fmodel.glb": "/../model.glb",
		"/tex/%C3%A9.png":     "/tex/\u00e9.png",
		"/a%20b":              "/a b",
	} {
		got, ok := requestPath(&http.Request{RequestURI: raw})
		if !ok || got != want {
			t.Errorf("%s: got %q %v, want %q", raw, got, ok, want)
		}
	}
	for _, raw := range []string{"/%", "/%4", "/%ZZ", "/%FF", "/%C3"} {
		if got, ok := requestPath(&http.Request{RequestURI: raw}); ok {
			t.Errorf("%s: accepted as %q", raw, got)
		}
	}
}
