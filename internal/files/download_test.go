package files

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// served is how the mock file host answers one path.
type served struct {
	status      int
	contentType string
	body        []byte
	// stall sends the headers and then nothing until the request ends.
	stall bool
	// midway, when set, runs after half the body was sent.
	midway func()
}

// fileHost is a mock of the host a task's links point at.
type fileHost struct {
	srv   *httptest.Server
	mu    sync.Mutex
	files map[string]served
	reqs  []*http.Request
	// stalled is closed when a stalling answer has sent its headers.
	stalled chan struct{}
	// before, when set, runs before each answer.
	before func()
}

func newFileHost(t *testing.T) *fileHost {
	t.Helper()
	h := &fileHost{files: map[string]served{}, stalled: make(chan struct{}, 1)}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.reqs = append(h.reqs, r.Clone(context.Background()))
		f, ok := h.files[r.URL.Path]
		before := h.before
		h.mu.Unlock()
		if before != nil {
			before()
		}
		if !ok {
			http.NotFound(w, r)
			return
		}
		if f.contentType != "" {
			w.Header().Set("Content-Type", f.contentType)
		}
		if f.status != 0 {
			w.WriteHeader(f.status)
		}
		if f.stall {
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			h.stalled <- struct{}{}
			<-r.Context().Done()
			return
		}
		if f.midway != nil {
			w.Write(f.body[:len(f.body)/2])
			w.(http.Flusher).Flush()
			f.midway()
			w.Write(f.body[len(f.body)/2:])
			return
		}
		w.Write(f.body)
	}))
	t.Cleanup(h.srv.Close)
	return h
}

func (h *fileHost) set(path string, f served) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.files[path] = f
}

// requested is how many requests asked for path.
func (h *fileHost) requested(path string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, r := range h.reqs {
		if r.URL.Path == path {
			n++
		}
	}
	return n
}

// task is a task object whose links point at the host.
func (h *fileHost) task(s string) json.RawMessage {
	return json.RawMessage(strings.ReplaceAll(s, "https://f.test", h.srv.URL))
}

var glbBody = append([]byte("glTF"), 2, 0, 0, 0, 1, 2, 3)

// textured serves the files of imageTo3DTextured.
func textured(t *testing.T) *fileHost {
	h := newFileHost(t)
	h.set("/o/model.glb", served{contentType: "model/gltf-binary", body: glbBody})
	h.set("/o/model.obj", served{body: []byte("mtllib model.mtl\nv 0 0 0\n")})
	h.set("/o/model.mtl", served{body: []byte("newmtl m\nmap_Kd texture_0.png\n")})
	h.set("/o/model.3mf", served{body: []byte("PK\x03\x04 3mf")})
	h.set("/o/texture_0.png", served{contentType: "image/png", body: pngBytes(t)})
	h.set("/o/texture_0_normal.png", served{contentType: "image/png", body: pngBytes(t)})
	h.set("/o/preview.png", served{contentType: "image/png", body: pngBytes(t)})
	return h
}

// outDir is an output directory whose path has a space and CJK
// characters, as Windows user folders often do.
func outDir(t *testing.T) string {
	return filepath.Join(t.TempDir(), "out dir", "模型")
}

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func readSidecarFile(t *testing.T, path string) sidecar {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var sc sidecar
	if err := json.Unmarshal(b, &sc); err != nil {
		t.Fatal(err)
	}
	return sc
}

// tempFiles are the temporary files left in dir.
func tempFiles(t *testing.T, dir string) []string {
	t.Helper()
	m, _ := filepath.Glob(filepath.Join(dir, ".*.tmp"))
	return m
}

func codeOf(err error) output.Code {
	if e, ok := errors.AsType[*output.Error](err); ok {
		return e.Code
	}
	return ""
}

func TestDownloadSavesTheDefaultSelection(t *testing.T) {
	h := textured(t)
	dir := outDir(t)
	d, warnings, err := Download(t.Context(), Request{Task: h.task(imageTo3DTextured), Output: dir, Rerun: "again"})
	if err != nil {
		t.Fatal(err)
	}
	if d.State != StateCompleted || len(warnings) != 0 {
		t.Errorf("state %s, warnings %v", d.State, warnings)
	}
	var names []string
	for _, f := range d.Files {
		names = append(names, filepath.Base(f.Path))
		b, err := os.ReadFile(f.Path)
		if err != nil {
			t.Fatal(err)
		}
		if f.Status != "written" || f.Bytes != int64(len(b)) || f.SHA256 != sum(b) {
			t.Errorf("%s = %+v; on disk %d bytes, sha256 %s", f.Key, f, len(b), sum(b))
		}
	}
	want := []string{"model.3mf", "model.glb", "model.mtl", "model.obj", "texture_0.png", "texture_0_normal.png", "thumbnail.png"}
	if !slices.Equal(names, want) {
		t.Errorf("saved %q, want %q", names, want)
	}

	sc := readSidecarFile(t, filepath.Join(dir, "meta.json"))
	if d.MetadataPath == nil || filepath.Base(*d.MetadataPath) != "meta.json" || !slices.Equal(sc.SavedFiles, want) {
		t.Errorf("metadata_path %v, saved_files %q", d.MetadataPath, sc.SavedFiles)
	}
	var task struct{ ID, Type string }
	if json.Unmarshal(sc.Task, &task) != nil || task.ID != "t1" || task.Type != "image-to-3d" || len(sc.Skipped) != 3 {
		t.Errorf("sidecar task %.60s…, skipped %v", sc.Task, sc.Skipped)
	}
	// The file host never sees a credential or a cookie.
	for _, r := range h.reqs {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || !strings.HasPrefix(r.Header.Get("User-Agent"), "meshy-cli/") {
			t.Errorf("%s sent headers %v", r.URL.Path, r.Header)
		}
	}
	if left := tempFiles(t, dir); len(left) > 0 {
		t.Errorf("temporary files left: %q", left)
	}
}

