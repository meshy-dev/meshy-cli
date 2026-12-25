package cmd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/meshy-dev/meshy-cli/internal/auth"
	"github.com/meshy-dev/meshy-cli/internal/catalog"
	"github.com/meshy-dev/meshy-cli/internal/credential"
	"github.com/meshy-dev/meshy-cli/internal/exec"
	"github.com/meshy-dev/meshy-cli/internal/files"
	"github.com/meshy-dev/meshy-cli/internal/operations"
	"github.com/meshy-dev/meshy-cli/internal/output"
	"github.com/meshy-dev/meshy-cli/internal/tasks"
)

// The flags of the commands that follow a task. overlay/cli.yaml reserves
// them, so no generated parameter takes these names.
const (
	flagWait        = "wait"
	flagTimeout     = "timeout"
	flagIdleTimeout = "idle-timeout"
)

// Defaults, in seconds, as in the 0.x releases.
const (
	defaultTimeout     = 600
	defaultIdleTimeout = 60
)

// pollInterval is the first pause between polls when the server sends no
// Retry-After; the API reference advises 5 seconds.
var pollInterval = 5 * time.Second

const timeoutUsage = "seconds to wait (0 = a single query); the task keeps running after it, and the API advises allowing up to 60 min"

// newWaitCommand is the wait of a task source (tasks wait): its get,
// repeated until the task reaches a final status.
func newWaitCommand(src *taskSource) *cobra.Command {
	var timeout float64
	cmd := &cobra.Command{
		Use:   "wait <id>",
		Short: "Wait for a task to reach a final status",
		Long: "Get the task until it reaches SUCCEEDED, FAILED or CANCELED, pausing between reads as long as\n" +
			"the API's Retry-After says. A read that fails with a 429, a 5xx, a read timeout or a dropped\n" +
			"connection is retried at the next poll; a 401, a 404 or a response that is not a task ends the wait.\n" +
			"Each new status is a line on stderr: a JSON object, or text with --format pretty.\n\n" +
			"Exit codes: 0 when the task SUCCEEDED, 1 when it FAILED or was CANCELED, 8 when --timeout passed\n" +
			"first (the task keeps running; run this again to keep waiting), 130 on Ctrl-C (nothing is deleted).",
		Example: "  " + src.group + " wait 0193…\n  " + src.group + " wait 0193… --timeout 3600",
		Args:    cobra.ExactArgs(1),
	}
	cmd.Flags().Float64Var(&timeout, flagTimeout, defaultTimeout, timeoutUsage)
	out := addOutputFlag(cmd)
	cmd.RunE = RunE(func(ctx context.Context, inv *Invocation, args []string) (any, []output.Warning, error) {
		budget, err := seconds(flagTimeout, timeout, true)
		if err != nil {
			return nil, nil, err
		}
		id := strings.TrimSpace(args[0])
		if id == "" {
			return nil, nil, output.Errorf(output.CodeUsage, "the task id is empty")
		}
		save, err := outputFlag(cmd, out, src)
		if err != nil {
			return nil, nil, err
		}
		x := newExecutor(inv)
		cred, err := x.Credential(ctx)
		if err != nil {
			return nil, nil, err
		}
		return waitForTask(ctx, inv, x, cred, src, id, budget, nil, save)
	})
	return cmd
}

// nextCommands are the commands that pick up a task that may still be
// running.
type nextCommands struct {
	Get    string `json:"get"`
	Wait   string `json:"wait"`
	Stream string `json:"stream,omitempty"`
}

// taskSource is where a kind of task is read, and the commands that read
// it: the v2 tasks, or one stage of a Creative Lab product, which the v2
// tasks do not have.
type taskSource struct {
	// path is a task's API path.
	path func(id string) string
	// group is the command group with its get and wait: "meshy tasks".
	group string
	// download is the command that saves a task's files: "meshy download".
	download string
	// stream says whether the group has a stream command.
	stream bool
	// assets lists a task's files; nil is files.Assets.
	assets func(task json.RawMessage) ([]files.Asset, error)
	// cancels: delete cancels the task rather than deleting it.
	cancels bool
}

