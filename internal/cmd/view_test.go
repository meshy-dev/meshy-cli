package cmd

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	osexec "os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// viewDir is a real directory with a .glb, a .gltf and its neighbours.
func viewDir(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"car.glb":          string(glbOf(cube)),
		"scene/car.gltf":   `{"asset":{"version":"2.0"},"buffers":[{"uri":"buf.bin"}]}`,
		"scene/buf.bin":    "\x00\x01\x02",
		"scene/tex/a.png":  "png",
		"scene/notes.txt":  "secret",
		"outside.png":      "outside",
		"fake.glb":         "{}",
		"points.obj":       "v 0 0 0\n",
		"scene/tex/b.jpeg": "jpeg",
		".glb":             string(glbOf(cube)),
		".gltf":            `{"asset":{"version":"2.0"}}`,
		"scene/.png":       "png",
		"scene/tex/.png":   "png",
	} {
		p := filepath.Join(d, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

// noBrowser records the pages view opens instead of opening them.
func noBrowser(t *testing.T) *[]string {
	t.Helper()
	var opened []string
	orig := openBrowser
	t.Cleanup(func() { openBrowser = orig })
	openBrowser = func(u string) error { opened = append(opened, u); return nil }
	return &opened
}

// serveView runs view in this process until stop is called; it returns
// the envelope view printed when it started listening.
func serveView(t *testing.T, args ...string) (env map[string]any, stop func() int) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	pr, pw := io.Pipe()
	codes := make(chan int, 1)
	go func() {
		codes <- execute(ctx, Options{
			Args:   append([]string{"view"}, append(args, "--format", "json")...),
			Stdout: pw,
			Stderr: io.Discard,
			Getenv: func(string) string { return "" },
		}, builtins()...)
		pw.Close()
	}()
	if err := json.NewDecoder(pr).Decode(&env); err != nil {
		cancel()
		t.Fatalf("no envelope: %v", err)
	}
	go io.Copy(io.Discard, pr)
	return env, func() int {
		cancel()
		select {
		case code := <-codes:
			return code
		case <-time.After(10 * time.Second):
			t.Fatal("view did not stop")
			return -1
		}
	}
}

// response is what the two viewers must agree on for one request.
type response struct {
	Status       int
	ContentType  string
	CacheControl string
	Body         string // sha256 of the body
}

func request(t *testing.T, url, method, target, host string) response {
	t.Helper()
	addr := strings.TrimSuffix(strings.TrimPrefix(url, "http://"), "/")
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
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	return response{res.StatusCode, res.Header.Get("Content-Type"), res.Header.Get("Cache-Control"), hex.EncodeToString(sum[:])}
}

func TestViewServesUntilStopped(t *testing.T) {
	d := viewDir(t)
	opened := noBrowser(t)
	t.Chdir(d)
	env, stop := serveView(t, "car.glb")
	url, _ := field(env, "result.url").(string)
	if field(env, "ok") != true || !viewerURL.MatchString(url) || field(env, "result.file") != filepath.Join(d, "car.glb") ||
		field(env, "result.bytes") != float64(len(glbOf(cube))) || field(env, "result.idle_timeout_s") != 1800.0 ||
		field(env, "result.opened") != true || field(env, "result.detached") != false {
		t.Fatalf("envelope %v", env)
	}
	if _, ok := env["result"].(map[string]any)["pid"]; ok {
		t.Error("pid is only reported with --detach")
	}
	if !reflect.DeepEqual(*opened, []string{url}) {
		t.Errorf("opened %v", *opened)
	}
	if r := request(t, url, "GET", "/model.glb", ""); r.Status != 200 || r.ContentType != "model/gltf-binary" {
		t.Errorf("model: %+v", r)
	}
	// Ctrl-C is how view is meant to end: exit 0, nothing more printed.
	if code := stop(); code != 0 {
		t.Errorf("exit %d", code)
	}
	if _, err := net.Dial("tcp", strings.TrimSuffix(strings.TrimPrefix(url, "http://"), "/")); err == nil {
		t.Error("the server still listens")
	}

	env, stop = serveView(t, "scene/car.gltf", "--no-open")
	if field(env, "result.opened") != false || len(*opened) != 1 {
		t.Errorf("--no-open: %v, opened %v", env, *opened)
	}
	stop()
}

func TestViewIdleTimeoutEndsTheCommand(t *testing.T) {
	orig := viewIdleTimeout
	t.Cleanup(func() { viewIdleTimeout = orig })
	viewIdleTimeout = 100 * time.Millisecond
	d := viewDir(t)
	r := make(chan run, 1)
	go func() {
		r <- runCLI(t, false, []string{"view", filepath.Join(d, "car.glb"), "--no-open", "--format", "json"}, builtins()...)
	}()
	select {
	case got := <-r:
		if e := decodeEnvelope(t, got.stdout); got.code != 0 || field(e, "ok") != true {
			t.Errorf("exit %d\n%s", got.code, got.stdout)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("view still runs after its idle timeout")
	}
}

func TestViewRefuses(t *testing.T) {
	d := viewDir(t)
	for _, args := range [][]string{
		{"view", filepath.Join(d, "none.glb")},
		{"view", d},
		{"view", filepath.Join(d, "points.obj")},
		{"view", filepath.Join(d, "fake.glb")},
		{"view"},
		{"view", "a.glb", "b.glb"},
	} {
		r := runCLI(t, false, append(args, "--format", "json"), builtins()...)
		if e := decodeEnvelope(t, r.stdout); r.code != 2 || field(e, "error.code") != "usage" {
			t.Errorf("%v: exit %d\n%s", args, r.code, r.stdout)
		}
	}
}

// killLater stops a background viewer when the test ends.
func killLater(t *testing.T, pid int) {
	t.Cleanup(func() {
		if p, err := os.FindProcess(pid); err == nil {
			_ = p.Kill()
		}
	})
}

func TestViewDetach(t *testing.T) {
	t.Setenv(testAsCLI, "cli")
	t.Setenv(testViewIdle, "1s")
	d := viewDir(t)
	opened := noBrowser(t)
	r := runCLI(t, false, []string{"view", filepath.Join(d, "car.glb"), "--detach", "--format", "json"}, builtins()...)
	e := decodeEnvelope(t, r.stdout)
	pid, _ := field(e, "result.pid").(float64)
	if pid > 0 {
		killLater(t, int(pid))
	}
	url, _ := field(e, "result.url").(string)
	if r.code != 0 || pid <= 0 || int(pid) == os.Getpid() || !viewerURL.MatchString(url) ||
		field(e, "result.detached") != true || field(e, "result.opened") != true || field(e, "result.idle_timeout_s") != 1800.0 {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
	if !reflect.DeepEqual(*opened, []string{url}) {
		t.Errorf("opened %v", *opened)
	}
	// The background process serves after this one returned...
	if got := request(t, url, "GET", "/model.glb", ""); got.Status != 200 {
		t.Errorf("model: %+v", got)
	}
	// ...and stops on its own once idle.
	addr := strings.TrimSuffix(strings.TrimPrefix(url, "http://"), "/")
	deadline := time.Now().Add(15 * time.Second)
	for {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			break
		}
		c.Close()
		if time.Now().After(deadline) {
			t.Fatal("the background viewer still runs after its idle timeout")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestViewDetachFailures(t *testing.T) {
	d := viewDir(t)
	model := filepath.Join(d, "car.glb")
	orig := detachStartTimeout
	t.Cleanup(func() { detachStartTimeout = orig })
	detachStartTimeout = time.Second
	for as, want := range map[string]string{
		"garbage": "the background viewer did not start: unexpected output 'listening somewhere'",
		"exit3":   "the background viewer did not start: it exited with 3",
		"silent":  "the background viewer did not start: no URL within 1 s",
	} {
		t.Run(as, func(t *testing.T) {
			t.Setenv(testAsCLI, as)
			r := runCLI(t, false, []string{"view", model, "--detach", "--no-open", "--format", "json"}, builtins()...)
			e := decodeEnvelope(t, r.stdout)
			if r.code != 2 || field(e, "error.code") != "usage" || field(e, "error.message") != want {
				t.Errorf("exit %d\n%s", r.code, r.stdout)
			}
		})
	}

	origExe := viewExecutable
	t.Cleanup(func() { viewExecutable = origExe })
	viewExecutable = func() (string, error) { return "", errors.New("no executable") }
	r := runCLI(t, false, []string{"view", model, "--detach", "--no-open", "--format", "json"}, builtins()...)
	if e := decodeEnvelope(t, r.stdout); r.code != 2 || field(e, "error.message") != "the background viewer did not start: no executable" {
		t.Errorf("exit %d\n%s", r.code, r.stdout)
	}
}

// startTSView runs 0.8.8's view in dir and returns its envelope; the
// process is stopped when the test ends.
func startTSView(t *testing.T, dir string, args ...string) map[string]any {
	t.Helper()
	script := ts088(t)
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "MESHY_") && !strings.HasPrefix(kv, "DSH_") {
			env = append(env, kv)
		}
	}
	c := osexec.Command("node", append([]string{script, "view"}, append(args, "--no-open", "--format", "json", "--no-update-check")...)...)
	c.Dir = dir
	c.Env = append(env, "MESHY_CONFIG_DIR="+t.TempDir())
	stdout, err := c.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Process.Kill(); _ = c.Wait() })
	var out map[string]any
	if err := json.NewDecoder(stdout).Decode(&out); err != nil {
		t.Fatalf("0.8.8 view printed no envelope: %v", err)
	}
	go io.Copy(io.Discard, stdout)
	return out
}

// sameServer sends the same requests to both viewers and compares the
// responses.
func sameServer(t *testing.T, name, goURL, tsURL string, targets []string) {
	t.Helper()
	for _, target := range targets {
		method, path, _ := strings.Cut(target, " ")
		host := ""
		if h, p, ok := strings.Cut(path, " Host:"); ok {
			path, host = h, p
		}
		goHost, tsHost := host, host
		if host == "localhost" {
			goHost = "localhost:" + port(goURL)
			tsHost = "localhost:" + port(tsURL)
		}
		got := request(t, goURL, method, path, goHost)
		want := request(t, tsURL, method, path, tsHost)
		if got != want {
			t.Errorf("%s: %s: this CLI %+v, 0.8.8 %+v", name, target, got, want)
		}
	}
}

func port(url string) string {
	return strings.TrimSuffix(url[strings.LastIndex(url, ":")+1:], "/")
}

// withoutAddress drops what differs between two runs: the port and pid.
func withoutAddress(env map[string]any) map[string]any {
	r, _ := env["result"].(map[string]any)
	out := map[string]any{"ok": env["ok"]}
	for k, v := range r {
		switch k {
		case "url":
			out[k] = viewerURL.MatchString(v.(string))
		case "pid":
			out[k] = v.(float64) > 0
		default:
			out[k] = v
		}
	}
	return out
}

func TestViewMatches088(t *testing.T) {
	ts088(t)
	d := viewDir(t)
	noBrowser(t)
	t.Chdir(d)
	common := []string{
		"GET /", "HEAD /", "GET /env.hdr", "HEAD /env.hdr", "GET /model.glb", "HEAD /model.glb", "GET /model.gltf",
		"GET /a/../model.glb", "GET /a/%2e%2E/model.glb?x=1", `GET /a\..\model.glb`, "GET /%6Dodel.glb",
		"GET /model.glb/..", "GET /model.glb/.", "GET /car.glb", "GET /nothing",
		"GET /model.glb Host:evil.example", "GET /model.glb Host:localhost", "GET /model.glb Host:127.0.0.1",
		"POST /model.glb", "DELETE /", "GET /%FF", "GET /%C3", "GET /tex/a.png", "GET /buf.bin",
	}
	for _, c := range []struct {
		model   string
		targets []string
	}{
		{"car.glb", common},
		{"scene/car.gltf", append(common,
			"GET /tex/a.png", "GET /tex/%61.png", "GET /tex/b.jpeg", "GET /TEX/A.PNG", "GET /buf.bin", "HEAD /buf.bin",
			"GET /notes.txt", "GET /car.gltf", "GET /../outside.png", "GET /..%2Foutside.png", "GET /..%5Coutside.png",
			"GET /tex", "GET /tex/", "GET /.png", "GET /tex/.png", "GET /tex/a.png/")},
	} {
		goEnv, stop := serveView(t, c.model, "--no-open")
		tsEnv := startTSView(t, d, c.model)
		if g, w := withoutAddress(goEnv), withoutAddress(tsEnv); !reflect.DeepEqual(g, w) {
			t.Errorf("%s: envelopes differ\nthis CLI %v\n0.8.8    %v", c.model, g, w)
		}
		sameServer(t, c.model, goEnv["result"].(map[string]any)["url"].(string), tsEnv["result"].(map[string]any)["url"].(string), c.targets)
		stop()
	}

	for _, args := range [][]string{
		{"view", "none.glb"}, {"view", "."}, {"view", "points.obj"}, {"view", "fake.glb"}, {"view"},
		{"view", ".glb"}, {"view", ".gltf"},
	} {
		sameOutcome(t, strings.Join(args, " "), runGo(t, d, args...), runTS(t, d, nil, args...))
	}
}

func TestViewDetachMatches088(t *testing.T) {
	ts088(t)
	t.Setenv(testAsCLI, "cli")
	d := viewDir(t)
	got := runGo(t, d, "view", "car.glb", "--detach", "--no-open")
	want := runTS(t, d, nil, "view", "car.glb", "--detach", "--no-open")
	for _, o := range []outcome{got, want} {
		if r, ok := o.Result.(map[string]any); ok {
			if pid, ok := r["pid"].(float64); ok && pid > 0 {
				killLater(t, int(pid))
			}
		}
	}
	norm := func(o outcome) outcome {
		if r, ok := o.Result.(map[string]any); ok {
			o.Result = withoutAddress(map[string]any{"ok": o.OK, "result": r})
		}
		return o
	}
	sameOutcome(t, "view --detach", norm(got), norm(want))
}