func TestDownloadPartialFailureThenRerun(t *testing.T) {
	h := newFileHost(t)
	h.set("/o/model.glb", served{body: glbBody})
	h.set("/o/preview.png", served{status: http.StatusServiceUnavailable})
	dir := outDir(t)
	req := Request{Task: h.task(glbOnly), Output: dir, Rerun: "meshy tasks get t2 -o " + ShellWord(dir)}

	d, _, err := Download(t.Context(), req)
	e, ok := errors.AsType[*output.Error](err)
	if !ok || e.Code != output.CodeNetwork || e.HTTPStatus != 503 || e.ExitCode() != 7 {
		t.Fatalf("error = %#v, want network with HTTP 503", err)
	}
	if e.Recovery == nil || e.Recovery.Command != req.Rerun || !strings.HasPrefix(e.Message, "thumbnail_url: ") {
		t.Errorf("recovery %+v, message %q", e.Recovery, e.Message)
	}
	if d.State != StatePartial || len(d.Files) != 2 || d.Files[0].Status != "written" || d.Files[1].Status != "failed" || d.Files[1].Error == "" {
		t.Fatalf("downloads = %+v", d)
	}
	if _, err := os.Stat(filepath.Join(dir, "model.glb")); err != nil {
		t.Errorf("the file saved before the failure is gone: %v", err)
	}
	if sc := readSidecarFile(t, filepath.Join(dir, "meta.json")); !slices.Equal(sc.SavedFiles, []string{"model.glb"}) || d.MetadataPath == nil {
		t.Errorf("sidecar lists %q, metadata_path %v", sc.SavedFiles, d.MetadataPath)
	}
	if left := tempFiles(t, dir); len(left) > 0 {
		t.Errorf("temporary files left: %q", left)
	}

	// Run again once the host recovers: the saved file is replaced, the
	// missing one fetched.
	h.set("/o/preview.png", served{contentType: "image/png", body: pngBytes(t)})
	d, _, err = Download(t.Context(), req)
	if err != nil || d.State != StateCompleted {
		t.Fatalf("rerun: %v, %+v", err, d)
	}
	if h.requested("/o/model.glb") != 2 {
		t.Errorf("model.glb fetched %d times, want 2", h.requested("/o/model.glb"))
	}
	if sc := readSidecarFile(t, filepath.Join(dir, "meta.json")); !slices.Equal(sc.SavedFiles, []string{"model.glb", "thumbnail.png"}) {
		t.Errorf("sidecar lists %q", sc.SavedFiles)
	}
}

func TestDownloadKeepsWhatAnEarlierRunSaved(t *testing.T) {
	h := textured(t)
	dir := outDir(t)
	if _, _, err := Download(t.Context(), Request{Task: h.task(imageTo3DTextured), Output: dir, Keys: []string{"model_urls.3mf"}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Download(t.Context(), Request{Task: h.task(imageTo3DTextured), Output: dir, Keys: []string{"model_urls.glb"}}); err != nil {
		t.Fatal(err)
	}
	if sc := readSidecarFile(t, filepath.Join(dir, "meta.json")); !slices.Equal(sc.SavedFiles, []string{"model.glb", "model.3mf"}) {
		t.Errorf("sidecar lists %q, want this run's file and the earlier one", sc.SavedFiles)
	}
}

func TestDownloadRefusesFilesItDidNotSave(t *testing.T) {
	cases := map[string]func(dir string){
		"a file of the same name": func(dir string) { os.WriteFile(filepath.Join(dir, "model.glb"), []byte("mine"), 0o644) },
		"another task's sidecar": func(dir string) {
			os.WriteFile(filepath.Join(dir, "meta.json"), []byte(`{"task":{"id":"other"},"saved_files":["model.glb"]}`), 0o644)
		},
		"a sidecar that does not parse": func(dir string) { os.WriteFile(filepath.Join(dir, "meta.json"), []byte("{"), 0o644) },
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			h := newFileHost(t)
			h.set("/o/model.glb", served{body: glbBody})
			dir := outDir(t)
			os.MkdirAll(dir, 0o755)
			setup(dir)
			d, _, err := Download(t.Context(), Request{Task: h.task(`{"id":"t","output":{"model_urls":{"glb":"https://f.test/o/model.glb"}}}`), Output: dir})
			if codeOf(err) != output.CodeLocalIO || d != nil || !strings.Contains(err.Error(), "nothing was downloaded") {
				t.Fatalf("error = %v, downloads %+v; want local_io before any transfer", err, d)
			}
			if len(h.reqs) != 0 {
				t.Errorf("%d requests were sent", len(h.reqs))
			}
		})
	}
}

func TestDownloadStaysInsideTheWorkspace(t *testing.T) {
	h := newFileHost(t)
	h.set("/o/model.glb", served{body: glbBody})
	task := h.task(`{"id":"t","output":{"model_urls":{"glb":"https://f.test/o/model.glb"}}}`)
	ws := filepath.Join(t.TempDir(), "work space")
	inside := filepath.Join(ws, "模型")

	if _, _, err := Download(t.Context(), Request{Task: task, Output: filepath.Join(t.TempDir(), "elsewhere"), Workspace: ws}); codeOf(err) != output.CodeLocalIO || !strings.Contains(err.Error(), "outside") {
		t.Errorf("outside the workspace: %v", err)
	}
	if _, _, err := Download(t.Context(), Request{Task: task, Output: filepath.Join(inside, "..", "..", "up"), Workspace: ws}); codeOf(err) != output.CodeLocalIO {
		t.Errorf("climbing out of the workspace: %v", err)
	}
	if d, _, err := Download(t.Context(), Request{Task: task, Output: inside, Workspace: ws}); err != nil || d.State != StateCompleted {
		t.Errorf("inside the workspace: %v", err)
	}
	if len(h.reqs) != 1 {
		t.Errorf("%d requests, want 1", len(h.reqs))
	}

	if runtime.GOOS == "windows" {
		return // making symbolic links needs a privilege there
	}
	linked := filepath.Join(t.TempDir(), "linked")
	os.MkdirAll(linked, 0o755)
	os.Symlink(filepath.Join(t.TempDir(), "victim.glb"), filepath.Join(linked, "model.glb"))
	if _, _, err := Download(t.Context(), Request{Task: task, Output: linked}); codeOf(err) != output.CodeLocalIO || !strings.Contains(err.Error(), "symbolic link") {
		t.Errorf("a symbolic link at the file's path: %v", err)
	}
	escape := filepath.Join(t.TempDir(), "escape")
	os.Symlink(t.TempDir(), escape)
	if _, _, err := Download(t.Context(), Request{Task: task, Output: filepath.Join(escape, "out"), Workspace: filepath.Dir(escape)}); codeOf(err) != output.CodeLocalIO {
		t.Errorf("a directory linked out of the workspace: %v", err)
	}
}