var v2Tasks = taskSource{
	path:     func(id string) string { return "/v2/tasks/" + url.PathEscape(id) },
	group:    "meshy tasks",
	download: "meshy download",
	stream:   true,
}

// command is the catalog name of a command of the group: tasks.get.
func (s *taskSource) command(verb string) string {
	return strings.ReplaceAll(strings.TrimPrefix(s.group, rootName+" "), " ", ".") + "." + verb
}

// next are the commands that read the task id on, with the flags that chose
// this run's credential: run with another, a list or a read can miss it.
func (s *taskSource) next(inv *Invocation, id string) *nextCommands {
	cred := credentialFlags(inv)
	with := func(words ...string) string { return strings.Join(append(words, cred...), " ") }
	n := &nextCommands{Get: with(s.group, "get", id), Wait: with(s.group, "wait", id)}
	if s.stream {
		n.Stream = with(s.group, "stream", id, "--format", "ndjson")
	}
	return n
}

// waitResult is the result of tasks wait and create --wait.
type waitResult struct {
	TaskID string `json:"task_id"`
	// Task is the last task read, as the API sent it; null when none was
	// read in time.
	Task *tasks.Task `json:"task"`
	// Submission is the create's, on create --wait.
	Submission *operations.Submission `json:"submission,omitempty"`
	Wait       waitInfo               `json:"wait"`
	// Next is set while the task may still be running.
	Next *nextCommands `json:"next,omitempty"`
	// Downloads is set with -o.
	Downloads *files.Downloads `json:"downloads,omitempty"`
}

type waitInfo struct {
	TimedOut       bool    `json:"timed_out"`
	ElapsedSeconds float64 `json:"elapsed_seconds"`
	Polls          int     `json:"polls"`
	// FailedPolls and LastPollError are set when status requests failed
	// and were retried.
	FailedPolls   int        `json:"failed_polls,omitempty"`
	LastPollError *pollError `json:"last_poll_error,omitempty"`
}

type pollError struct {
	Message    string `json:"message"`
	HTTPStatus *int   `json:"http_status"`
}

// waitForTask polls the task and turns how the wait ended into the result
// or the error: SUCCEEDED is a success; FAILED or CANCELED is task_failed;
// the deadline is timed_out; Ctrl-C is interrupted; a read that ended the
// wait keeps its own error. Every outcome carries the task id and the last
// task read.
//
// With save, the files of a task that SUCCEEDED are saved; a failure to
// save them keeps its own code, with the task in the result.
func waitForTask(ctx context.Context, inv *Invocation, x *exec.Executor, cred credential.Credential, src *taskSource, id string, budget time.Duration, sub *operations.Submission, save *saveFiles) (any, []output.Warning, error) {
	start := time.Now()
	progress := newProgress(inv, id)
	res, err := tasks.Wait(ctx, fetchTask(x, cred, src, id), tasks.WaitOptions{
		Timeout:  budget,
		Interval: pollInterval,
		OnTask:   progress.show,
	})
	view := &waitResult{
		TaskID:     id,
		Task:       res.Task,
		Submission: sub,
		Wait:       waitInfo{TimedOut: res.TimedOut, ElapsedSeconds: elapsedSeconds(start), Polls: res.Polls},
	}
	if res.Task == nil || !res.Task.Terminal() {
		view.Next = nextWith(inv, src, id, save)
	}
	var warnings []output.Warning
	if res.FailedPolls > 0 {
		last := output.Classify(res.LastPollError)
		view.Wait.FailedPolls = res.FailedPolls
		view.Wait.LastPollError = &pollError{Message: last.Message, HTTPStatus: optionalStatus(last.HTTPStatus)}
		warnings = append(warnings, output.Warning{
			Code:    "poll_retried",
			Message: fmt.Sprintf("%d status request(s) failed and were retried at the next poll (last: %s)", res.FailedPolls, last.Message),
		})
	}
	resume := &output.Recovery{Action: "wait", Command: waitCommand(inv, src, id, save)}
	fail := func(e *output.Error) (any, []output.Warning, error) {
		e.Result = view
		e.Warnings = append(warnings, e.Warnings...)
		return nil, nil, e
	}

	switch {
	case err != nil:
		return fail(output.Classify(err))
	case res.Interrupted:
		return fail(&output.Error{
			Code:     output.CodeInterrupted,
			Message:  fmt.Sprintf("interrupted while waiting for task %s; the server keeps running it", id),
			Recovery: resume,
		})
	case res.TimedOut && res.Task == nil:
		msg := fmt.Sprintf("task %s did not answer within %s (no status was received in time", id, budget)
		if res.FailedPolls > 0 {
			msg += fmt.Sprintf("; %d status request(s) failed, last: %s", res.FailedPolls, view.Wait.LastPollError.Message)
		}
		return fail(&output.Error{Code: output.CodeTimedOut, Message: msg + "); the server keeps running it", Recovery: resume})
	case res.TimedOut:
		return fail(&output.Error{
			Code:     output.CodeTimedOut,
			Message:  fmt.Sprintf("task %s did not reach a final status within %s (last status %s); the server keeps running it", id, budget, res.Task.Status),
			Recovery: resume,
		})
	case res.Task.Status != "SUCCEEDED":
		return fail(taskFailed(res.Task, id))
	}
	if save != nil {
		d, more, err := save.run(ctx, inv, x, res.Task.Raw, id)
		view.Downloads = d
		warnings = append(warnings, more...)
		if err != nil {
			return fail(saveFailed(err, id, view))
		}
	}
	return view, warnings, nil
}

