package files

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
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
// nothing, whatever it asks for, and its error wraps ErrLinksWithheld,
// names the previews only when they came, and saves the same task again in
// its hint.
func TestDownloadRefusesWithheldLinks(t *testing.T) {
	const rerun = "meshy tasks get t1 -o /x/out"
	for name, c := range map[string]struct {
		task, message string
	}{
		"with previews": {`{"id":"t1","output":{"model_urls":{},"thumbnail_url":"https://f.test/p.png"}}`,
			"the API sent no link to the files of task t1, only to its previews (nothing was downloaded)"},
		"without previews": {`{"id":"t1","output":{"animation_glb_url":null}}`,
			"the API sent no link to the files of task t1 (nothing was downloaded)"},
	} {
		for _, r := range []Request{
			{Output: "out"},
			{Output: "out", All: true},
			{Output: "out", Keys: []string{"thumbnail_url"}},
			{Output: "p.png"},
		} {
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
