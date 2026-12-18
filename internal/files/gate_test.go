package files

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// Outputs as the API sends them with every link but the previews left out.
const (
	withheldModel = `{"id":"t1","type":"image-to-3d","output":{"model_urls":{},"thumbnail_url":"https://f.test/o/preview.png","alpha_thumbnail_url":null,"texture_urls":[{"base_color":null}]}}`
	withheldRig   = `{"id":"t1","type":"rigging","output":{"rigged_character_glb_url":null,"rigged_character_fbx_url":null,` +
		`"basic_animations":{"walking_glb_url":null,"walking_fbx_url":null,"running_glb_url":null,"walking_armature_glb_url":null}}}`
	withheldAnimation = `{"id":"t1","type":"animations","output":{"animation_glb_url":null,"animation_fbx_url":null}}`
)

// gate is a Request.Link that records what it was asked and answers with
// the link of /o/<format> on the host, or with err.
type gate struct {
	host  *fileHost
	asked []string
	err   error
	// refuse answers an ask for this format with err; "" refuses every ask.
	refuse string
}

func (g *gate) link(_ context.Context, format, animation string) (string, error) {
	ask := format
	if animation != "" {
		ask += " " + animation
	}
	g.asked = append(g.asked, ask)
	if g.err != nil && (g.refuse == "" || g.refuse == format) {
		return "", g.err
	}
	return g.host.srv.URL + "/o/file." + format, nil
}

func gateHost(t *testing.T) *fileHost {
	h := newFileHost(t)
	h.set("/o/file.glb", served{contentType: "model/gltf-binary", body: glbBody})
	h.set("/o/file.fbx", served{body: []byte("Kaydara FBX Binary")})
	h.set("/o/file.stl", served{body: []byte("solid m\nendsolid m\n")})
	h.set("/o/file.3mf", served{body: []byte("PK\x03\x04 3mf")})
	h.set("/o/file.obj", served{body: []byte("PK\x03\x04 obj, mtl and textures")})
	h.set("/o/preview.png", served{contentType: "image/png", body: pngBytes(t)})
	return h
}

func savedNames(d *Downloads) []string {
	var names []string
	for _, f := range d.Files {
		names = append(names, filepath.Base(f.Path))
	}
	return names
}

// A task whose links were left out is saved through Request.Link: the file
// the request names, in the format it names, or the GLB; the link is asked
// for once per file, before the previews are fetched.
func TestDownloadAsksForTheLinksLeftOut(t *testing.T) {
	for name, c := range map[string]struct {
		task  string
		r     Request
		asked []string
		saved []string
	}{
		"a directory gets the GLB and the preview": {withheldModel, Request{Output: "out"}, []string{"glb"}, []string{"model.glb", "thumbnail.png"}},
		"a file path names the format":             {withheldModel, Request{Output: "chest.fbx"}, []string{"fbx"}, []string{"chest.fbx"}},
		"a format that is a ZIP itself":            {withheldModel, Request{Output: "chest.3mf"}, []string{"3mf"}, []string{"chest.3mf"}},
		"--asset names files": {withheldModel, Request{Output: "out", Keys: []string{"model_urls.stl", "model_urls.glb", "model_urls.stl"}},
			[]string{"stl", "glb"}, []string{"model.stl", "model.glb"}},
		"--asset with a preview":            {withheldModel, Request{Output: "out", Keys: []string{"thumbnail_url", "model_urls.glb"}}, []string{"glb"}, []string{"thumbnail.png", "model.glb"}},
		"a rig gets the character":          {withheldRig, Request{Output: "out"}, []string{"glb"}, []string{"rigged_character.glb"}},
		"a rig as FBX":                      {withheldRig, Request{Output: "hero.fbx"}, []string{"fbx"}, []string{"hero.fbx"}},
		"a clip of a rig names its action":  {withheldRig, Request{Output: "out", Keys: []string{"basic_animations.running_glb_url"}}, []string{"glb running"}, []string{"running.glb"}},
		"a walking clip as FBX":             {withheldRig, Request{Output: "out", Keys: []string{"basic_animations.walking_fbx_url"}}, []string{"fbx walking"}, []string{"walking.fbx"}},
		"an animation gets its GLB":         {withheldAnimation, Request{Output: "out"}, []string{"glb"}, []string{"animation.glb"}},
		"an animation as FBX, by file path": {withheldAnimation, Request{Output: "wave.fbx"}, []string{"fbx"}, []string{"wave.fbx"}},
	} {
		t.Run(name, func(t *testing.T) {
			h := gateHost(t)
			g := &gate{host: h}
			root := t.TempDir()
			r := c.r
			r.Task, r.Output, r.Link, r.Rerun = h.task(c.task), filepath.Join(root, r.Output), g.link, "again"
			d, warnings, err := Download(t.Context(), r)
			if err != nil {
				t.Fatal(err)
			}
			if d.State != StateCompleted || len(warnings) != 0 || !slices.Equal(g.asked, c.asked) || !slices.Equal(savedNames(d), c.saved) {
				t.Errorf("state %s, warnings %v, asked %q, saved %q; want asked %q, saved %q", d.State, warnings, g.asked, savedNames(d), c.asked, c.saved)
			}
			// The file with the link asked for is fetched first.
			if len(h.reqs) == 0 || (len(c.saved) > 1 && c.r.Keys == nil && h.reqs[0].URL.Path == "/o/preview.png") {
				t.Errorf("requests %v", h.reqs)
			}
			if d.MetadataPath == nil {
				t.Fatal("no sidecar")
			}
			if sc := readSidecarFile(t, *d.MetadataPath); !slices.Equal(sc.SavedFiles, c.saved) && !slices.Equal(sc.SavedFiles, sorted(c.saved)) {
				t.Errorf("sidecar lists %q, want %q", sc.SavedFiles, c.saved)
			}
			// The same download again replaces what the sidecar lists.
			g.asked = nil
			if _, _, err := Download(t.Context(), r); err != nil || !slices.Equal(g.asked, c.asked) {
				t.Errorf("the same download again: %v, asked %q", err, g.asked)
			}
		})
	}
}

