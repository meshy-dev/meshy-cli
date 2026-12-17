package files

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// ErrNoGate is what Request.Link returns when the API's download operation
// does not serve the task: an API without the operation, or a task it hands
// no file of. The download is then refused as one whose links were left
// out (ErrLinksWithheld).
var ErrNoGate = errors.New("the API's download operation does not serve this task")

// gateFormats are the model formats the download operation is asked for.
// Which of them a task downloads as is the API's to say.
var gateFormats = []string{"glb", "fbx", "obj", "usdz", "stl", "3mf", "blend"}

// gateKeys are the rig and animation fields the download operation hands
// out: the rigged character, its walking and running clips, and an
// animation, each as GLB or FBX. The operation has no way to ask for the
// other files such a task lists (an armature alone, a clip at another frame
// rate), so those are never asked for.
var gateKeys = []string{
	"rigged_character_glb_url", "rigged_character_fbx_url",
	"basic_animations.walking_glb_url", "basic_animations.walking_fbx_url",
	"basic_animations.running_glb_url", "basic_animations.running_fbx_url",
	"animation_glb_url", "animation_fbx_url",
}

// zipFormats are the formats whose file is itself a ZIP archive.
var zipFormats = map[string]bool{"usdz": true, "3mf": true}

// bundled reports whether head starts a ZIP archive sent in place of a file
// in format, which is none itself: the model with the files it needs.
func bundled(format string, head []byte) bool {
	return !zipFormats[format] && bytes.HasPrefix(head, []byte("PK\x03\x04"))
}

// withheldFields are the files a task's output names without a link that
// the download operation hands out: the model, in a format to ask for, when
// the output has a model_urls, and the gateKeys it lists with no link.
type withheldFields struct {
	model bool
	keys  []string
}

func withheldFieldsOf(task json.RawMessage) withheldFields {
	var t struct {
		Output map[string]json.RawMessage `json:"output"`
	}
	// A task the caller already read; an output that does not decode names
	// no file.
	_ = json.Unmarshal(task, &t)
	var f withheldFields
	var models map[string]json.RawMessage
	f.model = json.Unmarshal(t.Output["model_urls"], &models) == nil && models != nil
	var walk func(fields map[string]json.RawMessage, at []string)
	walk = func(fields map[string]json.RawMessage, at []string) {
		names := make([]string, 0, len(fields))
		for k := range fields {
			names = append(names, k)
		}
		slices.Sort(names)
		for _, k := range names {
			here := append(slices.Clone(at), k)
			var nested map[string]json.RawMessage
			if json.Unmarshal(fields[k], &nested) == nil && nested != nil {
				if len(at) == 0 && k == "basic_animations" {
					walk(nested, here)
				}
				continue
			}
			var link string
			if json.Unmarshal(fields[k], &link) == nil && link != "" {
				continue
			}
			if key := strings.Join(here, "."); slices.Contains(gateKeys, key) {
				f.keys = append(f.keys, key)
			}
		}
	}
	walk(t.Output, nil)
	return f
}

// asset is the file key names, when the download operation hands it out.
func (f withheldFields) asset(key string) (Asset, bool) {
	at := strings.Split(key, ".")
	switch {
	case f.model && len(at) == 2 && at[0] == "model_urls" && slices.Contains(gateFormats, at[1]):
	case slices.Contains(f.keys, key):
	default:
		return Asset{}, false
	}
	a := classify(at, "", "")
	a.gated = true
	return a, true
}

// primary is the file -o saves without being told which: the GLB of the
// model, of the rigged character or of the animation.
func (f withheldFields) primary() (Asset, bool) {
	return f.inFormat("glb")
}

// inFormat is the model, rigged character or animation in format.
func (f withheldFields) inFormat(format string) (Asset, bool) {
	keys := []string{"model_urls." + format, "rigged_character_" + format + "_url", "animation_" + format + "_url"}
	for _, k := range keys {
		if a, ok := f.asset(k); ok {
			return a, true
		}
	}
	return Asset{}, false
}

// asked are the files this download asks the download operation for, of a
// task whose links were left out: those --asset names; for a file path, the
// one in its format; otherwise the GLB. The operation hands out one format
// at a time, so --all gets the GLB too, with a warning that says how to
// name another.
func (r Request) asked(taskID string) ([]Asset, *output.Warning) {
	f := withheldFieldsOf(r.Task)
	var out []Asset
	add := func(a Asset, ok bool) {
		if ok && !slices.ContainsFunc(out, func(o Asset) bool { return o.Key == a.Key }) {
			out = append(out, a)
		}
	}
	switch {
	case len(r.Keys) > 0:
		for _, k := range r.Keys {
			add(f.asset(k))
		}
	case LooksLikeFile(r.Output) && !r.All:
		add(f.inFormat(extOf(r.Output)))
	default:
		add(f.primary())
	}
	if !r.All || len(out) == 0 {
		return out, nil
	}
	return out, &output.Warning{Code: "formats_on_request", Message: fmt.Sprintf(
		"the API hands out the files of task %s one format at a time, so --all saved %s with the previews; name another format with -o <name>.<format>, or with --asset (such as --asset model_urls.fbx)",
		taskID, out[0].Name)}
}

// creatable refuses a directory that cannot be made because it, or the
// nearest path above it that exists, is not a directory.
func creatable(dir string) error {
	for cur := dir; ; {
		info, err := os.Stat(cur)
		if err == nil && !info.IsDir() {
			return &output.Error{
				Code:     output.CodeLocalIO,
				Message:  fmt.Sprintf("cannot create %s: %s is not a directory (nothing was downloaded)", dir, cur),
				Recovery: &output.Recovery{Action: "choose_path"},
			}
		}
		parent := filepath.Dir(cur)
		if err == nil || parent == cur || (!errors.Is(err, fs.ErrNotExist) && !isNotDir(err)) {
			return nil
		}
		cur = parent
	}
}

// askOf is what the download operation is asked for a: its format, and the
// clip when a is a walking or running animation of a rigged character.
func askOf(a Asset) (format, animation string) {
	for _, clip := range []string{"walking", "running"} {
		if strings.HasPrefix(a.Key, "basic_animations."+clip+"_") {
			return a.Format, clip
		}
	}
	return a.Format, ""
}

// link asks for the link of every file of p that came without one, before
// anything is fetched or written. A task the operation does not serve is
// refused as one whose links were left out.
func (r Request) link(ctx context.Context, p *plan, taskID string, previews bool) error {
	if !slices.ContainsFunc(p.jobs, func(j job) bool { return j.asset.gated }) {
		return nil
	}
	// A link asked for counts as a download, so a directory that cannot be
	// made is refused first.
	if err := creatable(p.dir); err != nil {
		return err
	}
	for i := range p.jobs {
		a := &p.jobs[i].asset
		if !a.gated {
			continue
		}
		if ctx.Err() != nil {
			return &output.Error{Code: output.CodeInterrupted, Message: "interrupted before any file was fetched", Err: ctx.Err()}
		}
		format, animation := askOf(*a)
		u, err := r.Link(ctx, format, animation)
		if errors.Is(err, ErrNoGate) {
			return withheldError(taskID, previews, r.Rerun)
		}
		if err != nil {
			return err
		}
		a.URL = u
	}
	return nil
}