// taskFailed is the error of a task that ended FAILED or CANCELED.
func taskFailed(t *tasks.Task, id string) *output.Error {
	msg := fmt.Sprintf("task %s ended as %s", id, t.Status)
	if t.ErrorMessage != "" {
		msg = fmt.Sprintf("task %s %s: %s", id, t.Status, t.ErrorMessage)
	}
	return &output.Error{Code: output.CodeTaskFailed, Message: msg}
}

// fetchTask is one GET of the task, sent once: the wait decides when to
// read again.
func fetchTask(x *exec.Executor, cred credential.Credential, src *taskSource, id string) tasks.Fetch {
	call := exec.Call{Method: http.MethodGet, Path: src.path(id)}
	return func(ctx context.Context) ([]byte, time.Duration, error) {
		resp, err := x.Do(ctx, cred, call)
		if err != nil {
			return nil, 0, exec.Failure(call, err)
		}
		hint, _ := exec.RetryAfter(resp.Header)
		if resp.Status < 200 || resp.Status > 299 {
			return nil, hint, x.ResponseError(call, resp, cred, exec.SpecRoute)
		}
		return resp.Body, hint, nil
	}
}

// newTasksStreamCommand is tasks stream: it follows the task's Server-Sent
// Events until a final status.
func newTasksStreamCommand(c *catalog.Command) *cobra.Command {
	var timeout, idle float64
	use, long := apiHelp(c)
	cmd := &cobra.Command{
		Use:   use,
		Short: c.Summary,
		Long: long + "\n\nThe stream is followed until a final status, --timeout (in total) or --idle-timeout (no\n" +
			"bytes at all; the server's keep-alives count). It is not reopened when it closes early: run\n" +
			"tasks wait to pick the task up. In ndjson, each task event is a line of its own, and the last\n" +
			"line is the outcome.\n\n" +
			"Exit codes: 0 when the task SUCCEEDED, 1 when it FAILED or was CANCELED, 7 when the stream\n" +
			"dropped or went silent, 8 when --timeout passed first, 130 on Ctrl-C.",
		Args: cobra.ExactArgs(len(c.Args)),
	}
	values := addParamFlags(cmd, c)
	cmd.Flags().Float64Var(&timeout, flagTimeout, defaultTimeout, "seconds to follow the stream in total; the task keeps running after it")
	cmd.Flags().Float64Var(&idle, flagIdleTimeout, defaultIdleTimeout, "seconds without any bytes after which the stream is given up")
	dryRun := cmd.Flags().Bool(flagDryRun, false, "print the request that would be sent, and send nothing")
	out := addOutputFlag(cmd)
	cmd.RunE = RunE(func(ctx context.Context, inv *Invocation, args []string) (any, []output.Warning, error) {
		save, err := outputFlag(cmd, out, &v2Tasks)
		if err != nil {
			return nil, nil, err
		}
		total, err := seconds(flagTimeout, timeout, false)
		if err != nil {
			return nil, nil, err
		}
		silence, err := seconds(flagIdleTimeout, idle, false)
		if err != nil {
			return nil, nil, err
		}
		req, err := paramRequest(cmd, c, values, args)
		if err != nil {
			return nil, nil, err
		}
		x := newExecutor(inv)
		if *dryRun {
			return x.Run(ctx, c, req, exec.Options{DryRun: true})
		}
		warnings, err := c.Validate(req)
		if err != nil {
			return nil, warnings, err
		}
		call, err := exec.BuildCall(c, req)
		if err != nil {
			return nil, warnings, err
		}
		cred, err := x.Credential(ctx)
		if err != nil {
			return nil, warnings, err
		}
		inv.startStream()
		r, more, err := followTask(ctx, inv, x, cred, call, args[0], total, silence, save)
		return r, append(warnings, more...), err
	})
	return cmd
}

