package files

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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/output"
	"github.com/meshy-dev/meshy-cli/internal/version"
)

// Download states, in result.downloads.state.
const (
	StateCompleted = "completed" // every selected file was saved
	StatePartial   = "partial"   // some were saved before a failure
	StateFailed    = "failed"    // none was saved
	StateNotReady  = "not_ready" // the task has not succeeded, so has no files
)

// Downloads is result.downloads: what a download saved and what it left.
type Downloads struct {
	State string `json:"state"`
	Files []File `json:"files"`
	// Skipped are the task's files left on the server.
	Skipped []Skip `json:"skipped"`
	// MetadataPath is the sidecar, the task and the list of saved files;
	// null when none was written.
	MetadataPath *string `json:"metadata_path"`
	// FailedStep is "sidecar" when every file was saved but the sidecar
	// was not.
	FailedStep string `json:"failed_step,omitempty"`
}

// File is one file of a download.
type File struct {
	Key    string `json:"key"`
	Path   string `json:"path"`
	Status string `json:"status"` // written or failed
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
	Error  string `json:"error,omitempty"`
}

// NotReady is result.downloads of a task that has not succeeded.
func NotReady() *Downloads {
	return &Downloads{State: StateNotReady, Files: []File{}, Skipped: []Skip{}}
}

// Request is one download of a SUCCEEDED task's files.
type Request struct {
	// Task is the task object as the API sent it.
	Task json.RawMessage
	// Output is -o as typed: a file path when it ends in an extension
	// (one file), a directory otherwise.
	Output string
	// Workspace is --workspace: every file must be inside it. Without it,
	// files must be inside the output directory.
	Workspace string
	// Keys are the files asked for (--asset); empty means the default
	// selection, or every file with All.
	Keys []string
	All  bool
	// Rerun is the command that runs this download again, for the error's
	// recovery.
	Rerun string
	// Client fetches the files; nil uses one without any credential that
	// goes through the proxy Getenv names.
	Client *http.Client
	// Getenv is the run's environment; nil is the process's.
	Getenv func(string) string
	// Assets lists the task's files; nil is Assets, for a v2 task.
	Assets func(task json.RawMessage) ([]Asset, error)
	// Link asks the API's download operation for the link of a file of a
	// task whose object came without its file links (linksWithheld): the
	// model in format, or, with animation set (walking or running), that
	// clip of a rigged character. It returns ErrNoGate when the operation
	// does not serve the task. nil refuses such a task's files, as a
	// credential the operation does not take must.
	Link func(ctx context.Context, format, animation string) (string, error)
}

// sidecar is the file a download writes beside the files: the task as the
// API sent it, so its links can be read later, the files saved, and what
// was left on the server. A later download of the same task to the same
// place replaces the files it lists.
type sidecar struct {
	Task         json.RawMessage `json:"task"`
	SavedFiles   []string        `json:"saved_files"`
	Skipped      []Skip          `json:"skipped"`
	DownloadedAt string          `json:"downloaded_at"`
}

type job struct {
	asset  Asset
	target string // real path
}

// plan is a download decided before any file is fetched.
type plan struct {
	single  bool
	root    string
	dir     string
	sidecar string
	jobs    []job
	skipped []Skip
	// earlier are the files the sidecar of an earlier download of this
	// task lists; nil when there is no such sidecar.
	earlier map[string]bool
	// userAgent is version.UserAgent: a file link may redirect anywhere,
	// so a download never names the AI agent (D-092).
	userAgent string
}

