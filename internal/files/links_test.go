package files

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// TestLinksWithheld covers the outputs of each kind of task as the API sends
// them with every link but the previews left out, and as it sends them
// whole.
func TestLinksWithheld(t *testing.T) {
	cases := map[string]struct {
		task     string
		withheld bool
	}{
		"a model task without its links": {
			`{"output":{"model_urls":{},"thumbnail_url":"https://f.test/p.png","alpha_thumbnail_url":null,"texture_urls":[{"base_color":null}]}}`, true},
		"a rig without its links, and no preview": {
			`{"output":{"rigged_character_glb_url":null,"rigged_character_fbx_url":null,"basic_animations":{"walking_glb_url":null}}}`, true},
		"an animation without its links":  {`{"output":{"animation_glb_url":null,"animation_fbx_url":null}}`, true},
		"an image task without its links": {`{"output":{"image_urls":[]}}`, true},
		"a motion without its link":       {`{"output":{"motion_url":null,"motion_format":"fbx"}}`, true},
		"previews and no file field":      {`{"output":{"thumbnail_url":"https://f.test/p.png","alpha_thumbnail_url":null,"thumbnail_urls":{"front":null}}}`, false},
		"a verdict, which has no files":   {`{"output":{"printability":{"ok":true},"issues":[]}}`, false},
		"a model task with its links":     {`{"output":{"model_urls":{"glb":"https://f.test/m.glb"},"thumbnail_url":"https://f.test/p.png"}}`, false},
		"a rig with its links":            {`{"output":{"rigged_character_glb_url":"https://f.test/r.glb"}}`, false},
		// A relief asked for its depth map alone keeps the formats of its
		// request, which it does not produce: its depth map is its file.
		"a depth map relief": {
			`{"input":{"target_formats":["glb"]},"output":{"model_urls":{},"depth_map_url":"https://f.test/d.png","thumbnail_url":"https://f.test/p.png"}}`, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			assets, err := Assets(json.RawMessage(c.task))
			if err != nil {
				t.Fatal(err)
			}
			if got := linksWithheld(json.RawMessage(c.task), assets); got != c.withheld {
				t.Errorf("linksWithheld = %v, want %v", got, c.withheld)
			}
		})
	}
}

// A download of a task whose links were left out fetches and writes
// nothing, unless an explicit selection (--asset, or a file path) found a
// file among the links that came, such as the preview. The error wraps
// ErrLinksWithheld, names the previews only when they came, and saves the
// same task again in its hint.
func TestDownloadRefusesWithheldLinks(t *testing.T) {
	const rerun = "meshy tasks get t1 -o /x/out"
	refused := []Request{
		{Output: "out"},
		{Output: "out", All: true},
		{Output: "out", Keys: []string{"model_urls.glb"}},
		{Output: "m.glb"},
	}
	for name, c := range map[string]struct {
		task, message string
		requests      []Request
	}{
		"with previews": {`{"id":"t1","output":{"model_urls":{},"thumbnail_url":"https://f.test/p.png"}}`,
			"the API sent no link to the files of task t1, only to its previews (nothing was downloaded)", refused},
		"without previews": {`{"id":"t1","output":{"animation_glb_url":null}}`,
			"the API sent no link to the files of task t1 (nothing was downloaded)",
			append(slices.Clone(refused), Request{Output: "out", Keys: []string{"thumbnail_url"}}, Request{Output: "p.png"})},
		// Previews alone, named into one file: no file is there to ask for,
		// so the error stays the one of links left out.
		"two previews into one file": {`{"id":"t1","output":{"model_urls":{},"thumbnail_url":"https://f.test/p.png","alpha_thumbnail_url":"https://f.test/a.png"}}`,
			"the API sent no link to the files of task t1, only to its previews (nothing was downloaded)",
			[]Request{{Output: "p.png", Keys: []string{"thumbnail_url", "alpha_thumbnail_url"}}}},
	} {
		for _, r := range c.requests {
			root := t.TempDir()
			r.Task, r.Output, r.Client, r.Rerun = json.RawMessage(c.task), filepath.Join(root, r.Output), refusingClient(t), rerun
			d, _, err := Download(t.Context(), r)
			e, ok := errors.AsType[*output.Error](err)
			if d != nil || !ok || e.Code != output.CodeServer || !errors.Is(err, ErrLinksWithheld) || e.Message != c.message ||
				e.Hint != WithheldCauses+". Once the credential this command used can download them, save the files of task t1 with: "+rerun {
				t.Errorf("%s, %+v: Download = %v, %#v", name, r, d, err)
			}
			if entries, _ := os.ReadDir(root); len(entries) > 0 {
				t.Errorf("%s, %+v: wrote %v", name, r, entries)
			}
		}
	}
	// Without a command to save the files again, the hint stops at the causes.
	_, _, err := Download(t.Context(), Request{Task: json.RawMessage(`{"id":"t1","output":{"model_urls":{}}}`),
		Output: filepath.Join(t.TempDir(), "out"), Client: refusingClient(t)})
	const causes = "The API leaves out the links to a task's files for a credential without the permission to download them (asset:file:download), " +
		"such as an API key created without it, and for some tasks whose files only the Meshy website hands out."
	if e, ok := errors.AsType[*output.Error](err); !ok || e.Hint != causes {
		t.Errorf("without a rerun: %#v", err)
	}
}