// streamResult is the result of tasks stream.
type streamResult struct {
	TaskID string `json:"task_id"`
	// Task is the last task event, as the API sent it; null when none
	// arrived.
	Task   *tasks.Task `json:"task"`
	Stream streamInfo  `json:"stream"`
	// Next is set while the task may still be running.
	Next *nextCommands `json:"next,omitempty"`
	// Downloads is set with -o.
	Downloads *files.Downloads `json:"downloads,omitempty"`
}

type streamInfo struct {
	Events int `json:"events"`
	// Ended is how the stream ended: terminal, timeout, idle_timeout,
	// disconnected, error, interrupted or protocol; empty when the request
	// that opens it failed (the error says why).
	Ended          tasks.End `json:"ended"`
	ElapsedSeconds float64   `json:"elapsed_seconds"`
}

// taskEvent is the result of one ndjson event line of tasks stream.
type taskEvent struct {
	Task *tasks.Task `json:"task"`
}

func followTask(ctx context.Context, inv *Invocation, x *exec.Executor, cred credential.Credential, call exec.Call, id string, total, silence time.Duration, save *saveFiles) (any, []output.Warning, error) {
	start := time.Now()
	progress := newProgress(inv, id)
	var warnings []output.Warning
	unknown := map[string]bool{}
	res, err := tasks.Follow(ctx, func(ctx context.Context) (*http.Response, error) {
		return x.Open(ctx, cred, call)
	}, tasks.FollowOptions{
		Timeout:     total,
		IdleTimeout: silence,
		OnTask: func(t *tasks.Task) error {
			// In ndjson the event itself is a line on stdout.
			if inv.Format != output.NDJSON {
				progress.show(t)
			}
			return inv.streamEvent("task", taskEvent{Task: t})
		},
		OnUnknownEvent: func(name string) {
			if !unknown[name] {
				unknown[name] = true
				warnings = append(warnings, output.Warning{Code: "unknown_sse_event", Message: fmt.Sprintf("ignored stream events named %q", name)})
			}
		},
		ErrorEvent: func(status int, body []byte) *output.Error {
			return exec.ResponseError(call, &exec.Response{Status: status, Header: http.Header{}, Body: body}, cred, exec.SpecRoute)
		},
	})
	view := &streamResult{TaskID: id, Task: res.Task, Stream: streamInfo{Events: res.Events, Ended: res.End, ElapsedSeconds: elapsedSeconds(start)}}
	if res.Task == nil || !res.Task.Terminal() {
		view.Next = nextWith(inv, &v2Tasks, id, save)
	}
	resume := &output.Recovery{Action: "wait", Command: waitCommand(inv, &v2Tasks, id, save)}
	fail := func(e *output.Error) (any, []output.Warning, error) {
		e.Result = view
		e.Warnings = append(warnings, e.Warnings...)
		return nil, nil, e
	}
	last := "none"
	if res.Task != nil {
		last = res.Task.Status
	}

	if err != nil {
		return fail(output.Classify(err))
	}
	switch res.End {
	case tasks.EndTerminal:
		if res.Task.Status != "SUCCEEDED" {
			return fail(taskFailed(res.Task, id))
		}
		if save != nil {
			d, more, err := save.run(ctx, inv, x, res.Task.Raw, id)
			view.Downloads = d
			warnings = append(warnings, more...)
			if err != nil {
				return fail(saveFailed(err, id, view))
			}
		}
		return view, warnings, nil
	case tasks.EndTimeout:
		return fail(&output.Error{Code: output.CodeTimedOut, Recovery: resume, Message: fmt.Sprintf(
			"the stream's %s deadline passed (last status %s); the server keeps running the task", total, last)})
	case tasks.EndIdleTimeout:
		return fail(&output.Error{Code: output.CodeNetwork, Recovery: resume, Message: fmt.Sprintf(
			"no bytes arrived on the stream for %s (last status %s)", silence, last)})
	case tasks.EndInterrupted:
		return fail(&output.Error{Code: output.CodeInterrupted, Recovery: resume, Message: fmt.Sprintf(
			"interrupted while streaming task %s; the server keeps running it", id)})
	case tasks.EndDisconnected:
		res.Err.Recovery = resume
	}
	// disconnected, an error event, or a stream that is not one of tasks
	return fail(res.Err)
}