// Download saves the files of a SUCCEEDED task. Every path is checked
// before the first request: inside the workspace (or the output directory),
// not a symbolic link, and not an existing file unless the sidecar there
// says an earlier download of this task saved it, in which case it is
// replaced. Each file is written to a temporary file beside it and then
// moved into place, so a file is either whole or absent; on a volume
// without hard links it is copied into place instead, with a warning. A
// failure stops the download, and the files saved so far stay. The error's
// recovery is Request.Rerun when running it again would work: it replaces
// the files the sidecar lists and fetches the rest. When a path is in the
// way, or the sidecar could not be written and a file this run saved is in
// no earlier sidecar, it is choose_path instead.
//
// The Downloads it returns is nil when it stopped before fetching anything
// (a usage error, a refused path).
func Download(ctx context.Context, r Request) (*Downloads, []output.Warning, error) {
	var task struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(r.Task, &task); err != nil || task.ID == "" {
		return nil, nil, fmt.Errorf("a task object without an id: %v", err)
	}
	list := r.Assets
	if list == nil {
		list = Assets
	}
	assets, err := list(r.Task)
	if err != nil {
		return nil, nil, err
	}
	// previews says whether any link came with the task.
	previews := len(assets) > 0
	var onRequest *output.Warning
	if r.Link != nil && linksWithheld(r.Task, assets) {
		// The files asked for come first, where a task that came with its
		// links lists its model.
		asked, w := r.asked(task.ID)
		assets, onRequest = append(asked, assets...), w
	}
	p, warnings, err := r.plan(task.ID, assets)
	if err != nil {
		return nil, warnings, err
	}
	if onRequest != nil {
		warnings = append(warnings, *onRequest)
	}
	// Every path is settled; the links the task came without are asked for
	// before anything is fetched or written.
	if err := r.link(ctx, p, task.ID, previews); err != nil {
		return nil, nil, err
	}
	if err := os.MkdirAll(p.dir, 0o755); err != nil {
		return nil, warnings, pathError("create", p.dir, err)
	}

	d := &Downloads{State: StateCompleted, Files: []File{}, Skipped: p.skipped}
	p.userAgent = version.UserAgent(r.Getenv)
	client := r.Client
	if client == nil {
		client = assetClient(r.Getenv)
	}
	var failure error
	for _, j := range p.jobs {
		f, more, err := p.save(ctx, client, j)
		warnings = append(warnings, more...)
		if err != nil {
			// f names the path that failed, which a format correction may
			// have moved from the planned one.
			d.Files = append(d.Files, File{Key: j.asset.Key, Path: f.Path, Status: "failed", Error: err.Error()})
			failure = err
			break
		}
		d.Files = append(d.Files, *f)
	}

	written := slices.ContainsFunc(d.Files, func(f File) bool { return f.Status == "written" })
	// The same download again replaces what a sidecar of this task lists
	// and fetches the rest. When the sidecar could not be written and this
	// run saved files no earlier sidecar lists, it would refuse them, so
	// the way on is another path.
	rerun := &output.Recovery{Action: "download", Command: r.Rerun}
	unrecorded := func(e *output.Error, err error) {
		msg := fmt.Sprintf("the sidecar %s was not written (%v)", p.sidecar, err)
		var unlisted []string
		for _, f := range d.Files {
			if f.Status == "written" && !p.listed(f.Path) {
				unlisted = append(unlisted, filepath.Base(f.Path))
			}
		}
		if len(unlisted) > 0 {
			e.Recovery = &output.Recovery{Action: "choose_path"}
			msg += fmt.Sprintf(", so a later download refuses %s, which this one saved; delete them or choose another output path", strings.Join(unlisted, ", "))
		}
		e.Warnings = append(e.Warnings, output.Warning{Code: "sidecar_not_written", Message: msg})
	}
	if failure != nil {
		d.State = StateFailed
		e := *output.Classify(failure)
		e.Message = fmt.Sprintf("%s: %s", d.Files[len(d.Files)-1].Key, e.Message)
		if e.Recovery == nil {
			e.Recovery = rerun
		}
		if written {
			d.State = StatePartial
			more, err := p.writeSidecar(r.Task, d.Files)
			warnings = append(warnings, more...)
			if err != nil {
				// A sidecar refused because its path is taken says so;
				// the same download would stop there again.
				if se, ok := errors.AsType[*output.Error](err); ok && se.Recovery != nil {
					e.Recovery = se.Recovery
				}
				unrecorded(&e, err)
			} else {
				d.MetadataPath = &p.sidecar
			}
		}
		return d, warnings, &e
	}
	more, err := p.writeSidecar(r.Task, d.Files)
	warnings = append(warnings, more...)
	if err != nil {
		d.State, d.FailedStep = StatePartial, "sidecar"
		e := *output.Classify(err)
		e.Message = fmt.Sprintf("every file was saved, but the sidecar %s was not: %s", p.sidecar, e.Message)
		if e.Recovery == nil {
			e.Recovery = rerun
		}
		unrecorded(&e, err)
		return d, warnings, &e
	}
	d.MetadataPath = &p.sidecar
	return d, warnings, nil
}