func sorted(s []string) []string {
	out := slices.Clone(s)
	slices.Sort(out)
	return out
}

// --all gets the one format too, and says how to name another.
func TestDownloadAllOfATaskWhoseLinksWereLeftOut(t *testing.T) {
	h := gateHost(t)
	g := &gate{host: h}
	d, warnings, err := Download(t.Context(), Request{Task: h.task(withheldModel), Output: filepath.Join(t.TempDir(), "out"), All: true, Link: g.link})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(g.asked, []string{"glb"}) || !slices.Equal(savedNames(d), []string{"model.glb", "thumbnail.png"}) ||
		len(warnings) != 1 || warnings[0].Code != "formats_on_request" || !strings.Contains(warnings[0].Message, "--asset model_urls.fbx") {
		t.Errorf("asked %q, saved %q, warnings %v", g.asked, savedNames(d), warnings)
	}
}

// A format the download operation sends as a ZIP of the model and the files
// it needs is saved as a ZIP, with a warning; a format that is a ZIP itself
// keeps its name.
func TestDownloadSavesABundleAsAZip(t *testing.T) {
	h := gateHost(t)
	g := &gate{host: h}
	for _, out := range []string{"out", "chest.obj"} {
		root := t.TempDir()
		r := Request{Task: h.task(withheldModel), Output: filepath.Join(root, out), Link: g.link, Rerun: "again"}
		want := "chest.obj.zip"
		if out == "out" {
			r.Keys, want = []string{"model_urls.obj"}, "model.obj.zip"
		}
		d, warnings, err := Download(t.Context(), r)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(savedNames(d), []string{want}) || len(warnings) != 1 || warnings[0].Code != "saved_as_zip" {
			t.Errorf("-o %s: saved %q, warnings %v; want %s and saved_as_zip", out, savedNames(d), warnings, want)
		}
		if sc := readSidecarFile(t, *d.MetadataPath); !slices.Equal(sc.SavedFiles, []string{want}) {
			t.Errorf("-o %s: sidecar lists %q", out, sc.SavedFiles)
		}
		// The same download again replaces the ZIP the sidecar lists.
		if _, _, err := Download(t.Context(), r); err != nil {
			t.Errorf("-o %s again: %v", out, err)
		}
	}
	// A link the task came with is never taken for a bundle.
	linked := `{"id":"t1","output":{"model_urls":{"obj":"https://f.test/o/file.obj"}}}`
	d, warnings, err := Download(t.Context(), Request{Task: h.task(linked), Output: filepath.Join(t.TempDir(), "out"), Link: g.link})
	if err != nil || !slices.Equal(savedNames(d), []string{"model.obj"}) || len(warnings) != 0 {
		t.Errorf("a linked OBJ: %v, saved %q, warnings %v", err, savedNames(d), warnings)
	}
}

