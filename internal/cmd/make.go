package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/meshy-dev/meshy-cli/internal/catalog"
	"github.com/meshy-dev/meshy-cli/internal/exec"
	"github.com/meshy-dev/meshy-cli/internal/files"
	"github.com/meshy-dev/meshy-cli/internal/operations"
	"github.com/meshy-dev/meshy-cli/internal/output"
	"github.com/meshy-dev/meshy-cli/internal/tasks"
)

// make chains the documented flows of "give me a 3D model":
//
//	a prompt → text-to-3d preview → text-to-3d refine
//	an image → image-to-3d (textured)
//
// The input alone picks the chain: no step is added, skipped or swapped by
// a guess, and nothing stops between steps to ask. Each create goes through
// the executor like any create (journaled; one whose outcome is unknown, or
// that may have taken effect, is never sent again), each wait is tasks
// wait, and -o saves the last task's files as create --wait -o does. To
// compose anything else, use the API commands.

const (
	flagMaxCredits = "max-credits"
	pricingDocs    = "https://docs.meshy.ai/en/api/pricing"
)

// Credit estimates of the steps make runs, from the price list at
// pricingDocs for the request each step sends (the default ai_model).
// Nothing checks them against the server: they are shown before a run and
// compared with --max-credits, and `meshy balance get` is the account's
// truth.
const (
	creditsTextPreview   = 20 // text-to-3d preview, mesh only
	creditsTextRefine    = 10 // text-to-3d refine, 4K textures
	creditsImageTextured = 30 // image-to-3d with 4K textures, default texture model
)

// makeStep is one create of a chain.
type makeStep struct {
	path    []string // the API command
	action  string   // preview, refine or textured
	label   string   // progress text
	credits int
	// body is the request, given the task id of the step before it ("" for
	// the first step).
	body func(previous string) map[string]any
	// fields are the request's fields in the order a printed command
	// gives them.
	fields []string
}

func (s makeStep) command() string { return strings.Join(s.path, " ") }

// makePlan is the whole chain, computed before anything is sent, so that
// --dry-run and a run show the same steps and the same estimate.
type makePlan struct {
	route string // text or image
	input string
	steps []makeStep
}

func (p makePlan) credits() int {
	n := 0
	for _, s := range p.steps {
		n += s.credits
	}
	return n
}

var (
	// imageExtension makes an argument look like an image file.
	imageExtension = regexp.MustCompile(`(?i)\.(png|jpe?g|webp|gif|bmp)$`)
	// pathPrefix makes an argument look like a path.
	pathPrefix = regexp.MustCompile(`^(\.\.?[/\\]|[/\\]|~[/\\]|[A-Za-z]:[/\\])`)
)

// makeOutput is, as a task object for files.PreflightTask, what the last
// task of every route normally brings: the GLB it asks for and the primary
// preview, which the API may leave out. -o is checked against both before
// the first create; -o x.png saves the preview only if the task has one.
var makeOutput = json.RawMessage(`{"id":"new","output":{"model_urls":{"glb":"https://files.invalid/model.glb"},"thumbnail_url":"https://files.invalid/thumbnail.png"}}`)

// planMake reads the argument as a prompt or an image. An argument shaped
// like a path that names no file is refused rather than sent as a prompt:
// generating "./cat.png" as text would spend credits on a typo.
func planMake(input string) (makePlan, error) {
	value := strings.TrimSpace(input)
	lower := strings.ToLower(value)
	switch {
	case value == "":
		return makePlan{}, output.Errorf(output.CodeUsage, "make needs a prompt or an image")
	case strings.HasPrefix(lower, "data:"):
		return makePlan{}, output.Errorf(output.CodeUsage, "make does not take a data: URI; pass the image as a local file path or an http(s) URL")
	case strings.HasPrefix(lower, "http://"), strings.HasPrefix(lower, "https://"):
		return imagePlan(value), nil
	case pathPrefix.MatchString(value) || imageExtension.MatchString(value):
		if st, err := os.Stat(value); err != nil || !st.Mode().IsRegular() {
			return makePlan{}, output.Errorf(output.CodeUsage,
				"no such image: %s; pass an existing image file or an http(s) URL (an argument shaped like an image path is never sent as a prompt)", value)
		}
		return imagePlan(value), nil
	}
	return textPlan(value), nil
}