// plan picks the files and their paths, and checks every path: inside the
// workspace, and not taken by a file no earlier download of the task saved.
// Of a task whose file links were left out (linksWithheld) it saves only a
// file that an explicit selection (--asset, or a file path) found among the
// links that came, such as its preview. It refuses the rest with the
// withheld error: an explicit selection that found nothing (a usage error,
// or no file) most likely asked for a file left out, and a directory would
// hold the previews alone. A usage error about files that were all found,
// one of them still to be asked for, stays a usage error. A path it refuses
// stays a path error; for a
// directory, a taken one comes before the withheld error, since the save
// that error suggests would stop at it. A directory download that has a
// file to ask the API for (Request.asked) goes on.
func (r Request) plan(taskID string, assets []Asset) (*plan, []output.Warning, error) {
	p, warnings, err := r.layout(taskID, assets)
	// Whether the links were left out goes by the links that came, not by
	// the files a link is yet to be asked for (Request.asked).
	came := slices.DeleteFunc(slices.Clone(assets), func(a Asset) bool { return a.gated })
	withheld := linksWithheld(r.Task, came)
	// Every file --asset names was found, one of them still to be asked for:
	// a usage error is then about where the files go (a path of another
	// format, several files into one file), and stays what it is.
	misplaced := len(r.Keys) > 0 && named(r.Keys, assets) && !named(r.Keys, came)
	var e *output.Error
	missed := errors.As(err, &e) && e.Code == output.CodeUsage && !misplaced ||
		err == nil && (len(r.Keys) > 0 || p.single) && len(p.jobs) == 0
	if withheld && missed {
		return nil, nil, withheldError(taskID, len(came) > 0, r.Rerun)
	}
	if err != nil {
		return nil, warnings, err
	}
	p.earlier = readSidecar(p.sidecar, taskID)
	var taken []string
	for _, t := range append(targets(p.jobs), p.sidecar) {
		if _, err := os.Lstat(t); err != nil {
			continue
		}
		if p.earlier != nil && (t == p.sidecar || p.listed(t)) {
			continue
		}
		taken = append(taken, t)
	}
	if len(taken) > 0 {
		if withheld {
			// The task has files, whose links were left out: no_files
			// would say otherwise.
			warnings = nil
		}
		return nil, warnings, &output.Error{
			Code: output.CodeLocalIO,
			Message: fmt.Sprintf("refusing to overwrite %s, which no earlier download of task %s saved under that name; delete it, choose another output path, or spell the path as the earlier download did (nothing was downloaded)",
				strings.Join(taken, ", "), taskID),
			Recovery: &output.Recovery{Action: "choose_path"},
		}
	}
	asking := slices.ContainsFunc(p.jobs, func(j job) bool { return j.asset.gated })
	if withheld && len(r.Keys) == 0 && !p.single && !asking {
		return nil, nil, withheldError(taskID, len(came) > 0, r.Rerun)
	}
	return p, warnings, nil
}

// named reports whether every key is the key of one of the assets.
func named(keys []string, assets []Asset) bool {
	return !slices.ContainsFunc(keys, func(k string) bool {
		return !slices.ContainsFunc(assets, func(a Asset) bool { return a.Key == k })
	})
}