// A refusal of the link stops the download before anything is fetched or
// written; a task the operation does not serve is refused as one whose
// links were left out, as is a file the operation does not hand out.
func TestDownloadStopsWhenTheLinkIsRefused(t *testing.T) {
	const rerun = "meshy download t1 -o /x/out"
	refusal := &output.Error{Code: output.CodeCredit, Message: "the plan does not download this file"}
	h := gateHost(t)
	for name, c := range map[string]struct {
		err      error
		r        Request
		withheld bool
		asked    int
	}{
		"refused for the plan":                   {refusal, Request{Output: "out"}, false, 1},
		"refused for the plan, one file":         {refusal, Request{Output: "m.glb"}, false, 1},
		"refused before a second link":           {refusal, Request{Output: "out", Keys: []string{"model_urls.glb", "model_urls.fbx"}}, false, 1},
		"no download operation":                  {ErrNoGate, Request{Output: "out"}, true, 1},
		"no download operation, wrapped":         {errors.Join(errors.New("404"), ErrNoGate), Request{Output: "m.fbx"}, true, 1},
		"a texture is not handed out":            {nil, Request{Output: "out", Keys: []string{"texture_urls.0.base_color"}}, true, 0},
		"a format the operation has no name for": {nil, Request{Output: "m.ply"}, true, 0},
		"a format of another kind of file":       {nil, Request{Output: "out", Keys: []string{"rigged_character_glb_url"}}, true, 0},
		// The first link was given; the refusal of the second still stops
		// the download before anything is fetched.
		"the second link refused": {refusal, Request{Output: "out", Keys: []string{"model_urls.glb", "model_urls.fbx"}}, false, 2},
	} {
		t.Run(name, func(t *testing.T) {
			g := &gate{host: h, err: c.err}
			if name == "the second link refused" {
				g.refuse = "fbx"
			}
			root := t.TempDir()
			r := c.r
			r.Task, r.Output, r.Link, r.Rerun, r.Client = h.task(withheldModel), filepath.Join(root, r.Output), g.link, rerun, refusingClient(t)
			d, _, err := Download(t.Context(), r)
			if d != nil || err == nil || len(g.asked) != c.asked || errors.Is(err, ErrLinksWithheld) != c.withheld {
				t.Errorf("Download = %v, %v, asked %q; want an error, withheld %v, %d asks", d, err, g.asked, c.withheld, c.asked)
			}
			if !c.withheld && !errors.Is(err, error(refusal)) {
				t.Errorf("the error %v is not the refusal", err)
			}
			if c.withheld {
				if e, ok := errors.AsType[*output.Error](err); !ok || !strings.HasSuffix(e.Hint, "with: "+rerun) {
					t.Errorf("the error does not save the task's files again: %#v", err)
				}
			}
			if entries, _ := os.ReadDir(root); len(entries) > 0 {
				t.Errorf("wrote %v", entries)
			}
		})
	}
}

// A path in the way is refused before the link is asked for: a link asked
// for counts as a download.
func TestDownloadChecksPathsBeforeAskingForALink(t *testing.T) {
	h := gateHost(t)
	g := &gate{host: h}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "model.glb"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err := Download(t.Context(), Request{Task: h.task(withheldModel), Output: root, Link: g.link})
	if codeOf(err) != output.CodeLocalIO || len(g.asked) != 0 {
		t.Errorf("Download = %v, asked %q; want a path error and no link asked for", err, g.asked)
	}
}

// A directory that cannot be made, because it or a path above it is a file,
// is refused before a link is asked for.
func TestDownloadAsksForNoLinkIntoAFile(t *testing.T) {
	h := gateHost(t)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "taken"), []byte("a file"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, out := range []string{"taken", filepath.Join("taken", "out"), filepath.Join("taken", "deep", "m.glb")} {
		g := &gate{host: h}
		d, _, err := Download(t.Context(), Request{Task: h.task(withheldModel), Output: filepath.Join(root, out), Link: g.link, Client: refusingClient(t)})
		if d != nil || codeOf(err) != output.CodeLocalIO || len(g.asked) != 0 {
			t.Errorf("-o %s: Download = %v, %v, asked %q; want a path error and no link asked for", out, d, err, g.asked)
		}
	}
}

// A file the operation cannot be asked for (the armature of a clip, a clip
// at another frame rate) keeps the error of links left out, alone or named
// with a file that can be asked for, in either order: nothing is asked.
func TestDownloadRefusesAFileThatCannotBeAskedFor(t *testing.T) {
	h := gateHost(t)
	const armature, walking = "basic_animations.walking_armature_glb_url", "basic_animations.walking_glb_url"
	for name, c := range map[string]struct {
		task string
		keys []string
	}{
		"alone":                        {withheldRig, []string{armature}},
		"after a file that can be":     {withheldRig, []string{walking, armature}},
		"before a file that can be":    {withheldRig, []string{armature, walking}},
		"an animation at another rate": {withheldAnimation, []string{"animation_fbx_url", "processed_animation_fps_fbx_url"}},
		"a texture with the model":     {withheldModel, []string{"model_urls.glb", "texture_urls.0.base_color"}},
	} {
		g := &gate{host: h}
		root := t.TempDir()
		d, _, err := Download(t.Context(), Request{Task: h.task(c.task), Output: filepath.Join(root, "out"), Keys: c.keys, Link: g.link, Client: refusingClient(t), Rerun: "again"})
		e, _ := errors.AsType[*output.Error](err)
		if d != nil || !errors.Is(err, ErrLinksWithheld) || e == nil || e.Code != output.CodeServer || len(g.asked) != 0 {
			t.Errorf("%s: Download = %v, %v, asked %q; want the error of links left out and no ask", name, d, err, g.asked)
		}
		if entries, _ := os.ReadDir(root); len(entries) > 0 {
			t.Errorf("%s: wrote %v", name, entries)
		}
	}
}