func TestDownloadOneFile(t *testing.T) {
	h := textured(t)
	h.set("/o/rigged.glb", served{body: glbBody})
	h.set("/o/rigged.fbx", served{body: []byte("Kaydara FBX Binary")})
	h.set("/u/image_0", served{contentType: "image/png", body: pngBytes(t)})
	oneImage := `{"id":"t7","type":"text-to-image","output":{"image_urls":["https://f.test/u/image_0"]}}`

	cases := map[string]struct {
		task    string
		output  string
		keys    []string
		saved   string
		warning string
		magic   []byte
	}{
		"the model of the path's format":      {imageTo3DTextured, "car.glb", nil, "car.glb", "", []byte("glTF")},
		"an alternate format left by -o":      {rig, "hero.fbx", nil, "hero.fbx", "", []byte("Kaydara")},
		"an image converted as the path asks": {oneImage, "picture.jpg", nil, "picture.jpg", "image_converted", []byte{0xff, 0xd8}},
		"a format the CLI does not convert":   {oneImage, "picture.webp", nil, "picture.png", "extension_corrected", []byte("\x89PNG")},
		"an OBJ asked for alone":              {imageTo3DTextured, "car.obj", []string{"model_urls.obj"}, "car.obj", "needs_left_out", []byte("mtllib")},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dir := outDir(t)
			d, warnings, err := Download(t.Context(), Request{Task: h.task(c.task), Output: filepath.Join(dir, c.output), Keys: c.keys})
			if err != nil {
				t.Fatal(err)
			}
			if len(d.Files) != 1 || filepath.Base(d.Files[0].Path) != c.saved {
				t.Fatalf("files = %+v, want %s", d.Files, c.saved)
			}
			b, _ := os.ReadFile(d.Files[0].Path)
			if !bytes.HasPrefix(b, c.magic) || d.Files[0].SHA256 != sum(b) {
				t.Errorf("%s starts %q, sha256 %s", c.saved, b[:min(8, len(b))], d.Files[0].SHA256)
			}
			if (c.warning == "") != (len(warnings) == 0) || (c.warning != "" && warnings[0].Code != c.warning) {
				t.Errorf("warnings = %v, want %q", warnings, c.warning)
			}
			real, _ := filepath.EvalSymlinks(dir)
			sidecar := filepath.Join(real, strings.TrimSuffix(c.output, filepath.Ext(c.output))+"_meta.json")
			if d.MetadataPath == nil || *d.MetadataPath != sidecar {
				t.Errorf("metadata_path = %v, want %s", *d.MetadataPath, sidecar)
			}
			entries, _ := os.ReadDir(dir)
			if len(entries) != 2 {
				t.Errorf("the directory holds %d entries, want the file and its sidecar", len(entries))
			}
		})
	}

	for _, c := range []struct {
		output string
		keys   []string
		all    bool
	}{{"car.stl", nil, false}, {"car.glb", []string{"model_urls.glb", "model_urls.obj"}, false}, {"car.glb", nil, true}} {
		_, _, err := Download(t.Context(), Request{Task: h.task(imageTo3DTextured), Output: filepath.Join(outDir(t), c.output), Keys: c.keys, All: c.all})
		if codeOf(err) != output.CodeUsage {
			t.Errorf("-o %s %v all=%v: %v, want a usage error", c.output, c.keys, c.all, err)
		}
	}
}

// A file path whose name is only an extension (.glb) names no format, as
// Node's path.extname reads it: it is refused before anything is fetched,
// whatever the task holds.
func TestDownloadRefusesAPathThatIsOnlyAnExtension(t *testing.T) {
	h := textured(t)
	for name, c := range map[string]struct {
		task, output string
		keys         []string
	}{
		"a model asked for by key":    {imageTo3DTextured, ".glb", []string{"model_urls.glb"}},
		"the default selection":       {imageTo3DTextured, ".glb", nil},
		"an image of a known format":  {`{"id":"t","output":{"thumbnail_url":"https://f.test/o/thumb.png"}}`, ".png", nil},
		"an image of no known format": {`{"id":"t7","type":"text-to-image","output":{"image_urls":["https://f.test/u/image_0"]}}`, ".png", nil},
		"a task without files":        {analyze, ".json", nil},
	} {
		t.Run(name, func(t *testing.T) {
			dir := outDir(t)
			before := len(h.reqs)
			_, _, err := Download(t.Context(), Request{Task: h.task(c.task), Output: filepath.Join(dir, c.output), Keys: c.keys})
			var e *output.Error
			if !errors.As(err, &e) || e.Code != output.CodeUsage || !strings.Contains(e.Message, "the file name "+c.output+" is only an extension; give a name such as model"+c.output) {
				t.Fatalf("got %v", err)
			}
			if len(h.reqs) != before {
				t.Errorf("%d file requests", len(h.reqs)-before)
			}
			if entries, _ := os.ReadDir(dir); len(entries) != 0 {
				t.Errorf("the directory holds %d entries", len(entries))
			}
		})
	}
}

func TestDownloadOBJWithItsMaterials(t *testing.T) {
	h := textured(t)
	dir := outDir(t)
	d, _, err := Download(t.Context(), Request{Task: h.task(imageTo3DTextured), Output: dir, Keys: []string{"model_urls.obj"}})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range d.Files {
		names = append(names, filepath.Base(f.Path))
	}
	// The MTL names texture_0.png, the name the texture is saved under.
	if want := []string{"model.obj", "model.mtl", "texture_0.png", "texture_0_normal.png"}; !slices.Equal(names, want) {
		t.Errorf("saved %q, want %q", names, want)
	}
	if len(d.Skipped) != 6 || d.Skipped[0] != (Skip{"model_urls.3mf", SkipNotSelected}) {
		t.Errorf("skipped = %v", d.Skipped)
	}
}

