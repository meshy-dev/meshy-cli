package cmd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/spf13/cobra"

	"github.com/meshy-dev/meshy-cli/internal/auth"
	"github.com/meshy-dev/meshy-cli/internal/credential"
	"github.com/meshy-dev/meshy-cli/internal/exec"
	"github.com/meshy-dev/meshy-cli/internal/files"
	"github.com/meshy-dev/meshy-cli/internal/output"
	"github.com/meshy-dev/meshy-cli/internal/tasks"
)

// flagOutput is -o. overlay/cli.yaml reserves it, so no generated
// parameter takes the name.
const flagOutput = "output"

const outputUsage = "save the task's files once it SUCCEEDED: in this directory, with a meta.json sidecar, or, for a path ending in an extension (car.glb), the one file of that format; run one download at a time into a directory, and leave it and --workspace in place while it runs; when the API sent no link to the task's files, a login asks it for the model's (the GLB, or the format the path names), and saving fails, with nothing saved, when that is refused or the credential is an API key, unless the path names a file the API did link, such as a .png for the preview"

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

// run saves the files of task id, which x read.
func (s saveFiles) run(ctx context.Context, inv *Invocation, x *exec.Executor, task json.RawMessage, id string) (*files.Downloads, []output.Warning, error) {
	rerun := s.rerun(inv, id)
	d, warnings, err := files.Download(ctx, files.Request{
		Task:      task,
		Output:    s.output,
		Workspace: inv.Globals.Workspace,
		Keys:      s.keys,
		All:       s.all,
		Rerun:     rerun,
		Client:    assetClient,
		Getenv:    inv.Getenv,
		Assets:    s.source().assets,
		Link:      s.link(x, id, rerun),
	})
	if errors.Is(err, files.ErrLinksWithheld) {
		withheldFrom(inv, x, id, rerun, output.Classify(err))
	}
	return d, warnings, err
}

// link is files.Request.Link for task id, which x read: it asks the API's
// download operation (POST /v2/tasks/{id}/download) for the link of a file
// the task object came without. Some tasks' files are handed out only that
// way, each download checked against the account's plan as the Meshy
// website checks it: a task made in a Meshy connector, for one. The
// operation takes an OAuth login alone, so link is nil for an API key, for
// a login held to permissions without downloadScope (withheldFrom says to
// sign in again), and for tasks that are not the v2 API's.
//
// The call is sent once: a link the API issued counts as a download whether
// or not the answer arrived. Executor.Do's one exception stays: a 401, which
// the API answers before it issues anything, is sent again when another
// process refreshed the login. An API without the operation, or a task it
// does not serve, is files.ErrNoGate. A refusal for the plan is a credit
// error whose hint keeps the task: it SUCCEEDED, and rerun saves its files
// once the plan allows.
func (s saveFiles) link(x *exec.Executor, id, rerun string) func(ctx context.Context, format, animation string) (string, error) {
	cred, ok := x.AnsweredBy()
	if !ok || s.source() != &v2Tasks || cred.Kind != credential.OAuth || auth.LacksScope(cred.Secret, downloadScope) {
		return nil
	}
	return func(ctx context.Context, format, animation string) (string, error) {
		// no_zip asks for the model file alone where it is one.
		ask := map[string]any{"format": format, "no_zip": true}
		if animation != "" {
			ask["animation"] = animation
		}
		body, err := json.Marshal(ask)
		if err != nil {
			return "", err
		}
		call := exec.Call{Method: http.MethodPost, Path: v2Tasks.path(id) + "/download", Body: body}
		resp, err := x.Do(ctx, cred, call)
		if err != nil {
			return "", exec.Failure(call, err)
		}
		if resp.Status >= 200 && resp.Status <= 299 {
			var d struct {
				URL string `json:"url"`
			}
			if json.Unmarshal(resp.Body, &d) != nil || d.URL == "" {
				return "", &output.Error{Code: output.CodeProtocol, Message: fmt.Sprintf("%s %s returned no link to the file", call.Method, call.Path)}
			}
			return d.URL, nil
		}
		e := x.ResponseError(call, resp, cred, exec.SpecRoute)
		details, _ := e.Details.(map[string]any)
		code, _ := details["code"].(string)
		switch {
		case resp.Status == http.StatusNotFound, code == "input_task_unsupported":
			return "", files.ErrNoGate
		case code == output.APIPlanUpgradeRequired:
			e.Hint = fmt.Sprintf("Task %s SUCCEEDED and stays in the account, but the account's plan does not download this file: credits do not lift that (plans: https://www.meshy.ai/pricing). "+
				"Once the plan allows, save its files with: %s", id, rerun)
		case code == output.APIScopeNotGranted:
			e.Hint += fmt.Sprintf(" Then save the files of task %s with: %s", id, rerun)
		case strings.HasPrefix(code, output.APIModerationBlocked):
			e.Hint = fmt.Sprintf("Content moderation withholds the files of task %s; the task SUCCEEDED and stays in the account.", id)
		case code == "task_in_progress":
			e.Hint = fmt.Sprintf("The API is still finishing the files of task %s: run the same command again in a moment: %s", id, rerun)
		case code == "parameter_invalid_value":
			e.Hint = fmt.Sprintf("Task %s does not download as .%s. A model downloads as glb, fbx, obj, usdz, stl, 3mf or blend, a rigged character or an animation as glb or fbx; "+
				"name the format with -o <name>.<format>.", id, format)
		}
		return "", e
	}
}