// layout picks the files and their paths, and keeps every path inside the
// workspace. It reads nothing but the paths themselves.
func (r Request) layout(taskID string, assets []Asset) (*plan, []output.Warning, error) {
	byKey := map[string]Asset{}
	for _, a := range assets {
		byKey[a.Key] = a
	}
	var selected []Asset
	var skipped []Skip
	switch {
	case len(r.Keys) > 0:
		for _, k := range r.Keys {
			a, ok := byKey[k]
			if !ok {
				return nil, nil, &output.Error{
					Code:    output.CodeUsage,
					Message: fmt.Sprintf("task %s has no file %q; its files are %s", taskID, k, strings.Join(keys(assets), ", ")),
				}
			}
			if !slices.ContainsFunc(selected, func(s Asset) bool { return s.Key == k }) {
				selected = append(selected, a)
			}
		}
	case r.All:
		selected = slices.Clone(assets)
	default:
		selected, skipped = DefaultSelection(assets)
	}

	out, err := filepath.Abs(r.Output)
	if err != nil {
		return nil, nil, pathError("resolve", r.Output, err)
	}
	p := &plan{single: LooksLikeFile(r.Output)}
	var warnings []output.Warning
	if len(assets) == 0 {
		// A verdict, such as print analyze's, has no files: the task in
		// the sidecar is what there is to save.
		warnings = append(warnings, output.Warning{Code: "no_files", Message: fmt.Sprintf(
			"task %s has no files; its result is the task object itself", taskID)})
	}
	switch {
	case p.single && len(assets) == 0:
		selected = nil
		p.dir = filepath.Dir(out)
	case p.single:
		one, err := r.pickOne(taskID, out, assets, selected, skipped)
		if err != nil {
			return nil, nil, err
		}
		if len(one.Needs) > 0 {
			warnings = append(warnings, output.Warning{Code: "needs_left_out", Message: fmt.Sprintf(
				"%s is saved alone, without %s, which it needs to load with its materials; give a directory to -o to save them too",
				one.Key, strings.Join(one.Needs, ", "))})
		}
		selected = []Asset{one}
		p.dir = filepath.Dir(out)
	default:
		// Saved in a directory, an OBJ comes with its MTL and textures.
		for i := 0; i < len(selected); i++ {
			for _, need := range selected[i].Needs {
				if a, ok := byKey[need]; ok && !slices.ContainsFunc(selected, func(s Asset) bool { return s.Key == need }) {
					selected = append(selected, a)
				}
			}
		}
		p.dir = out
	}
	reasons := map[string]string{}
	for _, s := range skipped {
		reasons[s.Key] = s.Reason
	}
	p.skipped = []Skip{}
	for _, a := range assets {
		if slices.ContainsFunc(selected, func(s Asset) bool { return s.Key == a.Key }) {
			continue
		}
		reason := reasons[a.Key]
		if reason == "" {
			reason = SkipNotSelected
		}
		p.skipped = append(p.skipped, Skip{Key: a.Key, Reason: reason})
	}

	p.root = r.Workspace
	if p.root == "" {
		p.root = p.dir
	}
	if p.dir, err = within(p.dir, p.root, "the output directory"); err != nil {
		return nil, warnings, err
	}
	for _, a := range selected {
		name := a.Name
		if p.single {
			name = filepath.Base(out)
		}
		// The checked path is only for the workspace: on Windows resolving
		// it gives an existing file's name the case it has on disk, and
		// whether a file may be replaced goes by the name as given.
		target := filepath.Join(p.dir, name)
		if _, err := within(target, p.root, "the file"); err != nil {
			return nil, warnings, err
		}
		p.jobs = append(p.jobs, job{asset: a, target: target})
	}
	p.sidecar = sidecarPath(p.dir, out, p.single)
	if p.sidecar, err = within(p.sidecar, p.root, "the sidecar"); err != nil {
		return nil, warnings, err
	}
	return p, warnings, nil
}