func TestDownloadChecksWhatArrives(t *testing.T) {
	cases := map[string]struct {
		file served
		code output.Code
		want string
	}{
		"a web page for a model": {served{contentType: "text/html", body: []byte("<html>expired</html>")}, output.CodeValidation, "web page"},
		"a GLB that is not one":  {served{body: []byte("PK\x03\x04")}, output.CodeValidation, "not a GLB"},
		"a link that expired":    {served{status: http.StatusForbidden}, output.CodeValidation, "may have expired"},
		"a file that is gone":    {served{status: http.StatusNotFound}, output.CodeNotFound, "HTTP 404"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			h := newFileHost(t)
			h.set("/o/model.glb", c.file)
			dir := outDir(t)
			d, _, err := Download(t.Context(), Request{Task: h.task(`{"id":"t","output":{"model_urls":{"glb":"https://f.test/o/model.glb"}}}`), Output: dir})
			if codeOf(err) != c.code || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %v, want %s containing %q", err, c.code, c.want)
			}
			if d.State != StateFailed || d.MetadataPath != nil {
				t.Errorf("downloads = %+v", d)
			}
			if entries, _ := os.ReadDir(dir); len(entries) != 0 {
				t.Errorf("left behind: %v", entries)
			}
		})
	}

	// An image without an extension takes the one of what arrived.
	h := newFileHost(t)
	h.set("/u/image_0", served{contentType: "application/octet-stream", body: []byte{0xff, 0xd8, 0xff, 0xe0, 0, 0x10, 'J', 'F', 'I', 'F'}})
	d, _, err := Download(t.Context(), Request{Task: h.task(`{"id":"t","output":{"image_urls":["https://f.test/u/image_0"]}}`), Output: outDir(t)})
	if err != nil || filepath.Base(d.Files[0].Path) != "image_0.jpg" {
		t.Errorf("image saved as %v (%v), want image_0.jpg", d, err)
	}
}

func TestDownloadInterrupted(t *testing.T) {
	h := newFileHost(t)
	h.set("/o/model.glb", served{body: glbBody})
	h.set("/o/preview.png", served{stall: true})
	dir := outDir(t)
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		<-h.stalled
		cancel()
	}()
	d, _, err := Download(ctx, Request{Task: h.task(glbOnly), Output: dir})
	if codeOf(err) != output.CodeInterrupted {
		t.Fatalf("error = %v, want interrupted", err)
	}
	if d.State != StatePartial || d.MetadataPath == nil {
		t.Errorf("downloads = %+v, want the saved file listed in a sidecar", d)
	}
	if left := tempFiles(t, dir); len(left) > 0 {
		t.Errorf("temporary files left: %q", left)
	}
}

func TestDownloadGivesUpOnASilentHost(t *testing.T) {
	old := idleTimeout
	idleTimeout = 100 * time.Millisecond
	t.Cleanup(func() { idleTimeout = old })
	h := newFileHost(t)
	h.set("/o/model.glb", served{stall: true})
	_, _, err := Download(t.Context(), Request{Task: h.task(`{"id":"t","output":{"model_urls":{"glb":"https://f.test/o/model.glb"}}}`), Output: outDir(t)})
	if codeOf(err) != output.CodeNetwork || !strings.Contains(err.Error(), "nothing arrived") {
		t.Errorf("error = %v, want network", err)
	}
}

func TestCheckURL(t *testing.T) {
	cases := map[string]bool{
		"https://assets.meshy.test/a.glb?X-Amz-Signature=s": true,
		"http://127.0.0.1:8080/a.glb":                       true,
		"http://localhost/a.glb":                            true,
		"http://assets.meshy.test/a.glb":                    false,
		"https://user:pass@assets.meshy.test/a.glb":         false,
		"https://10.0.0.7/a.glb":                            false,
		"https://[fe80::1]/a.glb":                           false,
		"ftp://assets.meshy.test/a.glb":                     false,
	}
	for raw, ok := range cases {
		u, _ := url.Parse(raw)
		err := checkURL(u)
		if (err == nil) != ok {
			t.Errorf("%s: %v, want allowed=%v", raw, err, ok)
		}
		if err != nil && strings.Contains(err.Error(), "Signature") {
			t.Errorf("%s: the message shows the query: %v", raw, err)
		}
	}

	// Redirects are checked hop by hop, and never from https to http.
	client := assetClient()
	from, _ := http.NewRequest(http.MethodGet, "https://assets.meshy.test/a.glb", nil)
	for raw, ok := range map[string]bool{"https://cdn.meshy.test/a.glb": true, "http://cdn.meshy.test/a.glb": false, "https://192.168.1.2/a.glb": false} {
		to, _ := http.NewRequest(http.MethodGet, raw, nil)
		if err := client.CheckRedirect(to, []*http.Request{from}); (err == nil) != ok {
			t.Errorf("redirect to %s: %v, want allowed=%v", raw, err, ok)
		}
	}
	to, _ := http.NewRequest(http.MethodGet, "https://cdn.meshy.test/a.glb", nil)
	if err := client.CheckRedirect(to, slices.Repeat([]*http.Request{from}, maxRedirects+1)); err == nil {
		t.Error("a redirect past the limit was followed")
	}
}

func TestPreflight(t *testing.T) {
	dir := outDir(t)
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "taken.glb"), nil, 0o644)
	taken := filepath.Join(t.TempDir(), "taken dir")
	os.MkdirAll(taken, 0o755)
	os.WriteFile(filepath.Join(taken, "meta.json"), nil, 0o644)

	for p, ok := range map[string]bool{
		filepath.Join(dir, "free.glb"):  true,
		filepath.Join(dir, "new dir"):   true,
		filepath.Join(dir, "taken.glb"): false,
		taken:                           false,
	} {
		if err := Preflight(p, ""); (err == nil) != ok || (err != nil && codeOf(err) != output.CodeLocalIO) {
			t.Errorf("%s: %v, want allowed=%v", p, err, ok)
		}
	}
	if err := Preflight(filepath.Join(t.TempDir(), "out"), dir); codeOf(err) != output.CodeLocalIO {
		t.Errorf("outside the workspace: %v", err)
	}
	if err := Preflight(filepath.Join(dir, ".glb"), ""); codeOf(err) != output.CodeUsage {
		t.Errorf("a file name that is only an extension: %v", err)
	}
}

