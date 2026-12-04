package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/meshy-dev/meshy-cli/internal/auth"
	"github.com/meshy-dev/meshy-cli/internal/exec"
	"github.com/meshy-dev/meshy-cli/internal/files"
	"github.com/meshy-dev/meshy-cli/internal/output"
	"github.com/meshy-dev/meshy-cli/internal/tasks"
)

// flagOutput is -o. overlay/cli.yaml reserves it, so no generated
// parameter takes the name.
const flagOutput = "output"

const outputUsage = "save the task's files once it SUCCEEDED: in this directory, with a meta.json sidecar, or, for a path ending in an extension (car.glb), the one file of that format; run one download at a time into a directory, and leave it and --workspace in place while it runs; saving fails, with nothing saved, when the API sent no link to the task's files, or to a format it was asked to produce that -o would save"

// assetClient fetches task files; nil is a client without any credential.
// Tests replace it.
var assetClient *http.Client

// addOutputFlag adds -o to a command that reads a task.
func addOutputFlag(cmd *cobra.Command) *string {
	return cmd.Flags().StringP(flagOutput, "o", "", outputUsage)
}

// saveFiles saves a SUCCEEDED task's files where -o (or download) says.
type saveFiles struct {
	output string
	keys   []string
	all    bool
	// download is set for meshy download, whose run again repeats its own
	// selection; -o elsewhere is run again with tasks get.
	download bool
	// src is where the task is read; nil is the v2 tasks.
	src *taskSource
}

func (s saveFiles) source() *taskSource {
	if s.src == nil {
		return &v2Tasks
	}
	return s.src
}

func (s saveFiles) run(ctx context.Context, inv *Invocation, task json.RawMessage, id string) (*files.Downloads, []output.Warning, error) {
	d, warnings, err := files.Download(ctx, files.Request{
		Task:      task,
		Output:    s.output,
		Workspace: inv.Globals.Workspace,
		Keys:      s.keys,
		All:       s.all,
		Rerun:     s.rerun(inv, id),
		Client:    assetClient,
		Getenv:    inv.Getenv,
		Assets:    s.source().assets,
	})
	if errors.Is(err, files.ErrLinksWithheld) {
		withheldFrom(ctx, inv, id, output.Classify(err))
	}
	return d, warnings, err
}

// downloadScope is the permission the API gives a task's file links to
// (overlay/cli.yaml response_scopes, which a login asks for).
const downloadScope = "asset:file:download"

// withheldFrom narrows e, a download refused because task id's files all
// came without a link, when this run's credential explains it: an OAuth
// login held to permissions that leave out downloadScope, such as one made
// before the CLI asked for it, or one whose approval unticked it. e is then
// an auth error whose recovery signs in again. The credential is read as
// it is, without a refresh, which keeps the login's permissions.
func withheldFrom(ctx context.Context, inv *Invocation, id string, e *output.Error) {
	r := inv.Auth()
	site, err := r.Site()
	if err != nil {
		return
	}
	c, err := r.PeekAt(ctx, site)
	if err != nil || c.Kind != auth.KindOAuth || !auth.LacksScope(c.Token, downloadScope) {
		return
	}
	e.Code = output.CodeAuth
	e.Message = fmt.Sprintf("the API sent no link to the files of task %s, only previews: this login does not have the permission to download files (%s) (nothing was downloaded)", id, downloadScope)
	e.Hint = "Sign in again and keep the permission to download files, then run this command again."
	e.Recovery = &output.Recovery{Action: "login"}
	if c.Source != auth.SourceFile {
		return
	}
	store, err := r.Store(site.BaseURL)
	if err != nil {
		return
	}
	f, err := store.Read()
	if err != nil || f == nil || f.Profiles[c.Profile] == nil {
		return
	}
	command, hint := r.Relogin(site.BaseURL, c.Profile, f.Profiles[c.Profile])
	e.Hint = "Sign in again and keep the permission to download files, then run this command again. " + hint
	e.Recovery.Command = command
}

// rerun is the command that runs the same download again from anywhere:
// the same credential flags, absolute paths, the same selection and
// --workspace. A download of the same task to the same place replaces the
// files its sidecar lists.
func (s saveFiles) rerun(inv *Invocation, id string) string {
	words := []string{s.source().group, "get", id}
	if s.download {
		words = []string{s.source().download, id}
	}
	return strings.Join(append(words, s.flags(inv)...), " ")
}

// resume is the command that waits for the task and then saves its files
// as this run would have: tasks wait with the same -o.
func (s saveFiles) resume(inv *Invocation, id string) string {
	return strings.Join(append([]string{s.source().group, "wait", id}, s.flags(inv)...), " ")
}