// pickOne is the file a file path asks for: the selected file in the
// path's format; else the one alternate format in it (-o hero.fbx on a rig
// saves the FBX); else the only selected file, when its format is unknown
// or an image the path's format can be converted to. Without --asset or
// --all, a file of the low-poly model is not picked.
func (r Request) pickOne(taskID, out string, assets, selected []Asset, skipped []Skip) (Asset, error) {
	ext := extOf(out)
	if len(r.Keys) == 1 {
		// A model or other file in a known format is saved as it is, so
		// the path must name that format; an image can still be converted
		// or have its extension corrected.
		a := selected[0]
		if a.Format != "" && !imageLike(a) && !sameFormat(a.Format, ext) {
			return Asset{}, output.Errorf(output.CodeUsage, "%s is a .%s file, and %s asks for .%s; give a path ending in .%s, or a directory",
				a.Key, a.Format, r.Output, ext, a.Format)
		}
		return a, nil
	}
	if len(r.Keys) == 0 && !r.All {
		selected = slices.DeleteFunc(slices.Clone(selected), lowPoly)
		matches := func(a Asset) bool { return a.Format != "" && sameFormat(a.Format, ext) }
		var direct []Asset
		for _, a := range selected {
			if matches(a) {
				direct = append(direct, a)
			}
		}
		if len(direct) == 1 {
			return direct[0], nil
		}
		if len(direct) == 0 {
			var alt []Asset
			for _, s := range skipped {
				if s.Reason != SkipAlternateFormat {
					continue
				}
				for _, a := range assets {
					if a.Key == s.Key && matches(a) {
						alt = append(alt, a)
					}
				}
			}
			if len(alt) == 1 {
				return alt[0], nil
			}
		}
	}
	if len(selected) == 1 {
		a := selected[0]
		if a.Format == "" || sameFormat(a.Format, ext) || (imageLike(a) && transcodable(a.Format) && transcodable(ext)) {
			return a, nil
		}
	}
	names := make([]string, 0, len(selected))
	for _, a := range selected {
		names = append(names, a.Name)
	}
	return Asset{}, &output.Error{
		Code: output.CodeUsage,
		Message: fmt.Sprintf("%s does not name one file of task %s (it has %s); give a directory to -o, a path with one of those extensions, or the download command's --asset <key>",
			r.Output, taskID, strings.Join(names, ", ")),
	}
}

func targets(jobs []job) []string {
	out := make([]string, len(jobs))
	for i, j := range jobs {
		out[i] = j.target
	}
	return out
}

func keys(assets []Asset) []string {
	out := make([]string, len(assets))
	for i, a := range assets {
		out[i] = a.Key
	}
	return out
}

// sidecarPath is meta.json in the output directory, or <stem>_meta.json
// beside a single file.
func sidecarPath(dir, out string, single bool) string {
	if single {
		return filepath.Join(dir, stripExt(filepath.Base(out))+"_meta.json")
	}
	return filepath.Join(dir, "meta.json")
}

// readSidecar is the set of files a sidecar of the same task lists, by
// real path; nil when there is no sidecar, it does not parse, or it is
// another task's. Only files in the sidecar's own directory count; an
// absolute path (as 0.8 writes) may spell that directory another way.
func readSidecar(path, taskID string) map[string]bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var sc struct {
		Task struct {
			ID string `json:"id"`
		} `json:"task"`
		SavedFiles []string `json:"saved_files"`
	}
	if json.Unmarshal(b, &sc) != nil || sc.Task.ID != taskID {
		return nil
	}
	dir := filepath.Dir(path)
	files := map[string]bool{}
	for _, f := range sc.SavedFiles {
		p := filepath.Clean(f)
		if !filepath.IsAbs(p) {
			p = filepath.Join(dir, p)
		}
		if sameDir(filepath.Dir(p), dir) {
			files[filepath.Join(dir, filepath.Base(p))] = true
		}
	}
	return files
}