// A signed link's query never reaches an error, and the next host of a
// redirect is not told the link it came from.
func TestDownloadKeepsSignedLinksPrivate(t *testing.T) {
	h := newFileHost(t)
	h.set("/o/model.glb", served{body: glbBody})
	redirect := httptest.NewServer(http.RedirectHandler(h.srv.URL+"/o/model.glb", http.StatusFound))
	t.Cleanup(redirect.Close)
	task := json.RawMessage(`{"id":"t","output":{"model_urls":{"glb":"` + redirect.URL + `/o/model.glb?X-Amz-Signature=secret"}}}`)
	if _, _, err := Download(t.Context(), Request{Task: task, Output: outDir(t)}); err != nil {
		t.Fatal(err)
	}
	for _, r := range h.reqs {
		if ref := r.Header.Get("Referer"); ref != "" {
			t.Errorf("the redirect's target got Referer %q", ref)
		}
	}

	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	task = json.RawMessage(`{"id":"t","output":{"model_urls":{"glb":"` + closed.URL + `/o/model.glb?X-Amz-Signature=secret"}}}`)
	d, _, err := Download(t.Context(), Request{Task: task, Output: outDir(t)})
	if codeOf(err) != output.CodeNetwork || strings.Contains(err.Error(), "secret") || strings.Contains(d.Files[0].Error, "secret") {
		t.Errorf("error = %v; files = %+v", err, d.Files)
	}
	task = json.RawMessage(`{"id":"t","output":{"model_urls":{"glb":"https://f.test/%zz?X-Amz-Signature=secret"}}}`)
	if _, _, err := Download(t.Context(), Request{Task: task, Output: outDir(t)}); err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("a link that does not parse: %v", err)
	}
}

// Without a sidecar a later download refuses the files this one saved, so
// the error says so and points at another path instead of a rerun.
func TestDownloadWithoutItsSidecar(t *testing.T) {
	old := writeSidecarFile
	t.Cleanup(func() { writeSidecarFile = old })
	writeSidecarFile = func(string, []byte, bool) (bool, error) { return false, errors.New("disk full") }

	for name, failing := range map[string]string{"after every file": "", "after a failed transfer": "/o/preview.png"} {
		t.Run(name, func(t *testing.T) {
			h := newFileHost(t)
			h.set("/o/model.glb", served{body: glbBody})
			h.set("/o/preview.png", served{contentType: "image/png", body: pngBytes(t)})
			if failing != "" {
				h.set(failing, served{status: http.StatusServiceUnavailable})
			}
			d, _, err := Download(t.Context(), Request{Task: h.task(glbOnly), Output: outDir(t), Rerun: "again"})
			e, ok := errors.AsType[*output.Error](err)
			if !ok || e.Recovery == nil || e.Recovery.Action != "choose_path" || d.State != StatePartial || d.MetadataPath != nil {
				t.Fatalf("error %#v, downloads %+v", err, d)
			}
			if !slices.ContainsFunc(e.Warnings, func(w output.Warning) bool {
				return w.Code == "sidecar_not_written" && strings.Contains(w.Message, "disk full")
			}) {
				t.Errorf("warnings = %v", e.Warnings)
			}
			if failing != "" && e.HTTPStatus != 503 {
				t.Errorf("the transfer's own error was lost: %v", e)
			}
		})
	}
}

// A name the content changes is checked when the file lands: the file
// there is kept, and the error names it.
func TestDownloadRefusesACorrectedNameThatIsTaken(t *testing.T) {
	h := newFileHost(t)
	h.set("/u/image_0", served{contentType: "image/png", body: pngBytes(t)})
	dir := outDir(t)
	os.MkdirAll(dir, 0o755)
	mine := filepath.Join(dir, "picture.png")
	os.WriteFile(mine, []byte("mine"), 0o644)
	d, _, err := Download(t.Context(), Request{Task: h.task(`{"id":"t","output":{"image_urls":["https://f.test/u/image_0"]}}`), Output: filepath.Join(dir, "picture.webp"), Rerun: "again"})
	e, ok := errors.AsType[*output.Error](err)
	if !ok || e.Code != output.CodeLocalIO || e.Recovery.Action != "choose_path" || filepath.Base(d.Files[0].Path) != "picture.png" {
		t.Fatalf("error %#v, files %+v", err, d.Files)
	}
	if b, _ := os.ReadFile(mine); string(b) != "mine" {
		t.Error("the file there was replaced")
	}
}

// On a volume that ignores case, the workspace may be spelled another way;
// a saved file may not: it is replaced only under the name it was saved
// by, and another spelling of it is refused, not guessed at.
func TestDownloadOnACaseInsensitiveVolume(t *testing.T) {
	ws := filepath.Join(t.TempDir(), "Work")
	os.MkdirAll(ws, 0o755)
	if _, err := os.Stat(filepath.Join(filepath.Dir(ws), "work")); err != nil {
		t.Skip("this volume tells case apart")
	}
	h := newFileHost(t)
	h.set("/o/model.glb", served{body: glbBody})
	task := h.task(`{"id":"t","output":{"model_urls":{"glb":"https://f.test/o/model.glb"}}}`)
	lower := filepath.Join(filepath.Dir(ws), "work")
	if _, _, err := Download(t.Context(), Request{Task: task, Output: filepath.Join(lower, "hero.glb"), Workspace: ws}); err != nil {
		t.Fatalf("the workspace spelled another way: %v", err)
	}
	if _, _, err := Download(t.Context(), Request{Task: task, Output: filepath.Join(ws, "hero.glb"), Workspace: ws}); err != nil {
		t.Fatalf("the same name again: %v", err)
	}
	if _, _, err := Download(t.Context(), Request{Task: task, Output: filepath.Join(ws, "Hero.glb"), Workspace: ws}); codeOf(err) != output.CodeLocalIO || !strings.Contains(err.Error(), "spell the path as the earlier download did") {
		t.Fatalf("the saved file spelled another way: %v", err)
	}
	if len(h.reqs) != 2 {
		t.Errorf("%d requests, want 2: the refused one sends none", len(h.reqs))
	}
}