func textPlan(prompt string) makePlan {
	return makePlan{route: "text", input: prompt, steps: []makeStep{
		{
			path: []string{"text-to-3d", "create"}, action: "preview", label: "text-to-3d preview (geometry)", credits: creditsTextPreview,
			body: func(string) map[string]any {
				return map[string]any{"mode": "preview", "prompt": prompt, "target_formats": []any{"glb"}}
			},
			fields: []string{"mode", "prompt", "target_formats"},
		},
		{
			path: []string{"text-to-3d", "create"}, action: "refine", label: "text-to-3d refine (textures)", credits: creditsTextRefine,
			body: func(preview string) map[string]any {
				return map[string]any{
					"mode": "refine", "preview_task_id": preview,
					"enable_pbr": true, "texture_resolution": "4k", "target_formats": []any{"glb"},
				}
			},
			fields: []string{"mode", "preview_task_id", "enable_pbr", "texture_resolution", "target_formats"},
		},
	}}
}

func imagePlan(image string) makePlan {
	return makePlan{route: "image", input: image, steps: []makeStep{{
		path: []string{"image-to-3d", "create"}, action: "textured", label: "image-to-3d (geometry and textures)", credits: creditsImageTextured,
		body: func(string) map[string]any {
			return map[string]any{
				"image_url": image, "should_texture": true, "texture_model": "meshy-7",
				"enable_pbr": true, "texture_resolution": "4k", "target_formats": []any{"glb"},
			}
		},
		fields: []string{"image_url", "should_texture", "texture_model", "enable_pbr", "texture_resolution", "target_formats"},
	}}}
}

func newMakeCommand() *cobra.Command {
	var dryRun bool
	var maxCredits int
	var timeout float64
	cmd := &cobra.Command{
		Use:   "make <prompt-or-image>",
		Short: "Generate a 3D model in one command: create, wait, and save it",
		Long: "Generate a textured 3D model from a prompt or an image. A prompt runs the two-step text flow\n" +
			"(text-to-3d preview, then refine with 4K PBR textures); an image (a local file or an http(s) URL)\n" +
			"runs one textured image-to-3d task. Each step is created once and waited for; -o saves the last\n" +
			"task's files. To compose anything else, use the API commands (meshy schema lists them).\n\n" +
			"Billing: may spend credits; --dry-run shows each request and the estimate and sends nothing,\n" +
			"and --max-credits refuses a run whose estimate is higher. A create whose outcome is unknown,\n" +
			"or that may have taken effect, is never sent again.\n\n" +
			"When a step fails or the wait ends early, the tasks already created keep running and stay\n" +
			"in the result (executed), with resume: the create that continues the chain once its input\n" +
			"task SUCCEEDED. Running make again starts a new chain and pays again.\n\n" +
			"Exit codes as for create --wait: 0 when the last task SUCCEEDED, 1 when a task FAILED or was\n" +
			"CANCELED, 8 when --timeout passed first, 130 on Ctrl-C.",
		Example: "  meshy make \"a low-poly fox\" --dry-run\n" +
			"  meshy make \"a low-poly fox\" -o fox.glb\n" +
			"  meshy make ./photo.png -o out/ --max-credits 30",
		Args: cobra.ExactArgs(1),
	}
	cmd.Flags().BoolVar(&dryRun, flagDryRun, false, "print the steps, their requests and the credit estimate, and send nothing")
	cmd.Flags().IntVar(&maxCredits, flagMaxCredits, 0, "refuse to start when the credit estimate is higher than this")
	cmd.Flags().Float64Var(&timeout, flagTimeout, defaultTimeout, "seconds to wait for each step; the task keeps running after it, and the API advises allowing up to 60 min")
	out := addOutputFlag(cmd)
	cmd.RunE = RunE(func(ctx context.Context, inv *Invocation, args []string) (any, []output.Warning, error) {
		budget, err := seconds(flagTimeout, timeout, true)
		if err != nil {
			return nil, nil, err
		}
		save, err := outputFlag(cmd, out, &v2Tasks)
		if err != nil {
			return nil, nil, err
		}
		plan, err := planMake(args[0])
		if err != nil {
			return nil, nil, err
		}
		if cmd.Flags().Changed(flagMaxCredits) && plan.credits() > maxCredits {
			return nil, nil, output.Errorf(output.CodeUsage, "the estimate is %d credits (%s), above --%s %d; nothing was sent",
				plan.credits(), plan.chain(), flagMaxCredits, maxCredits)
		}
		cat, err := catalog.Load()
		if err != nil {
			return nil, nil, err
		}
		x := newExecutor(inv)
		if dryRun {
			return makeDryRun(ctx, cat, x, plan)
		}
		return runMake(ctx, inv, cat, x, plan, budget, save)
	})
	return cmd
}