// A path the download refuses stays a path error on a task whose links
// were left out, whether the selection found the preview or not.
func TestWithheldLinksKeepPathErrors(t *testing.T) {
	const task = `{"id":"t1","output":{"model_urls":{},"thumbnail_url":"https://f.test/p.png"}}`
	for _, r := range []Request{
		{Output: "p.png"},
		{Output: "out", Keys: []string{"thumbnail_url"}},
		{Output: "out"},
	} {
		outside := t.TempDir()
		r.Task, r.Output, r.Workspace, r.Client = json.RawMessage(task), filepath.Join(outside, r.Output), t.TempDir(), refusingClient(t)
		_, _, err := Download(t.Context(), r)
		if e, ok := errors.AsType[*output.Error](err); !ok || e.Code != output.CodeLocalIO || errors.Is(err, ErrLinksWithheld) {
			t.Errorf("%+v outside the workspace: %#v", r, err)
		}
	}
}

// A directory with a path the download would write taken, by another
// task's sidecar or by a file no sidecar lists, is refused as taken before
// the task's links are found left out: the save the withheld error suggests
// would stop there. A file path that finds nothing still gets the withheld
// error.
func TestWithheldLinksKeepTakenPaths(t *testing.T) {
	const (
		withPreview = `{"id":"t1","output":{"model_urls":{},"thumbnail_url":"https://f.test/p.png"}}`
		noPreview   = `{"id":"t1","output":{"image_urls":[]}}`
		otherTask   = `{"task":{"id":"other"},"saved_files":["model.glb"]}`
	)
	cases := map[string]struct{ task, name, content string }{
		"another task's sidecar":                   {withPreview, "meta.json", otherTask},
		"a preview no sidecar lists":               {withPreview, "thumbnail.png", "an earlier preview"},
		"another task's sidecar, with no previews": {noPreview, "meta.json", otherTask},
	}
	for name, c := range cases {
		for _, all := range []bool{false, true} {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			taken := filepath.Join(dir, c.name)
			if err := os.WriteFile(taken, []byte(c.content), 0o644); err != nil {
				t.Fatal(err)
			}
			_, warnings, err := Download(t.Context(), Request{Task: json.RawMessage(c.task), Output: dir, All: all, Client: refusingClient(t)})
			e, ok := errors.AsType[*output.Error](err)
			if !ok || e.Code != output.CodeLocalIO || errors.Is(err, ErrLinksWithheld) ||
				!strings.HasPrefix(e.Message, "refusing to overwrite "+taken+", which no earlier download of task t1 saved") ||
				e.Recovery == nil || e.Recovery.Action != "choose_path" || len(warnings) > 0 {
				t.Errorf("%s, all=%v: %#v, warnings %v", name, all, err, warnings)
			}
		}
	}

	// An extra preview is saved, and so checked, only with --all.
	const twoPreviews = `{"id":"t1","output":{"model_urls":{},"thumbnail_url":"https://f.test/p.png","alpha_thumbnail_url":"https://f.test/a.png"}}`
	for _, all := range []bool{false, true} {
		dir, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		taken := filepath.Join(dir, "thumbnail_alpha.png")
		if err := os.WriteFile(taken, []byte("an earlier preview"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, _, err = Download(t.Context(), Request{Task: json.RawMessage(twoPreviews), Output: dir, All: all, Client: refusingClient(t)})
		e, _ := errors.AsType[*output.Error](err)
		switch {
		case !all && !errors.Is(err, ErrLinksWithheld):
			t.Errorf("an extra preview taken, without --all: %v, want the withheld error", err)
		case all && (e == nil || e.Code != output.CodeLocalIO || errors.Is(err, ErrLinksWithheld) ||
			!strings.HasPrefix(e.Message, "refusing to overwrite "+taken+", which no earlier download of task t1 saved") ||
			e.Recovery == nil || e.Recovery.Action != "choose_path"):
			t.Errorf("an extra preview taken, with --all: %#v, want it refused as taken", err)
		}
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "scene_meta.json"), []byte(otherTask), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err := Download(t.Context(), Request{Task: json.RawMessage(noPreview), Output: filepath.Join(dir, "scene.png"), Client: refusingClient(t)})
	if !errors.Is(err, ErrLinksWithheld) {
		t.Errorf("-o scene.png, which finds nothing, next to another task's sidecar: %v, want the withheld error", err)
	}
}

// The preview of a task whose other links were left out is still saved
// when it is asked for by name or by a file path.
func TestDownloadSavesAPreviewAskedFor(t *testing.T) {
	const task = `{"id":"t1","output":{"model_urls":{},"thumbnail_url":"https://f.test/p.png"}}`
	served := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://f.test/p.png" {
			t.Errorf("fetched %s", r.URL)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"image/png"}},
			Body: io.NopCloser(strings.NewReader("\x89PNG preview")), Request: r}, nil
	})}
	for _, r := range []Request{
		{Output: "out", Keys: []string{"thumbnail_url"}},
		{Output: "p.png"},
	} {
		root := t.TempDir()
		r.Task, r.Output, r.Client = json.RawMessage(task), filepath.Join(root, r.Output), served
		d, _, err := Download(t.Context(), r)
		if err != nil || d == nil || len(d.Files) != 1 {
			t.Fatalf("%+v: Download = %+v, %v", r, d, err)
		}
		if b, err := os.ReadFile(d.Files[0].Path); err != nil || string(b) != "\x89PNG preview" {
			t.Errorf("%+v: saved %q, %v", r, b, err)
		}
	}
}

// refusingClient fails the test on any request: a refused download fetches
// nothing.
func refusingClient(t *testing.T) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		t.Errorf("fetched %s", r.URL)
		return nil, errors.New("no request expected")
	})}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