// A file saved under one Unicode form, asked for under another that the
// volume takes for the same name, is refused rather than replaced.
func TestDownloadRefusesAnotherUnicodeFormOfASavedName(t *testing.T) {
	dir := outDir(t)
	os.MkdirAll(dir, 0o755)
	composed, decomposed := filepath.Join(dir, "caf\u00e9.glb"), filepath.Join(dir, "cafe\u0301.glb")
	os.WriteFile(composed, nil, 0o644)
	if _, err := os.Lstat(decomposed); err != nil {
		t.Skip("this volume keeps the two forms apart")
	}
	os.Remove(composed)
	h := newFileHost(t)
	h.set("/o/model.glb", served{body: glbBody})
	task := h.task(`{"id":"t","output":{"model_urls":{"glb":"https://f.test/o/model.glb"}}}`)
	if _, _, err := Download(t.Context(), Request{Task: task, Output: composed}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Download(t.Context(), Request{Task: task, Output: decomposed}); codeOf(err) != output.CodeLocalIO {
		t.Errorf("the other form: %v, want a refusal", err)
	}
}

// A redirect whose Location does not parse is reported without quoting it.
func TestDownloadHidesABadRedirect(t *testing.T) {
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "https://cdn.test/%zz/model.glb?X-Amz-Signature=secret")
		w.WriteHeader(http.StatusFound)
	}))
	t.Cleanup(bad.Close)
	task := json.RawMessage(`{"id":"t","output":{"model_urls":{"glb":"` + bad.URL + `/o/model.glb?X-Amz-Signature=secret"}}}`)
	d, _, err := Download(t.Context(), Request{Task: task, Output: outDir(t)})
	if err == nil || strings.Contains(err.Error(), "secret") || strings.Contains(d.Files[0].Error, "secret") {
		t.Errorf("error = %v; files = %+v", err, d.Files)
	}
}

// When the sidecar cannot be written, the same download still works where
// nothing it saved is left unrecorded.
func TestRecoveryWhenTheSidecarIsNotWritten(t *testing.T) {
	old := writeSidecarFile
	t.Cleanup(func() { writeSidecarFile = old })
	fail := false
	writeSidecarFile = func(path string, b []byte, replace bool) (bool, error) {
		if fail {
			return false, errors.New("disk full")
		}
		return old(path, b, replace)
	}
	h := newFileHost(t)
	h.set("/o/model.glb", served{body: glbBody})
	task := h.task(`{"id":"t","output":{"model_urls":{"glb":"https://f.test/o/model.glb"}}}`)

	// A task without files writes nothing but the sidecar.
	fail = true
	_, _, err := Download(t.Context(), Request{Task: json.RawMessage(analyze), Output: outDir(t), Rerun: "again"})
	if e, ok := errors.AsType[*output.Error](err); !ok || e.Recovery == nil || e.Recovery.Command != "again" {
		t.Errorf("no files saved: %#v, want the rerun", err)
	}

	// A file an earlier sidecar of the task lists is saved again.
	fail = false
	dir := outDir(t)
	if _, _, err := Download(t.Context(), Request{Task: task, Output: dir}); err != nil {
		t.Fatal(err)
	}
	fail = true
	_, _, err = Download(t.Context(), Request{Task: task, Output: dir, Rerun: "again"})
	if e, ok := errors.AsType[*output.Error](err); !ok || e.Recovery == nil || e.Recovery.Command != "again" {
		t.Errorf("the earlier sidecar lists the file: %#v, want the rerun", err)
	}
	fail = false
	if _, _, err := Download(t.Context(), Request{Task: task, Output: dir}); err != nil {
		t.Errorf("the rerun: %v", err)
	}
}

// Another name for a file the sidecar lists (a hard link, or a symbolic
// link at the listed name) is not the listed entry, and is not replaced.
func TestDownloadReplacesOnlyTheListedEntry(t *testing.T) {
	h := newFileHost(t)
	h.set("/o/model.glb", served{body: glbBody})
	task := h.task(`{"id":"t","output":{"model_urls":{"glb":"https://f.test/o/model.glb"}}}`)
	sidecar := func(dir string, listed string) {
		os.WriteFile(filepath.Join(dir, "meta.json"), []byte(`{"task":{"id":"t"},"saved_files":["`+listed+`"]}`), 0o644)
	}

	dir := outDir(t)
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "mine.glb"), []byte("mine"), 0o644)
	if err := os.Link(filepath.Join(dir, "mine.glb"), filepath.Join(dir, "model.glb")); err != nil {
		t.Skipf("no hard links here: %v", err)
	}
	sidecar(dir, "mine.glb")
	if _, _, err := Download(t.Context(), Request{Task: task, Output: dir}); codeOf(err) != output.CodeLocalIO {
		t.Errorf("a hard link to a listed file: %v", err)
	}

	if runtime.GOOS == "windows" {
		return // making symbolic links needs a privilege there
	}
	dir = outDir(t)
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "model.glb"), []byte("mine"), 0o644)
	os.Symlink("model.glb", filepath.Join(dir, "link.glb"))
	sidecar(dir, "link.glb")
	if _, _, err := Download(t.Context(), Request{Task: task, Output: dir}); codeOf(err) != output.CodeLocalIO {
		t.Errorf("the target of a listed symbolic link: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "model.glb")); string(b) != "mine" {
		t.Error("model.glb was replaced")
	}
}