// flags are -o and the flags that go with it, as a printed command needs
// them.
func (s saveFiles) flags(inv *Invocation) []string {
	out, err := filepath.Abs(s.output)
	if err != nil {
		out = s.output
	}
	// Abs drops a trailing separator; a directory whose name looks like a
	// file (job.v1/) needs it back.
	if !files.LooksLikeFile(s.output) && files.LooksLikeFile(out) {
		out += "/"
	}
	words := []string{"-o", files.ShellWord(out)}
	for _, k := range s.keys {
		words = append(words, "--asset", files.ShellWord(k))
	}
	if s.all {
		words = append(words, "--all")
	}
	if ws := inv.Globals.Workspace; ws != "" {
		words = append(words, "--workspace", files.ShellWord(absPath(ws)))
	}
	return append(words, credentialFlags(inv)...)
}

// waitCommand is the command that picks a task up: with -o, the one that
// also saves its files.
func waitCommand(inv *Invocation, src *taskSource, id string, save *saveFiles) string {
	if save != nil {
		return save.resume(inv, id)
	}
	return src.next(inv, id).Wait
}

// nextWith is src.next, its wait command saving the files when -o was
// given.
func nextWith(inv *Invocation, src *taskSource, id string, save *saveFiles) *nextCommands {
	n := src.next(inv, id)
	n.Wait = waitCommand(inv, src, id, save)
	return n
}

// credentialFlags are the flags that chose this run's credential, for a
// command it prints to be run again.
func credentialFlags(inv *Invocation) []string {
	var flags []string
	if inv.Globals.Profile != "" {
		flags = append(flags, "--profile", files.ShellWord(inv.Globals.Profile))
	}
	if inv.Globals.APIKeyFile != "" {
		flags = append(flags, "--api-key-file", files.ShellWord(absPath(inv.Globals.APIKeyFile)))
	}
	return flags
}