// listed reports whether the sidecar of an earlier download of this task
// lists path. Only the name as it was saved counts: another spelling of it
// (other case, another Unicode form) or another link to the file is
// refused rather than guessed at, and the recovery command of a download
// prints the path as it was given.
func (p *plan) listed(path string) bool { return p.earlier[path] }

// writeSidecar writes the sidecar: the task, the files this download saved
// and those an earlier download of the task saved that are still there.
func (p *plan) writeSidecar(task json.RawMessage, files []File) ([]output.Warning, error) {
	saved := []string{}
	var savedPaths []string
	for _, f := range files {
		if f.Status == "written" {
			saved = append(saved, filepath.Base(f.Path))
			savedPaths = append(savedPaths, f.Path)
		}
	}
	var kept []string
	for f := range p.earlier {
		if _, err := os.Lstat(f); err == nil && !slices.Contains(savedPaths, f) {
			kept = append(kept, filepath.Base(f))
		}
	}
	slices.Sort(kept)
	b, err := json.MarshalIndent(sidecar{
		Task:         task,
		SavedFiles:   append(saved, kept...),
		Skipped:      p.skipped,
		DownloadedAt: time.Now().UTC().Format(time.RFC3339),
	}, "", "  ")
	if err != nil {
		return nil, err
	}
	if _, err := within(p.sidecar, p.root, "the sidecar"); err != nil {
		return nil, err
	}
	inPlace, err := writeSidecarFile(p.sidecar, append(b, '\n'), p.earlier != nil)
	if inPlace {
		return []output.Warning{writtenInPlace(p.sidecar)}, err
	}
	return nil, err
}

// writtenInPlace is the warning of a file copied into place on a volume
// without hard links.
func writtenInPlace(path string) output.Warning {
	return output.Warning{Code: "written_in_place", Message: fmt.Sprintf(
		"%s is on a volume without hard links, so it was copied into place and could be read before it was complete", path)}
}

// writeSidecarFile publishes the sidecar; tests make it fail.
var writeSidecarFile = writeFile

// imageLike reports a file whose extension comes from what the server
// sends rather than from the task.
func imageLike(a Asset) bool {
	switch a.Kind {
	case KindImage, KindThumbnail, KindTexture, KindDepthMap:
		return true
	}
	return a.Kind == KindFile && a.Format == ""
}