// downloadScope is the permission the API gives a task's file links to
// (overlay/cli.yaml response_scopes, which a login asks for).
const downloadScope = "asset:file:download"

// withheldFrom narrows e, a download refused because task id's files all
// came without a link, when the credential that read the task explains it
// (x.AnsweredBy): an OAuth login held to permissions that leave out
// downloadScope, such as one made before the CLI asked for it, or one whose
// approval unticked it. e is then an auth error whose recovery signs that
// login in again, and whose hint then saves the same task's files with
// rerun, which keeps this run's credential flags: a create already paid for
// is not sent again. A host app's credential (DSH_MESHY_CREDENTIAL) is
// signed in again in the host app, which hands the new one over.
func withheldFrom(inv *Invocation, x *exec.Executor, id, rerun string, e *output.Error) {
	c, ok := x.AnsweredBy()
	if !ok || c.Kind != credential.OAuth || !auth.LacksScope(c.Secret, downloadScope) {
		return
	}
	e.Code = output.CodeAuth
	e.Message = fmt.Sprintf("the API sent no link to the files of task %s: the login it was read with does not have the permission to download files (%s) (nothing was downloaded)", id, downloadScope)
	e.Recovery = &output.Recovery{Action: "login"}
	signIn, keep, then := "Sign in again", "the permission to download files", "then"
	switch c.Source {
	case string(auth.SourceFile):
		command, login := signInAgain(inv, x, c.Profile)
		signIn += " with " + login
		e.Recovery.Command = command
		switch s, err := inv.runSiteOf(); {
		case err == nil && s.From == auth.BaseURLFlag && command == "":
			// --base-url-v2 chose the site that answered. The login does not
			// carry it, and without the variable set to that site it would
			// sign in elsewhere (the production file, under the same name).
			signIn = "With " + auth.BaseURLEnv + " set to " + s.BaseURL + ", sign in again with " + login
		case strings.TrimSpace(inv.Getenv(auth.BaseURLEnv)) != "":
			// The variable chose the site that answered; the login and the
			// save go there only while it stays.
			keep = auth.BaseURLEnv + " as it is and " + keep
		}
	case string(auth.SourceHost):
		// The host app holds the login and hands each call its token: a
		// login made here would not replace it.
		signIn += " in the host app that sets " + auth.HostCredentialEnv
		then = "then, once it hands over the new credential,"
	}
	e.Hint = fmt.Sprintf("%s, keeping %s; %s save the files of task %s with: %s", signIn, keep, then, id, rerun)
}