func (p makePlan) chain() string {
	var parts []string
	for _, s := range p.steps {
		parts = append(parts, s.command()+" "+s.action)
	}
	return strings.Join(parts, ", then ")
}

// request is one step's request; previous is the task id it builds on.
func (s makeStep) request(cat *catalog.Catalog, previous string, dryRun bool) (*catalog.Command, catalog.Request, error) {
	c := cat.Find(s.path)
	if c == nil {
		return nil, catalog.Request{}, fmt.Errorf("make: no API command %s", s.command())
	}
	req := catalog.Request{Path: map[string]string{}, Query: map[string]any{}, Header: map[string]any{}, Body: s.body(previous)}
	if err := files.InlineMedia(c, req.Body, dryRun); err != nil {
		return nil, catalog.Request{}, err
	}
	return c, req, nil
}

// makePlanStep is a step of --dry-run.
type makePlanStep struct {
	Step             int              `json:"step"`
	Command          string           `json:"command"`
	Action           string           `json:"action"`
	EstimatedCredits int              `json:"estimated_credits"`
	Request          exec.PlanRequest `json:"request"`
}

// makeDryRunResult is the result of make --dry-run.
type makeDryRunResult struct {
	DryRun           bool           `json:"dry_run"`
	Route            string         `json:"route"`
	Steps            []makePlanStep `json:"steps"`
	EstimatedCredits int            `json:"estimated_credits"`
	Note             string         `json:"note"`
}

func makeDryRun(ctx context.Context, cat *catalog.Catalog, x *exec.Executor, plan makePlan) (any, []output.Warning, error) {
	res := makeDryRunResult{
		DryRun: true, Route: plan.route, EstimatedCredits: plan.credits(),
		Note: "Estimates only: prices are at " + pricingDocs + ", and `meshy balance get` shows your balance.",
	}
	var warnings []output.Warning
	for i, s := range plan.steps {
		previous := ""
		if i > 0 {
			previous = fmt.Sprintf("<step %d task id>", i)
		}
		c, req, err := s.request(cat, previous, true)
		if err != nil {
			return nil, warnings, err
		}
		r, more, err := x.Run(ctx, c, req, exec.Options{DryRun: true})
		warnings = append(warnings, more...)
		if err != nil {
			return nil, warnings, err
		}
		res.Steps = append(res.Steps, makePlanStep{
			Step: i + 1, Command: s.command(), Action: s.action, EstimatedCredits: s.credits, Request: r.(exec.Plan).Request,
		})
	}
	return res, warnings, nil
}

// makeExecuted is a step whose create was sent.
type makeExecuted struct {
	Step        int    `json:"step"`
	Command     string `json:"command"`
	Action      string `json:"action"`
	OperationID string `json:"operation_id"`
	// State is the create's: accepted, rejected or unknown.
	State operations.State `json:"state"`
	// TaskID is null when the create was refused or its outcome is
	// unknown.
	TaskID *string `json:"task_id"`
	// Status is the task's last status read; null when none was read.
	Status *string `json:"status"`
}