// save fetches one file, checks it is what it should be, settles its
// extension and moves it into place.
//
// The File it returns names the path written, or the path that failed.
func (p *plan) save(ctx context.Context, client *http.Client, j job) (*File, []output.Warning, error) {
	failed := &File{Path: j.target}
	if ctx.Err() != nil {
		return failed, nil, &output.Error{Code: output.CodeInterrupted, Message: "interrupted before this file was fetched", Err: ctx.Err()}
	}
	// The paths were checked before the first request; a download takes a
	// while, so they are checked again right before each write.
	recheck := func(path string) error {
		_, err := within(path, p.root, "the file")
		return err
	}
	got, err := fetch(ctx, client, p.userAgent, j.asset.URL, j.target, func() error { return recheck(j.target) })
	if err != nil {
		return failed, nil, err
	}
	if err := recheck(j.target); err != nil {
		os.Remove(got.tmp)
		return failed, nil, err
	}
	tmp := got.tmp
	defer func() { os.Remove(tmp) }()
	head, err := readFile(tmp, true)
	if err != nil {
		return failed, nil, pathError("read", tmp, err)
	}
	if isHTML(got.contentType, head) {
		return failed, nil, output.Errorf(output.CodeValidation, "the server sent a web page, not the file (the link may have expired)")
	}
	var warnings []output.Warning
	target := j.target
	zipped := j.asset.gated && bundled(j.asset.Format, head)
	if j.asset.Format == "glb" && !zipped && !bytes.HasPrefix(head, []byte("glTF")) {
		return failed, nil, output.Errorf(output.CodeValidation, "the server sent a file that is not a GLB (it does not start with glTF)")
	}
	if zipped {
		// The download operation sends some formats as a ZIP of the model
		// and the files it needs: saved as what it is.
		target += ".zip"
		failed.Path = target
		warnings = append(warnings, output.Warning{Code: "saved_as_zip", Message: fmt.Sprintf(
			"%s: the server sent a ZIP of the .%s model and the files it needs, so it is saved as %s", j.asset.Key, j.asset.Format, filepath.Base(target))})
		if _, err := within(target, p.root, "the file"); err != nil {
			// The same download would stop at the same path again.
			if e, ok := errors.AsType[*output.Error](err); ok && e.Recovery == nil {
				e.Recovery = &output.Recovery{Action: "choose_path"}
			}
			return failed, warnings, err
		}
	}

	if imageLike(j.asset) {
		actual, want := imageExt(got.contentType, head), extOf(target)
		switch {
		case actual == "" || sameFormat(want, actual):
		case want == "":
			target += "." + actual
		case p.single && j.asset.Kind != KindDepthMap && transcodable(want) && transcodable(actual):
			// A depth map is never converted: its 16-bit levels would be
			// cut to 8.
			converted, err := transcode(tmp, want, target)
			if err != nil {
				return failed, nil, output.Errorf(output.CodeLocalIO, "converting the %s image to %s: %v", actual, want, err)
			}
			os.Remove(tmp)
			tmp = converted
			if got.bytes, got.sha256, err = digest(tmp); err != nil {
				return failed, nil, pathError("read", tmp, err)
			}
			warnings = append(warnings, output.Warning{Code: "image_converted", Message: fmt.Sprintf("%s: the server sent %s; converted to %s as the path asks", j.asset.Key, actual, want)})
		default:
			target = stripExt(target) + "." + actual
			warnings = append(warnings, output.Warning{Code: "extension_corrected", Message: fmt.Sprintf("%s: the server sent %s, so it is saved as %s", j.asset.Key, actual, filepath.Base(target))})
		}
		if target != j.target {
			failed.Path = target
			if _, err := within(target, p.root, "the file"); err != nil {
				// The same download would stop at the same path again.
				if e, ok := errors.AsType[*output.Error](err); ok && e.Recovery == nil {
					e.Recovery = &output.Recovery{Action: "choose_path"}
				}
				return failed, warnings, err
			}
		}
	}
	inPlace, err := publish(tmp, target, p.listed(target))
	if inPlace {
		warnings = append(warnings, writtenInPlace(target))
	}
	if err != nil {
		return failed, warnings, err
	}
	return &File{Key: j.asset.Key, Path: target, Status: "written", Bytes: got.bytes, SHA256: got.sha256}, warnings, nil
}

func digest(path string) (int64, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return n, hex.EncodeToString(h.Sum(nil)), err
}