// progress prints on stderr how a task moves while a command waits for it:
// a readable line in the pretty format, and otherwise a progressLine for
// the script or agent that runs the command.
type progress struct {
	w      io.Writer
	id     string
	pretty bool
	last   string
}

func newProgress(inv *Invocation, id string) *progress {
	return &progress{w: inv.Stderr, id: id, pretty: inv.Format == output.Pretty}
}

// progressLine is one line of progress in the json and ndjson formats: a
// JSON object, so that it cannot be taken for the prose stderr also gets.
type progressLine struct {
	// Event is accepted, once the API took a create's task, or status, for
	// each status the task is read in.
	Event  string `json:"event"`
	TaskID string `json:"task_id"`
	// Status is set on a status line.
	Status string `json:"status,omitempty"`
}

// accepted says that the API took the task, before the wait for it starts:
// whoever runs the command knows the id of a paid task even when the
// command is killed and prints no result. In pretty, the first status line
// names the task.
func (p *progress) accepted() {
	if !p.pretty {
		p.line(progressLine{Event: "accepted", TaskID: p.id})
	}
}

// show prints the task's status when it changed; in pretty, also when its
// percentage did.
func (p *progress) show(t *tasks.Task) {
	line := t.Status
	if p.pretty && t.Progress != nil {
		line += fmt.Sprintf(" %d%%", *t.Progress)
	}
	if line == p.last {
		return
	}
	p.last = line
	if p.pretty {
		fmt.Fprintf(p.w, "task %s: %s\n", p.id, line)
		return
	}
	p.line(progressLine{Event: "status", TaskID: p.id, Status: t.Status})
}

// line writes l. A reader that has closed stderr (one that wanted only the
// first line, say) misses it and no more: without the Notify, Go ends the
// process on a write to a stderr nobody reads, and a paid task's result
// would never reach stdout.
func (p *progress) line(l progressLine) {
	b, err := output.Marshal(l, output.NDJSON)
	if err != nil {
		return
	}
	broken := make(chan os.Signal, 1)
	signal.Notify(broken, syscall.SIGPIPE)
	defer signal.Stop(broken)
	_, _ = p.w.Write(b)
}

// taskResult is the result of tasks get: the task object under task.
type taskResult struct {
	Task json.RawMessage `json:"task"`
	// Downloads is set with -o.
	Downloads *files.Downloads `json:"downloads,omitempty"`
}