// signInAgain is how to sign the stored login profile in again on the site
// x sent to, the one that answered: command when it can be run as it is
// (auth.Resolver.Relogin: the production file, a name needing no quotes),
// else "", and login, the command for a person to copy, which is command
// when there is one. login always names the profile, quoted for a POSIX
// shell when it must be, and on a production site that site's region,
// since a login without --region goes to the active profile's site. With
// MESHY_BASE_URL_V2 set, a login goes where the variable points, the site
// that answered, as long as it stays set (withheldFrom says so). Nothing is
// read from the credentials file, which another login may have replaced
// since.
func signInAgain(inv *Invocation, x *exec.Executor, profile string) (command, login string) {
	login = "meshy auth login --profile " + files.ShellWord(profile)
	base, err := x.BaseURL()
	if err != nil {
		return "", login
	}
	if command, _ = inv.Auth().Relogin(base, profile, &auth.Profile{Region: string(auth.RegionOf(base))}); command != "" {
		return command, command
	}
	if !auth.IsNonProdBaseURL(base) {
		login += " --region " + string(cmp.Or(auth.RegionOf(base), auth.RegionGlobal))
	}
	return "", login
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

// credentialFlags are the flags that chose this run's site and credential,
// for a command it prints to be run again: --base-url-v2 with the run's API
// base when MESHY_BASE_URL_V2, MESHY_REGION or that flag chose it, since a
// variable set for one command does not reach the shell that runs the
// printed one (the region of a stored login comes with --profile, and the
// default needs nothing); --profile with the stored profile the run's
// credentials come from, also when that was the active one, which another
// run takes only while it stays active (a login made meanwhile can make
// another account's profile active); and --api-key-file. --profile comes
// after --base-url-v2 (loginChangedHint replaces it). Call it once the run
// has resolved its credential.
func credentialFlags(inv *Invocation) []string {
	var flags []string
	if s, err := inv.runSiteOf(); err == nil {
		switch s.From {
		case auth.BaseURLFlag, auth.BaseURLEnv, auth.RegionEnv:
			flags = append(flags, auth.BaseURLFlag, baseWord(s.BaseURL))
		}
	}
	stored, _ := inv.storedProfile()
	if p := cmp.Or(inv.Globals.Profile, stored); p != "" {
		flags = append(flags, "--profile", files.ShellWord(p))
	}
	if inv.Globals.APIKeyFile != "" {
		flags = append(flags, "--api-key-file", files.ShellWord(absPath(inv.Globals.APIKeyFile)))
	}
	return flags
}

// plainWindowsBase is an API base that cmd and PowerShell both read as it
// is: letters, digits, _ . / : ~ - %, and the brackets of an IPv6 host. A %
// stays as typed at a cmd prompt unless it and the next one name a variable
// that is set.
var plainWindowsBase = regexp.MustCompile(`^[A-Za-z0-9_./:~%\[\]-]+$`)

// cmdVariable is a % pair around a variable every cmd prompt sets, which cmd
// reads as its value inside double quotes too: %CD%81, an escape of a base,
// would become the current directory and 81.
var cmdVariable = regexp.MustCompile(`(?i)%(cd|date|time|random|errorlevel|cmdextversion|cmdcmdline|highestnumanodenumber)(:[^%]*)?%`)

// baseWord is base as a printed command carries it: as files.ShellWord
// writes it, except on Windows, where the PowerShell quotes ShellWord adds
// would reach the CLI from cmd as part of the value. There a base
// plainWindowsBase matches stays bare, and one with & ' ( ) , ; or the like
// goes in double quotes, which cmd and PowerShell both keep it whole in and
// the CLI's argument parser takes off. A base with a $ or a backtick, which
// PowerShell expands in double quotes, with a " or \, which end or escape
// them, with one PowerShell takes for a " (“ ” „), or with a cmdVariable
// keeps the PowerShell quotes: no quoting carries it in both.
func baseWord(base string) string {
	switch {
	case filepath.Separator != '\\' || cmdVariable.MatchString(base):
	case plainWindowsBase.MatchString(base):
		return base
	case !strings.ContainsAny(base, "$`\"\\\u201c\u201d\u201e"):
		return `"` + base + `"`
	}
	return files.ShellWord(base)
}

// sanitizeBaseURL strips embedded URL userinfo, query parameters and
// fragments before printing an API base in a lookup or help command.
func sanitizeBaseURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/")
}

// lookupSiteFlags are the shell-safe site selection flags (--base-url-v2 and
// --profile) that chose rc's catalog, without any credential or key-file
// flags. Printed lookup commands carry them so help and schema target the
// same site the failing invocation used.
func lookupSiteFlags(rc *runCatalog) []string {
	if rc == nil {
		return nil
	}
	var flags []string
	if rc.siteErr == nil && rc.site != nil {
		switch rc.site.From {
		case auth.BaseURLFlag, auth.BaseURLEnv, auth.RegionEnv:
			if clean := sanitizeBaseURL(rc.site.BaseURL); clean != "" {
				flags = append(flags, auth.BaseURLFlag, baseWord(clean))
			}
		}
	}
	if p := strings.TrimSpace(rc.siteFlags.profile); p != "" {
		flags = append(flags, "--profile", files.ShellWord(p))
	}
	return flags
}

// reconcileCommand is the list a create of src whose outcome is unknown is
// looked for in, read with the same credential, or it shows another
// account's tasks. The executor asks for it once it has the credential.
func reconcileCommand(inv *Invocation, src *taskSource) func() string {
	return func() string {
		return strings.Join(append([]string{src.group, "list"}, credentialFlags(inv)...), " ")
	}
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
		"Some tasks come without links to their files (one made in a Meshy connector, for example): the\n"+
		"API hands those out one at a time, each counted as a download on the account's plan, as one from\n"+
		"the Meshy website is. A login asks for the link of each file it saves: -o <dir> saves the GLB\n"+
		"with the preview, -o <name>.<format> or --asset model_urls.<format> another format, and of a\n"+
		"rigged character --asset basic_animations.walking_glb_url a clip. --list and --all know only\n"+
		"the files that came with links, so --all saves the GLB too. A format the API sends as a ZIP of\n"+
		"the model and the files it needs is saved as <name>.<format>.zip. An API key cannot ask.\n\n"+
		"Exit codes: 0 when every file was saved; 1 when the task FAILED or was CANCELED, or SUCCEEDED but\n"+
		"the API sent no link to its files (at most to its previews) and gave none when asked, which saves\n"+
		"nothing (a preview that --asset or a file path names is still saved); 3 when that is\n"+
		"because the login the task was read with lacks the permission to download files (sign in again); 9\n"+
		"when the account's plan does not download the file (error.details.code plan_upgrade_required); 8\n"+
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
			return nil, warnings, x.ResponseError(call, resp, cred, exec.SpecRoute)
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
		d, more, err := s.run(ctx, inv, x, t.Raw, id)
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
