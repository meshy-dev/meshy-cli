package files

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// TestMissingLinks covers the outputs of each kind of task as the API sends
// them with every link but the previews left out, and as it sends them
// whole.
func TestMissingLinks(t *testing.T) {
	cases := map[string]struct {
		task         string
		withheld     bool
		wantMissings []string
	}{
		"a model task without its links": {
			task:     `{"output":{"model_urls":{},"thumbnail_url":"https://f.test/p.png","alpha_thumbnail_url":null,"texture_urls":[{"base_color":null}]}}`,
			withheld: true,
		},
		"a rig without its links, and no preview": {
			task:     `{"output":{"rigged_character_glb_url":null,"rigged_character_fbx_url":null,"basic_animations":{"walking_glb_url":null}}}`,
			withheld: true,
		},
		"an animation without its links": {
			task:     `{"output":{"animation_glb_url":null,"animation_fbx_url":null}}`,
			withheld: true,
		},
		"an image task without its links": {
			task:     `{"output":{"image_urls":[]}}`,
			withheld: true,
		},
		"a motion without its link": {
			task:     `{"output":{"motion_url":null,"motion_format":"fbx"}}`,
			withheld: true,
		},
		"previews and no file field": {
			task: `{"output":{"thumbnail_url":"https://f.test/p.png","alpha_thumbnail_url":null,"thumbnail_urls":{"front":null}}}`,
		},
		"a verdict, which has no files": {
			task: `{"output":{"printability":{"ok":true},"issues":[]}}`,
		},
		"a model task with its links": {
			task: `{"input":{"target_formats":["glb"]},"output":{"model_urls":{"glb":"https://f.test/m.glb"},"thumbnail_url":"https://f.test/p.png"}}`,
		},
		"a model task without a format it was asked for": {
			task:         `{"input":{"target_formats":["GLB","fbx","fbx"]},"output":{"model_urls":{"glb":"https://f.test/m.glb"}}}`,
			wantMissings: []string{"fbx"},
		},
		"a rig, which has no target formats": {
			task: `{"output":{"rigged_character_glb_url":"https://f.test/r.glb"}}`,
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			assets, err := Assets(json.RawMessage(c.task))
			if err != nil {
				t.Fatal(err)
			}
			withheld, formats := missingLinks(json.RawMessage(c.task), assets)
			if withheld != c.withheld || !slices.Equal(formats, c.wantMissings) {
				t.Errorf("missingLinks = %v, %q; want %v, %q", withheld, formats, c.withheld, c.wantMissings)
			}
		})
	}
}

// A download of a task whose links were left out fetches and writes
// nothing, and its error wraps ErrLinksWithheld; one missing a format it was
// asked for refuses the default selection only.
func TestDownloadRefusesMissingLinks(t *testing.T) {
	withheld := json.RawMessage(`{"id":"t1","output":{"model_urls":{},"thumbnail_url":"https://f.test/p.png"}}`)
	for _, r := range []Request{
		{Output: "out"},
		{Output: "out", All: true},
		{Output: "out", Keys: []string{"thumbnail_url"}},
		{Output: "p.png"},
	} {
		root := t.TempDir()
		r.Task, r.Output, r.Client = withheld, filepath.Join(root, r.Output), refusingClient(t)
		d, _, err := Download(t.Context(), r)
		e, ok := errors.AsType[*output.Error](err)
		if d != nil || !ok || e.Code != output.CodeServer || !errors.Is(err, ErrLinksWithheld) || e.Hint != WithheldHint {
			t.Errorf("%+v: Download = %v, %v", r, d, err)
		}
		if entries, _ := os.ReadDir(root); len(entries) > 0 {
			t.Errorf("%+v: wrote %v", r, entries)
		}
	}

	short := json.RawMessage(`{"id":"t2","input":{"target_formats":["glb","obj"]},"output":{"model_urls":{"glb":"https://f.test/m.glb"}}}`)
	_, _, err := Download(t.Context(), Request{Task: short, Output: filepath.Join(t.TempDir(), "out"), Client: refusingClient(t)})
	if e, ok := errors.AsType[*output.Error](err); !ok || e.Code != output.CodeServer || errors.Is(err, ErrLinksWithheld) ||
		e.Message != "the API sent no link to the obj that task t2 was asked to produce (nothing was downloaded)" {
		t.Errorf("default selection without obj: %v", err)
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