// saveGot is tasks get -o: the task's files when it SUCCEEDED, and only a
// warning otherwise, since a get of a task in any status is a successful
// query.
func saveGot(ctx context.Context, inv *Invocation, x *exec.Executor, r taskResult, id string, save saveFiles, warnings []output.Warning) (any, []output.Warning, error) {
	t, err := tasks.ParseTask(r.Task)
	if err != nil {
		return nil, warnings, &output.Error{Code: output.CodeProtocol, Message: fmt.Sprintf("GET %s returned %v", save.source().path(id), err), Result: r}
	}
	if t.Status != "SUCCEEDED" {
		r.Downloads = files.NotReady()
		return r, append(warnings, notReady(inv, id, t.Status, save)), nil
	}
	d, more, err := save.run(ctx, inv, x, t.Raw, id)
	r.Downloads = d
	warnings = append(warnings, more...)
	if err != nil {
		e := saveFailed(err, id, r)
		e.Warnings = append(warnings, e.Warnings...)
		return nil, nil, e
	}
	return r, warnings, nil
}

// outputFlag is the saveFiles of -o for tasks of src, or nil when it was
// not given.
func outputFlag(cmd *cobra.Command, out *string, src *taskSource) (*saveFiles, error) {
	if !cmd.Flags().Changed(flagOutput) {
		return nil, nil
	}
	if *out == "" {
		return nil, output.Errorf(output.CodeUsage, "-o is empty")
	}
	if err := files.CheckFileName(*out); err != nil {
		return nil, err
	}
	return &saveFiles{output: *out, src: src}, nil
}

// taskDeleted is the result of tasks delete.
type taskDeleted struct {
	TaskID  string `json:"task_id"`
	Deleted bool   `json:"deleted"`
}

// taskCanceled is the result of a delete that cancels the task.
type taskCanceled struct {
	TaskID   string `json:"task_id"`
	Canceled bool   `json:"canceled"`
}

// shapeResult turns the executor's result of tasks get and tasks delete
// into theirs; any other command's result passes through unchanged.
func shapeResult(inv *Invocation, c *catalog.Command, src *taskSource, args []string, result any, err error) (any, error) {
	switch c.Name() {
	case src.command("get"):
		if raw, ok := result.(json.RawMessage); ok && err == nil {
			return taskResult{Task: raw}, nil
		}
	case src.command("delete"):
		id := args[0]
		if err == nil && src.cancels {
			return taskCanceled{TaskID: id, Canceled: true}, nil
		}
		if err == nil {
			return taskDeleted{TaskID: id, Deleted: true}, nil
		}
		// A running task cannot be deleted (409): its credits are spent,
		// so the way on is to wait for its result.
		if e, ok := errors.AsType[*output.Error](err); ok && e.Code == output.CodeConflict {
			e.Message += fmt.Sprintf(" (task %s was not deleted)", id)
			e.Recovery = &output.Recovery{Action: "wait", Command: src.next(inv, id).Wait}
			e.Result = taskDeleted{TaskID: id}
		}
	}
	return result, err
}

// seconds reads a flag in seconds: a number a duration can hold, at least
// 0 when zero is allowed and above 0 otherwise. NaN fails every comparison
// and the infinities fail the range, so neither gets through.
func seconds(flag string, v float64, zeroOK bool) (time.Duration, error) {
	ok := v <= math.MaxInt64/float64(time.Second) && (v > 0 || (zeroOK && v == 0))
	if !ok {
		bound := "above 0"
		if zeroOK {
			bound = ">= 0"
		}
		return 0, output.Errorf(output.CodeUsage, "--%s must be a finite number of seconds %s (got %v)", flag, bound, v)
	}
	return time.Duration(v * float64(time.Second)), nil
}

func elapsedSeconds(start time.Time) float64 {
	return math.Round(time.Since(start).Seconds()*100) / 100
}

func optionalStatus(status int) *int {
	if status == 0 {
		return nil
	}
	return &status
}