// Without Request.Link, and for a task that came with its links, nothing is
// asked for.
// A file that can be asked for, named with a path it cannot be saved at,
// is a usage error as it is for a task that came with its links: the links
// left out are not why the command fails.
func TestDownloadKeepsTheUsageErrorOfAFileThatCanBeAskedFor(t *testing.T) {
	h := gateHost(t)
	for name, c := range map[string]struct {
		task, file string
		keys       []string
		want       string
	}{
		"a path of another format": {withheldAnimation, "hero.glb", []string{"animation_fbx_url"}, "give a path ending in .fbx, or a directory"},
		"two files into one file":  {withheldRig, "hero.glb", []string{"rigged_character_glb_url", "basic_animations.walking_glb_url"}, "give a directory to -o"},
		"a preview and the model":  {withheldModel, "hero.glb", []string{"thumbnail_url", "model_urls.glb"}, "give a directory to -o"},
	} {
		g := &gate{host: h}
		root := t.TempDir()
		d, _, err := Download(t.Context(), Request{Task: h.task(c.task), Output: filepath.Join(root, c.file), Keys: c.keys, Link: g.link, Client: refusingClient(t), Rerun: "again"})
		e, _ := errors.AsType[*output.Error](err)
		if d != nil || errors.Is(err, ErrLinksWithheld) || e == nil || e.Code != output.CodeUsage || !strings.Contains(e.Message, c.want) || len(g.asked) != 0 {
			t.Errorf("%s: Download = %v, %v, asked %q; want a usage error with %q and no ask", name, d, err, g.asked, c.want)
		}
		if entries, _ := os.ReadDir(root); len(entries) > 0 {
			t.Errorf("%s: wrote %v", name, entries)
		}
	}
}

func TestDownloadAsksForNoLinkItHas(t *testing.T) {
	h := gateHost(t)
	g := &gate{host: h}
	linked := `{"id":"t1","output":{"model_urls":{"glb":"https://f.test/o/file.glb"},"thumbnail_url":"https://f.test/o/preview.png"}}`
	d, _, err := Download(t.Context(), Request{Task: h.task(linked), Output: filepath.Join(t.TempDir(), "out"), Link: g.link})
	if err != nil || len(g.asked) != 0 || !slices.Equal(savedNames(d), []string{"model.glb", "thumbnail.png"}) {
		t.Errorf("a task with its links: %v, asked %q, saved %q", err, g.asked, savedNames(d))
	}
	// A depth map relief has a file, so its empty model_urls is not a link left out.
	relief := `{"id":"t1","input":{"target_formats":["glb"]},"output":{"model_urls":{},"depth_map_url":"https://f.test/o/preview.png"}}`
	if _, _, err := Download(t.Context(), Request{Task: h.task(relief), Output: filepath.Join(t.TempDir(), "out"), Link: g.link}); err != nil || len(g.asked) != 0 {
		t.Errorf("a depth map relief: %v, asked %q", err, g.asked)
	}
}

func TestWithheldFields(t *testing.T) {
	for name, c := range map[string]struct {
		task  string
		model bool
		keys  []string
	}{
		"a model": {withheldModel, true, nil},
		// The armature alone is a file the operation cannot be asked for.
		"a rig":        {withheldRig, false, []string{"basic_animations.running_glb_url", "basic_animations.walking_fbx_url", "basic_animations.walking_glb_url", "rigged_character_fbx_url", "rigged_character_glb_url"}},
		"animation":    {withheldAnimation, false, []string{"animation_fbx_url", "animation_glb_url"}},
		"a motion":     {`{"output":{"motion_url":null,"motion_format":"fbx"}}`, false, nil},
		"images":       {`{"output":{"image_urls":[]}}`, false, nil},
		"a linked rig": {`{"output":{"rigged_character_glb_url":"https://f.test/r.glb","rigged_character_fbx_url":null}}`, false, []string{"rigged_character_fbx_url"}},
		"no output":    {`{}`, false, nil},
	} {
		f := withheldFieldsOf(json.RawMessage(c.task))
		if f.model != c.model || !slices.Equal(f.keys, c.keys) {
			t.Errorf("%s: model %v, keys %q; want %v, %q", name, f.model, f.keys, c.model, c.keys)
		}
	}
}