// A 0.8 sidecar lists absolute paths; one that spells the directory with
// other case still lists the file, on a volume that ignores case.
func TestDownloadReadsAnOlderSidecarWithOtherCase(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "Work")
	os.MkdirAll(dir, 0o755)
	if _, err := os.Stat(filepath.Join(root, "work")); err != nil {
		t.Skip("this volume tells case apart")
	}
	h := newFileHost(t)
	h.set("/o/model.glb", served{body: glbBody})
	os.WriteFile(filepath.Join(dir, "model.glb"), []byte("old"), 0o644)
	real, _ := filepath.EvalSymlinks(dir)
	listed, _ := json.Marshal(filepath.Join(real, "model.glb"))
	os.WriteFile(filepath.Join(dir, "meta.json"), []byte(`{"task":{"id":"t"},"saved_files":[`+string(listed)+`]}`), 0o644)
	lower := filepath.Join(filepath.Dir(real), "work")
	task := h.task(`{"id":"t","output":{"model_urls":{"glb":"https://f.test/o/model.glb"}}}`)
	if _, _, err := Download(t.Context(), Request{Task: task, Output: lower}); err != nil {
		t.Errorf("rerun into the directory spelled another way: %v", err)
	}
}

// A corrected name that is a symbolic link stops the download with
// choose_path: the same download would stop there again.
func TestDownloadStopsAtACorrectedNameThatIsALink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("making symbolic links needs a privilege there")
	}
	h := newFileHost(t)
	h.set("/u/image_0", served{contentType: "image/png", body: pngBytes(t)})
	dir := outDir(t)
	os.MkdirAll(dir, 0o755)
	os.Symlink(filepath.Join(t.TempDir(), "elsewhere.png"), filepath.Join(dir, "picture.png"))
	d, _, err := Download(t.Context(), Request{Task: h.task(`{"id":"t","output":{"image_urls":["https://f.test/u/image_0"]}}`), Output: filepath.Join(dir, "picture.webp"), Rerun: "again"})
	e, ok := errors.AsType[*output.Error](err)
	if !ok || e.Recovery == nil || e.Recovery.Action != "choose_path" || filepath.Base(d.Files[0].Path) != "picture.png" {
		t.Fatalf("error %#v, files %+v", err, d.Files)
	}
}

// A path a concrete failure says is taken keeps that failure's recovery:
// another download's sidecar landing first, or a directory now at a
// corrected name an earlier download listed.
func TestRecoveryFollowsTheFailure(t *testing.T) {
	old := writeSidecarFile
	t.Cleanup(func() { writeSidecarFile = old })
	writeSidecarFile = func(path string, b []byte, replace bool) (bool, error) {
		os.WriteFile(path, []byte(`{"task":{"id":"another"}}`), 0o644)
		return old(path, b, replace)
	}
	dir := outDir(t)
	_, _, err := Download(t.Context(), Request{Task: json.RawMessage(analyze), Output: filepath.Join(dir, "report.json"), Rerun: "again"})
	if e, ok := errors.AsType[*output.Error](err); !ok || e.Recovery == nil || e.Recovery.Action != "choose_path" {
		t.Errorf("a sidecar that landed first: %#v, want choose_path", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "report_meta.json")); !strings.Contains(string(b), "another") {
		t.Error("the other download's sidecar was replaced")
	}
	writeSidecarFile = old

	h := newFileHost(t)
	h.set("/u/image_0", served{contentType: "image/png", body: pngBytes(t)})
	task := h.task(`{"id":"t","output":{"image_urls":["https://f.test/u/image_0"]}}`)
	dir = outDir(t)
	if _, _, err := Download(t.Context(), Request{Task: task, Output: filepath.Join(dir, "picture.webp")}); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(dir, "picture.png"))
	os.Mkdir(filepath.Join(dir, "picture.png"), 0o755)
	d, _, err := Download(t.Context(), Request{Task: task, Output: filepath.Join(dir, "picture.webp"), Rerun: "again"})
	e, ok := errors.AsType[*output.Error](err)
	if !ok || e.Recovery == nil || e.Recovery.Action != "choose_path" || filepath.Base(d.Files[0].Path) != "picture.png" {
		t.Fatalf("a directory at the listed corrected name: %#v, files %+v", err, d.Files)
	}
	if fi, err := os.Stat(filepath.Join(dir, "picture.png")); err != nil || !fi.IsDir() {
		t.Error("the directory was replaced")
	}
}

// On a volume without hard links each file is copied into place: it still
// replaces nothing, and a warning says it was visible while copied.
func TestDownloadOnAVolumeWithoutHardLinks(t *testing.T) {
	old := link
	t.Cleanup(func() { link = old })
	link = func(string, string) error { return &os.LinkError{Op: "link", Err: errors.ErrUnsupported} }

	h := newFileHost(t)
	h.set("/o/model.glb", served{body: glbBody})
	dir := outDir(t)
	task := h.task(`{"id":"t","output":{"model_urls":{"glb":"https://f.test/o/model.glb"}}}`)
	d, warnings, err := Download(t.Context(), Request{Task: task, Output: dir})
	if err != nil || d.State != StateCompleted {
		t.Fatalf("%v, %+v", err, d)
	}
	if b, _ := os.ReadFile(d.Files[0].Path); !bytes.Equal(b, glbBody) {
		t.Errorf("model.glb holds %q", b)
	}
	var inPlace int
	for _, w := range warnings {
		if w.Code == "written_in_place" {
			inPlace++
		}
	}
	if inPlace != 2 {
		t.Errorf("warnings = %v, want one for the file and one for the sidecar", warnings)
	}
	if left := tempFiles(t, dir); len(left) > 0 {
		t.Errorf("temporary files left: %q", left)
	}
	// Still exclusive: a file that is there is not replaced.
	os.Remove(filepath.Join(dir, "meta.json"))
	os.WriteFile(filepath.Join(dir, "model.glb"), []byte("mine"), 0o644)
	if _, _, err := Download(t.Context(), Request{Task: task, Output: dir}); codeOf(err) != output.CodeLocalIO {
		t.Errorf("over a file it did not save: %v", err)
	}
}