// createAndWait waits for the task a create just submitted (or replayed),
// with the create's submission in the result.
func createAndWait(ctx context.Context, inv *Invocation, x *exec.Executor, src *taskSource, result any, warnings []output.Warning, budget time.Duration, save *saveFiles) (any, []output.Warning, error) {
	created, ok := result.(exec.CreateResult)
	if !ok || created.Submission.TaskID == nil {
		return nil, warnings, fmt.Errorf("the create returned no task id to wait for: %v", result)
	}
	sub := created.Submission
	id := *sub.TaskID
	newProgress(inv, id).accepted()
	cred, err := x.Credential(ctx)
	if err != nil {
		// The task exists: keep its id, the submission and the commands
		// that pick it up, so that nobody creates it again. A recovery
		// that runs the same command again (a login of the same account
		// replaced it meanwhile, the credentials lock) could create it
		// again: it waits for it instead. So does a login of the same
		// account on the same site whose profile is no longer the active
		// one: wait names that profile. A login that may be another
		// account's, or on another site, cannot wait for it: the task is
		// the first account's, on the first site.
		wait := waitCommand(inv, src, id, save)
		next := nextWith(inv, src, id, save)
		e := output.Classify(err)
		switch {
		case rerunsCreate(e) || errors.Is(err, auth.ErrSameAccountLogin):
			waitInstead(e, wait)
		case errors.Is(err, auth.ErrLoginChanged):
			// The login changed, and another run may not be the account
			// and site that created the task: no output carries a command
			// to run as it is. Not even result.next, though the task may
			// still be running (an exception to D-034): its commands would
			// read the task as another account, whose answer (404) reads as
			// "no such task" to a caller that might create it again.
			base, _ := x.BaseURL()
			e.Message += fmt.Sprintf(" (task %s was created on %s and keeps running under the account this command started with)", id, base)
			stored, kind := inv.storedProfile()
			e.Hint = loginChangedHint(id, base, cmp.Or(inv.Globals.Profile, stored), kind, wait)
			next = nil
		}
		if next != nil {
			e.Message += fmt.Sprintf(" (task %s was created and keeps running; `%s` waits for it)", id, wait)
		}
		e.Result = &waitResult{TaskID: id, Submission: &sub, Next: next}
		e.Warnings = append(warnings, e.Warnings...)
		return nil, nil, e
	}
	r, more, err := waitForTask(ctx, inv, x, cred, src, id, budget, &sub, save)
	warnings = append(warnings, more...)
	if e, ok := errors.AsType[*output.Error](err); ok {
		// The one read of --timeout 0 that failed on a dropped connection,
		// a 429 or a 5xx would be retried by running this command again,
		// which could create another task.
		if rerunsCreate(e) {
			waitInstead(e, waitCommand(inv, src, id, save))
		}
		e.Warnings = append(warnings, e.Warnings...)
		return nil, nil, e
	}
	return r, warnings, err
}

// loginChangedHint is the hint for task id, created on base as the login
// profile held when the run started, which another login has since removed
// or replaced. wait, the command that waits for the task, names profile,
// which no longer holds that login. The hint says what another profile needs
// to read the task: that account, on base, under a profile of its own, with
// the kind of credential the run used (kind: the Creative Lab API refuses a
// login's token). It waits with that profile: <name> stands for it, so it is
// not a command to run as it is. It gives no login to copy: one with
// --with-key would leave the key in the shell's history. Signing the account
// in under profile again would replace the login another process stored
// there.
func loginChangedHint(id, base, profile string, kind auth.Kind, wait string) string {
	with := "a sign-in through the browser"
	if kind == auth.KindAPIKey {
		with = "an API key"
	}
	// The run's profile is the last flag of every command it prints
	// (credentialFlags): a stored login takes no --api-key-file.
	if old := " --profile " + files.ShellWord(profile); strings.HasSuffix(wait, old) {
		wait = strings.TrimSuffix(wait, old) + " --profile <name>"
	}
	return fmt.Sprintf("Task %s belongs to the account this command started with, on %s, and profile '%s' no longer holds that login. "+
		"To wait for it, sign that account in on that site, under a profile of its own, with the kind of credential this command used (%s), then run: %s",
		id, base, profile, with, wait)
}

// rerunsCreate reports whether e's recovery, after a create was accepted,
// is to run the command again: a retry, or retryable.
func rerunsCreate(e *output.Error) bool {
	return e.Retryable || (e.Recovery != nil && e.Recovery.Action == "retry")
}

// waitInstead makes e's recovery wait for the task the create submitted,
// with wait, the command that does it. e keeps its code and exit code.
func waitInstead(e *output.Error, wait string) {
	e.Retryable, e.Recovery = false, &output.Recovery{Action: "wait", Command: wait}
	e.Hint = fmt.Sprintf("Run: %s  (running the create again could create another task)", wait)
}