func absPath(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

// saveFailed is the error of a download that failed after the task
// SUCCEEDED: its own code and recovery, with result as the envelope's
// result so the task and what was saved survive.
func saveFailed(err error, id string, result any) *output.Error {
	e := *output.Classify(err)
	e.Message = fmt.Sprintf("task %s SUCCEEDED, but saving its files failed: %s", id, e.Message)
	e.Result = result
	return &e
}

// notReady is the warning of -o on a task that has not succeeded.
func notReady(inv *Invocation, id, status string, save saveFiles) output.Warning {
	return output.Warning{Code: "task_not_ready", Message: fmt.Sprintf(
		"task %s is %s, so it has no files to save; once it SUCCEEDS run %s, or run %s to wait for it and save them",
		id, status, save.rerun(inv, id), save.resume(inv, id))}
}

func newDownloadCommand() *cobra.Command {
	return downloadCommand(&v2Tasks, "Read the task and save its files. Without --asset or --all it saves what -o on tasks get saves: every\n"+
		"model format the task produced, the primary preview, images, the depth map, motion and other\n"+
		"results, and the GLB of a rig or animation. --list shows every file with its key; --asset <key>\n"+
		"picks files (an OBJ in a directory comes with its MTL and textures).\n\n"+
		"-o names a directory, or, ending in an extension, one file. Next to the files goes a sidecar\n"+
		"(meta.json, or <name>_meta.json beside one file) with the task and the files saved. An existing\n"+
		"file is never overwritten, except one the sidecar there says an earlier download of the same task\n"+
		"saved under that name: running the same download again (with -o spelled as before) replaces\n"+
		"those and fetches the rest. Run one download at a time into a directory, and leave it (and\n"+
		"--workspace) in place while it runs: the paths are checked when it starts, when each file's\n"+
		"response arrives, when its transfer ends and before the sidecar is written, not locked. A task\n"+
		"without files\n"+
		"(a check's verdict) saves only the sidecar. With --workspace,\n"+
		"every file must be inside it. Files are fetched from the links in the task, without any Meshy\n"+
		"credential.\n\n"+
		"Exit codes: 0 when every file was saved; 1 when the task FAILED or was CANCELED, or SUCCEEDED but\n"+
		"the API sent no link to its files (only previews), or to a format it was asked to produce that\n"+
		"-o would save (any such format into a directory, the path's own for a file path), which saves\n"+
		"nothing (--all and --asset still save the files it has besides such a format); 3 when the links\n"+
		"are missing because the login lacks the permission to download files (sign in again); 8\n"+
		"when it has not finished yet; 11 when a path is refused; and the file host's class when a transfer fails\n"+
		"(7 network, 5 not found, 4 a link that expired). The files saved before a failure stay. The\n"+
		"error's recovery is the same download again when that would work; when a file is in the way, or\n"+
		"the sidecar could not be written and a file this download saved is in no sidecar, it is\n"+
		"choose_path: delete those files or pick another -o.",
		"  meshy download 0193… -o ./out\n"+
			"  meshy download 0193… -o car.glb\n"+
			"  meshy download 0193… --list\n"+
			"  meshy download 0193… -o ./out --asset model_urls.obj")
}

// downloadCommand is the download command of the tasks src reads: meshy
// download, or a Creative Lab stage's download.
func downloadCommand(src *taskSource, long, example string) *cobra.Command {
	var s saveFiles
	var list bool
	cmd := &cobra.Command{
		Use:     "download <task-id>",
		Short:   "Save the files of a task that SUCCEEDED",
		Long:    long,
		Example: example,
		Args:    cobra.ExactArgs(1),
	}
	cmd.Flags().StringVarP(&s.output, flagOutput, "o", "", "directory to save the files in, or a file path for one file (required unless --list)")
	cmd.Flags().StringArrayVar(&s.keys, "asset", nil, "save the file with this key (repeatable; keys as --list shows them, such as model_urls.glb)")
	cmd.Flags().BoolVar(&s.all, "all", false, "save every file of the task")
	cmd.Flags().BoolVar(&list, "list", false, "list the task's files and what -o does with each; save nothing")
	cmd.RunE = RunE(func(ctx context.Context, inv *Invocation, args []string) (any, []output.Warning, error) {
		id := strings.TrimSpace(args[0])
		s.download, s.src = true, src
		switch {
		case id == "":
			return nil, nil, output.Errorf(output.CodeUsage, "the task id is empty")
		case list && (s.output != "" || len(s.keys) > 0 || s.all):
			return nil, nil, output.Errorf(output.CodeUsage, "--list saves nothing; it takes no -o, --asset or --all")
		case !list && s.output == "":
			return nil, nil, output.Errorf(output.CodeUsage, "-o is required: a directory, or a file path for one file")
		case len(s.keys) > 0 && s.all:
			return nil, nil, output.Errorf(output.CodeUsage, "--asset and --all cannot be used together")
		}
		if err := files.CheckFileName(s.output); err != nil {
			return nil, nil, err
		}
		x := newExecutor(inv)
		cred, err := x.Credential(ctx)
		if err != nil {
			return nil, nil, err
		}
		call := exec.Call{Method: http.MethodGet, Path: src.path(id)}
		resp, warnings, err := x.Get(ctx, cred, call)
		if err != nil {
			return nil, warnings, exec.Failure(call, err)
		}
		if resp.Status < 200 || resp.Status > 299 {
			return nil, warnings, exec.ResponseError(call, resp, cred, exec.SpecRoute)
		}
		t, err := tasks.ParseTask(resp.Body)
		if err != nil {
			return nil, warnings, &output.Error{Code: output.CodeProtocol, Message: fmt.Sprintf("GET %s returned %v", call.Path, err)}
		}
		var typ struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(t.Raw, &typ)
		view := &downloadResult{TaskID: id, Type: typ.Type, Status: t.Status}

		switch t.Status {
		case "SUCCEEDED":
		case "FAILED", "CANCELED":
			e := taskFailed(t, id)
			e.Result, e.Warnings = view, warnings
			return nil, nil, e
		default:
			wait := src.next(inv, id).Wait
			return nil, nil, &output.Error{
				Code:     output.CodeTimedOut,
				Message:  fmt.Sprintf("task %s is %s: it has no files until it SUCCEEDS", id, t.Status),
				Recovery: &output.Recovery{Action: "wait", Command: wait},
				Hint:     "run this command again once the task SUCCEEDED",
				Result:   view,
				Warnings: warnings,
			}
		}
		if list {
			l, err := files.List(t.Raw, src.assets)
			if err != nil {
				return nil, warnings, err
			}
			return listResult{TaskID: id, Type: typ.Type, Status: t.Status, Files: l}, warnings, nil
		}
		d, more, err := s.run(ctx, inv, t.Raw, id)
		warnings = append(warnings, more...)
		view.Downloads = d
		if err != nil {
			e := output.Classify(err)
			if d != nil {
				e.Result = view
			}
			e.Warnings = append(warnings, e.Warnings...)
			return nil, nil, e
		}
		return view, warnings, nil
	})
	return cmd
}

// downloadResult is the result of meshy download.
type downloadResult struct {
	TaskID    string           `json:"task_id"`
	Type      string           `json:"type"`
	Status    string           `json:"status"`
	Downloads *files.Downloads `json:"downloads,omitempty"`
}

// listResult is the result of meshy download --list.
type listResult struct {
	TaskID string         `json:"task_id"`
	Type   string         `json:"type"`
	Status string         `json:"status"`
	Files  []files.Listed `json:"files"`
}