// Preflight checks -o before a create, when the task's files are not
// known yet: the path must be inside the workspace (or its own directory),
// and the file it names, or the sidecar of the directory it names, must
// not exist, since a new task's files replace nothing.
func Preflight(outputPath, workspace string) error {
	out, err := filepath.Abs(outputPath)
	if err != nil {
		return pathError("resolve", outputPath, err)
	}
	single := LooksLikeFile(outputPath)
	dir := out
	if single {
		dir = filepath.Dir(out)
	}
	root := workspace
	if root == "" {
		root = dir
	}
	if dir, err = within(dir, root, "-o"); err != nil {
		return err
	}
	check := []string{sidecarPath(dir, out, single)}
	if single {
		check = append(check, filepath.Join(dir, filepath.Base(out)))
	}
	for _, c := range check {
		if _, err := within(c, root, "-o"); err != nil {
			return err
		}
		if _, err := os.Lstat(c); err == nil {
			return &output.Error{
				Code:     output.CodeLocalIO,
				Message:  fmt.Sprintf("-o %s: %s already exists, and a new task's files replace nothing; choose another path (nothing was submitted)", outputPath, c),
				Recovery: &output.Recovery{Action: "choose_path"},
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return pathError("read", c, err)
		}
	}
	return nil
}

// PreflightTask checks -o before the create of a task that may bring the
// files of task, a placeholder object holding all of them (an optional one,
// such as a preview, is checked as if it will come).
// The download is laid out by the rules the real one follows (the file a
// file path names, the names in a directory, the workspace), with nothing
// fetched or written: a file path that names none of those files, or a
// file or sidecar already at a path the download would write (a new task's
// files replace nothing), is refused. Then the directory the files go to,
// or the nearest one above it that exists, must take a new file. That
// check writes a file and removes it, so it is skipped when that directory
// is outside --workspace (a workspace not created yet).
func PreflightTask(outputPath, workspace string, task json.RawMessage) error {
	notSubmitted := func(err error) error {
		if e, ok := errors.AsType[*output.Error](err); ok {
			e.Message += " (nothing was submitted)"
		}
		return err
	}
	assets, err := Assets(task)
	if err != nil {
		return err
	}
	const taskID = "to be created"
	r := Request{Task: task, Output: outputPath, Workspace: workspace}
	if LooksLikeFile(outputPath) {
		out, err := filepath.Abs(outputPath)
		if err != nil {
			return pathError("resolve", outputPath, err)
		}
		selected, skipped := DefaultSelection(assets)
		if _, err := r.pickOne(taskID, out, assets, selected, skipped); err != nil {
			names := make([]string, 0, len(selected))
			for _, a := range selected {
				names = append(names, a.Name)
			}
			return output.Errorf(output.CodeUsage, "-o %s names none of the files the task can bring (%s); give a path ending in one of their extensions, or a directory (nothing was submitted)",
				outputPath, strings.Join(names, ", "))
		}
	}
	p, _, err := r.layout(taskID, assets)
	if err != nil {
		return notSubmitted(err)
	}
	for _, t := range append(targets(p.jobs), p.sidecar) {
		if _, err := os.Lstat(t); err == nil {
			return &output.Error{
				Code:     output.CodeLocalIO,
				Message:  fmt.Sprintf("-o %s: %s already exists, and a new task's files replace nothing; choose another path (nothing was submitted)", outputPath, t),
				Recovery: &output.Recovery{Action: "choose_path"},
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return notSubmitted(pathError("read", t, err))
		}
	}
	dir := p.dir
	for {
		if _, err := os.Stat(dir); err == nil {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	if workspace != "" {
		if _, err := within(dir, workspace, "the directory"); err != nil {
			return nil
		}
	}
	// Permission bits do not tell on every system (ACLs, read-only
	// mounts): a file is created and removed.
	f, err := os.CreateTemp(dir, ".meshy-preflight-*")
	if err != nil {
		e := pathError("write in", dir, err)
		e.Message += " (nothing was submitted)"
		e.Recovery = &output.Recovery{Action: "choose_path"}
		return e
	}
	name := f.Name()
	f.Close()
	return os.Remove(name)
}

// Listed is one file of meshy download --list.
type Listed struct {
	Asset
	// Default says whether -o without --asset saves it.
	Default bool `json:"default"`
	// SkipReason is why -o leaves it on the server.
	SkipReason string `json:"skip_reason,omitempty"`
}

// List describes a task's files, as list lists them (nil is Assets), and
// what -o does with each.
func List(task json.RawMessage, list func(json.RawMessage) ([]Asset, error)) ([]Listed, error) {
	if list == nil {
		list = Assets
	}
	assets, err := list(task)
	if err != nil {
		return nil, err
	}
	_, skipped := DefaultSelection(assets)
	out := []Listed{}
	for _, a := range assets {
		l := Listed{Asset: a, Default: true}
		if a.Needs == nil {
			l.Needs = []string{}
		}
		for _, s := range skipped {
			if s.Key == a.Key {
				l.Default, l.SkipReason = false, s.Reason
			}
		}
		out = append(out, l)
	}
	return out, nil
}