// makePending is a step that has no task: not sent yet, or refused.
type makePending struct {
	Step             int    `json:"step"`
	Command          string `json:"command"`
	Action           string `json:"action"`
	EstimatedCredits int    `json:"estimated_credits"`
}

// makeResult is the result of make, and of its error: what was sent, what
// has no task, and the last task make created as tasks wait reports it.
type makeResult struct {
	Route            string         `json:"route"`
	Executed         []makeExecuted `json:"executed"`
	PendingSteps     []makePending  `json:"pending_steps"`
	EstimatedCredits int            `json:"estimated_credits"`
	// Resume is the create that continues the chain, to run once the task
	// it names SUCCEEDED; null when nothing can be continued safely.
	Resume *string `json:"resume"`
	// The last task make created, as tasks wait reports it.
	TaskID     string                 `json:"task_id,omitempty"`
	Task       *tasks.Task            `json:"task"`
	Submission *operations.Submission `json:"submission,omitempty"`
	Wait       *waitInfo              `json:"wait,omitempty"`
	Next       *nextCommands          `json:"next,omitempty"`
	Downloads  *files.Downloads       `json:"downloads,omitempty"`
}

func runMake(ctx context.Context, inv *Invocation, cat *catalog.Catalog, x *exec.Executor, plan makePlan, budget time.Duration, save *saveFiles) (any, []output.Warning, error) {
	res := &makeResult{Route: plan.route, Executed: []makeExecuted{}, PendingSteps: []makePending{}, EstimatedCredits: plan.credits()}
	for i, s := range plan.steps {
		res.PendingSteps = append(res.PendingSteps, makePending{Step: i + 1, Command: s.command(), Action: s.action, EstimatedCredits: s.credits})
	}
	var warnings []output.Warning
	// fail keeps what ran in the error's result, whatever the error.
	fail := func(err error) (any, []output.Warning, error) {
		e, ok := errors.AsType[*output.Error](err)
		if !ok {
			e = output.Classify(err)
		}
		e.Result = res
		e.Warnings = append(warnings, e.Warnings...)
		if inv.Format == output.Pretty && res.Resume != nil {
			// Pretty prints no result: the command that continues the chain
			// is a hint line of its own, after the error's own hint.
			more := fmt.Sprintf("once task %s SUCCEEDED, continue with: %s", res.TaskID, *res.Resume)
			if e.Hint != "" {
				more = e.Hint + "\nhint: " + more
			}
			e.Hint = more
		}
		return nil, nil, e
	}

	previous := ""
	for i, s := range plan.steps {
		last := i == len(plan.steps)-1
		c, req, err := s.request(cat, previous, false)
		if err != nil {
			return fail(err)
		}
		if inv.Format == output.Pretty {
			fmt.Fprintf(inv.Stderr, "make: step %d/%d, %s\n", i+1, len(plan.steps), s.label)
		}
		var o exec.Options
		if i == 0 && save != nil {
			// A path that would be refused once the tasks are paid for is
			// refused before the first create.
			out := save.output
			o.BeforeSubmit = func() error { return files.PreflightTask(out, inv.Globals.Workspace, makeOutput) }
		}
		r, more, err := x.Run(ctx, c, req, o)
		warnings = append(warnings, more...)
		if err != nil {
			e, ok := errors.AsType[*output.Error](err)
			if !ok {
				return fail(err)
			}
			created, ok := e.Result.(exec.CreateResult)
			if !ok {
				return fail(err)
			}
			sub := created.Submission
			switch sub.State {
			case operations.NotSubmitted:
				// Nothing left this machine: the step has no task, and
				// resume (if any) still holds.
			case operations.Rejected:
				res.Executed = append(res.Executed, makeExecuted{Step: i + 1, Command: s.command(), Action: s.action,
					OperationID: sub.OperationID, State: sub.State})
			default:
				// The step may have created a task, or did: sending it
				// again could pay twice, so nothing is offered to resume.
				res.Executed = append(res.Executed, makeExecuted{Step: i + 1, Command: s.command(), Action: s.action,
					OperationID: sub.OperationID, State: sub.State, TaskID: sub.TaskID})
				res.PendingSteps = res.PendingSteps[1:]
				res.Resume = nil
				// The last task make created stays the one reported until
				// this step has a task id of its own.
				if sub.TaskID != nil {
					res.TaskID, res.Submission, res.Task, res.Wait, res.Downloads, res.Next = *sub.TaskID, &sub, nil, nil, nil, v2Tasks.next(inv, *sub.TaskID)
				} else if i == 0 {
					res.Submission = &sub
				}
			}
			return fail(err)
		}
		created := r.(exec.CreateResult)
		sub := created.Submission
		id := *sub.TaskID
		res.Executed = append(res.Executed, makeExecuted{Step: i + 1, Command: s.command(), Action: s.action,
			OperationID: sub.OperationID, State: sub.State, TaskID: sub.TaskID})
		res.PendingSteps = res.PendingSteps[1:]
		res.TaskID, res.Submission, res.Task, res.Wait, res.Next, res.Resume = id, &sub, nil, nil, nil, nil
		if !last {
			res.Resume = makeResume(inv, cat, plan.steps[i+1], id, save)
		}

		cred, err := x.Credential(ctx)
		if err != nil {
			e := output.Classify(err)
			e.Message += fmt.Sprintf(" (task %s was created and keeps running; `%s` waits for it)", id, v2Tasks.next(inv, id).Wait)
			res.Next = v2Tasks.next(inv, id)
			return fail(e)
		}
		var stepSave *saveFiles
		if last {
			stepSave = save
		}
		w, more, err := waitForTask(ctx, inv, x, cred, &v2Tasks, id, budget, &sub, stepSave)
		warnings = append(warnings, more...)
		view, _ := w.(*waitResult)
		if e, ok := errors.AsType[*output.Error](err); ok {
			view, _ = e.Result.(*waitResult)
			// fail puts them back after the ones gathered so far.
			warnings = append(warnings, e.Warnings...)
			e.Warnings = nil
		}
		if view != nil {
			res.Task, res.Wait, res.Next, res.Downloads = view.Task, &view.Wait, view.Next, view.Downloads
			if view.Task != nil {
				status := view.Task.Status
				res.Executed[len(res.Executed)-1].Status = &status
				if status == "FAILED" || status == "CANCELED" {
					res.Resume = nil
				}
			}
		}
		if err != nil {
			return fail(err)
		}
		previous = id
	}
	return res, warnings, nil
}

// makeResume is the create that sends step s on top of the task previous,
// as make would have: with --wait, and with -o and what goes with it when
// this run saves files at the end.
func makeResume(inv *Invocation, cat *catalog.Catalog, s makeStep, previous string, save *saveFiles) *string {
	c := cat.Find(s.path)
	if c == nil {
		return nil
	}
	words := append([]string{"meshy"}, s.path...)
	body := s.body(previous)
	for _, field := range s.fields {
		v, ok := body[field]
		p := c.Param(field)
		if !ok || p == nil {
			continue
		}
		flag := "--" + p.Name
		switch v := v.(type) {
		case bool:
			words = append(words, flag+"="+strconv.FormatBool(v))
		case []any:
			for _, item := range v {
				words = append(words, flag, files.ShellWord(fmt.Sprint(item)))
			}
		default:
			words = append(words, flag, files.ShellWord(fmt.Sprint(v)))
		}
	}
	words = append(words, "--"+flagWait)
	if save != nil {
		words = append(words, save.flags(inv)...)
	} else {
		words = append(words, credentialFlags(inv)...)
	}
	cmd := strings.Join(words, " ")
	return &cmd
}