// A task without files saves its sidecar, under a file path as under a
// directory.
func TestDownloadOfATaskWithoutFiles(t *testing.T) {
	for _, out := range []string{"report.json", "report"} {
		dir := outDir(t)
		d, warnings, err := Download(t.Context(), Request{Task: json.RawMessage(analyze), Output: filepath.Join(dir, out)})
		if err != nil || d.State != StateCompleted || len(d.Files) != 0 || d.MetadataPath == nil {
			t.Fatalf("-o %s: %v, %+v", out, err, d)
		}
		if len(warnings) != 1 || warnings[0].Code != "no_files" {
			t.Errorf("-o %s: warnings = %v", out, warnings)
		}
		want := map[string]string{"report.json": "report_meta.json", "report": "meta.json"}[out]
		if filepath.Base(*d.MetadataPath) != want {
			t.Errorf("-o %s: sidecar %s, want %s", out, *d.MetadataPath, want)
		}
	}
}

// Without hard links, publishing still never replaces a file that appeared
// after the download checked its paths.
func TestPublishWithoutHardLinksReplacesNothing(t *testing.T) {
	old := link
	t.Cleanup(func() { link = old })
	link = func(string, string) error { return &os.LinkError{Op: "link", Err: errors.ErrUnsupported} }
	dir := t.TempDir()
	target := filepath.Join(dir, "model.glb")
	os.WriteFile(target, []byte("mine"), 0o644)
	tmp := filepath.Join(dir, ".model.glb.1.tmp")
	os.WriteFile(tmp, glbBody, 0o644)
	if _, err := publish(tmp, target, false); codeOf(err) != output.CodeLocalIO {
		t.Fatalf("publish over an existing file: %v", err)
	}
	if b, _ := os.ReadFile(target); string(b) != "mine" {
		t.Errorf("the file there now holds %q", b)
	}
	if _, err := os.Stat(tmp); err == nil {
		t.Error("the temporary file was left")
	}
}

// A corrected name spelled another way than the saved one is refused too,
// and the refusal says how to run the download again.
func TestDownloadRefusesACorrectedNameSpelledAnotherWay(t *testing.T) {
	dir := outDir(t)
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "probe"), nil, 0o644)
	if _, err := os.Stat(filepath.Join(dir, "PROBE")); err != nil {
		t.Skip("this volume tells case apart")
	}
	h := newFileHost(t)
	h.set("/u/image_0", served{contentType: "image/png", body: pngBytes(t)})
	task := h.task(`{"id":"t","output":{"image_urls":["https://f.test/u/image_0"]}}`)
	if _, _, err := Download(t.Context(), Request{Task: task, Output: filepath.Join(dir, "picture.webp")}); err != nil {
		t.Fatal(err)
	}
	_, _, err := Download(t.Context(), Request{Task: task, Output: filepath.Join(dir, "Picture.webp"), Rerun: "again"})
	e, ok := errors.AsType[*output.Error](err)
	if !ok || e.Code != output.CodeLocalIO || e.Recovery == nil || e.Recovery.Action != "choose_path" || !strings.Contains(e.Message, "spell the path as the earlier download did") {
		t.Fatalf("error %#v", err)
	}
}

// A transfer that fails while another process has put a directory at the
// sidecar's path keeps the sidecar's choose_path, with the transfer's error
// and status: the same download would stop at that directory again.
func TestPartialFailureKeepsTheSidecarsRecovery(t *testing.T) {
	h := newFileHost(t)
	h.set("/o/model.glb", served{body: glbBody})
	h.set("/o/preview.png", served{contentType: "image/png", body: pngBytes(t)})
	dir := outDir(t)
	if _, _, err := Download(t.Context(), Request{Task: h.task(glbOnly), Output: dir}); err != nil {
		t.Fatal(err)
	}
	sidecar := filepath.Join(dir, "meta.json")
	h.set("/o/preview.png", served{status: http.StatusServiceUnavailable})
	h.before = func() {
		// Once the paths were checked and before this run's first file is
		// answered, the sidecar's path is taken.
		if _, err := os.Stat(sidecar); err == nil {
			os.Remove(sidecar)
			os.Mkdir(sidecar, 0o755)
		}
	}
	_, _, err := Download(t.Context(), Request{Task: h.task(glbOnly), Output: dir, Rerun: "again"})
	e, ok := errors.AsType[*output.Error](err)
	if !ok || e.Code != output.CodeNetwork || e.HTTPStatus != 503 || e.Recovery == nil || e.Recovery.Action != "choose_path" || e.Recovery.Command != "" {
		t.Fatalf("error %#v, want network, HTTP 503 and choose_path with no command", err)
	}
	if !slices.ContainsFunc(e.Warnings, func(w output.Warning) bool { return w.Code == "sidecar_not_written" }) {
		t.Errorf("warnings = %v, want sidecar_not_written", e.Warnings)
	}
	if fi, err := os.Stat(sidecar); err != nil || !fi.IsDir() {
		t.Error("the directory at the sidecar's path was replaced")
	}
}

// A sidecar write that fails without a recovery of its own (the disk is
// full) leaves the rerun in place when every file this run saved is listed
// already: the sidecar write itself can be retried where it is.
func TestPartialFailureWithAPlainSidecarError(t *testing.T) {
	h := newFileHost(t)
	h.set("/o/model.glb", served{body: glbBody})
	h.set("/o/preview.png", served{contentType: "image/png", body: pngBytes(t)})
	dir := outDir(t)
	if _, _, err := Download(t.Context(), Request{Task: h.task(glbOnly), Output: dir}); err != nil {
		t.Fatal(err)
	}
	old := writeSidecarFile
	t.Cleanup(func() { writeSidecarFile = old })
	writeSidecarFile = func(path string, _ []byte, _ bool) (bool, error) {
		return false, pathError("write", path, errors.New("no space left on device"))
	}
	h.set("/o/preview.png", served{status: http.StatusServiceUnavailable})
	_, _, err := Download(t.Context(), Request{Task: h.task(glbOnly), Output: dir, Rerun: "again"})
	e, ok := errors.AsType[*output.Error](err)
	if !ok || e.Code != output.CodeNetwork || e.HTTPStatus != 503 || e.Recovery == nil || e.Recovery.Action != "download" || e.Recovery.Command != "again" {
		t.Fatalf("error %#v, want network, HTTP 503 and the rerun", err)
	}
}
