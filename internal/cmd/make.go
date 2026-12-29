package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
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

// make runs the documented flow of "give me a 3D model" as one create:
//
//	a prompt → text-to-3d in one call (textured)
//	an image → image-to-3d (textured)
//
// The input alone picks the route: nothing is guessed, and nothing stops to
// ask. The create goes through the executor like any create (journaled; one
// whose outcome is unknown, or that may have taken effect, is never sent
// again), and the wait and -o are create --wait's. To compose anything
// else, use the API commands.

const (
	flagMaxCredits = "max-credits"
	pricingDocs    = "https://docs.meshy.ai/en/api/pricing"
	modelsDocs     = "https://docs.meshy.ai/en/api/v2/models"
)

// Credit estimates of the create make sends, from the price list at
// pricingDocs (the default ai_model, texture_model meshy-7). Nothing checks
// them against the server: they are shown before a run and compared with
// --max-credits, and `meshy balance get` is the account's truth.
const (
	creditsTextTextured  = 30 // text-to-3d in one call with 4K textures
	creditsImageTextured = 30 // image-to-3d with 4K textures
)

// makePlan is the create make sends, computed before anything is sent, so
// that --dry-run and a run show the same request and the same estimate.
type makePlan struct {
	route   string   // text or image
	path    []string // the API command
	credits int
	body    map[string]any
}

func (p makePlan) command() string { return strings.Join(p.path, " ") }

var (
	// imageExtension makes an argument look like an image file.
	imageExtension = regexp.MustCompile(`(?i)\.(png|jpe?g|webp|gif|bmp)$`)
	// pathPrefix makes an argument look like a path.
	pathPrefix = regexp.MustCompile(`^(\.\.?[/\\]|[/\\]|~[/\\]|[A-Za-z]:[/\\])`)
)

// makeOutput is, as a task object for files.PreflightTask, what the task of
// either route normally brings: the GLB it asks for and the primary
// preview, which the API may leave out. -o is checked against both before
// the create; -o x.png saves the preview only if the task has one.
var makeOutput = json.RawMessage(`{"id":"new","output":{"model_urls":{"glb":"https://files.invalid/model.glb"},"thumbnail_url":"https://files.invalid/thumbnail.png"}}`)

// planMake reads the argument as a prompt or an image. An argument that
// names a file is that image, whatever its name (one that is not an image
// is refused before the create). An argument shaped like a path that names
// no file is refused rather than sent as a prompt: generating "./cat.png"
// as text would spend credits on a typo.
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
	}
	// Windows drops a path's trailing spaces and dots, so an argument with
	// spaces around it or a dot at its end may name a file it does not
	// spell. When it names one, as given or trimmed, make refuses rather
	// than pay for either reading, the same on every system.
	if bare := strings.TrimRight(value, ". "); value != input || bare != value {
		if isFile(input) || isFile(value) || isFile(bare) {
			return makePlan{}, output.Errorf(output.CodeUsage,
				"%q could be a prompt or a file; drop the spaces around it and any dot at its end to send the file, or use text-to-3d create or image-to-3d create", input)
		}
	}
	if isFile(value) {
		return imagePlan(value), nil
	}
	if pathPrefix.MatchString(value) || imageExtension.MatchString(value) {
		return makePlan{}, output.Errorf(output.CodeUsage,
			"no such image: %s; pass an existing image file or an http(s) URL (an argument shaped like an image path is never sent as a prompt)", value)
	}
	return textPlan(value), nil
}

func isFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

// textPlan and imagePlan send the same textured request: 4K PBR textures
// from texture_model meshy-7, and a GLB.
func textPlan(prompt string) makePlan {
	return makePlan{route: "text", path: []string{"text-to-3d", "create"}, credits: creditsTextTextured, body: map[string]any{
		"prompt": prompt, "should_texture": true, "texture_model": "meshy-7",
		"enable_pbr": true, "texture_resolution": "4k", "target_formats": []any{"glb"},
	}}
}

func imagePlan(image string) makePlan {
	return makePlan{route: "image", path: []string{"image-to-3d", "create"}, credits: creditsImageTextured, body: map[string]any{
		"image_url": image, "should_texture": true, "texture_model": "meshy-7",
		"enable_pbr": true, "texture_resolution": "4k", "target_formats": []any{"glb"},
	}}
}

func newMakeCommand() *cobra.Command {
	var dryRun bool
	var maxCredits int
	var timeout float64
	cmd := &cobra.Command{
		Use:   "make <prompt-or-image>",
		Short: "Generate a 3D model in one command: create, wait, and save it",
		Long: "Generate a textured 3D model from a prompt or an image, as one create: a prompt runs one\n" +
			"text-to-3d task, an image (a local file or an http(s) URL) one image-to-3d task, both with 4K PBR\n" +
			"textures and a GLB. make waits for the task, and -o saves its files. To compose anything else,\n" +
			"use the API commands (meshy schema lists them). make has no option for the model: for a low-poly\n" +
			"model, or one to rig or 3D print, use the create commands with the model guide,\n" +
			modelsDocs + ".\n\n" +
			"Billing: may spend credits; --dry-run shows the request and the estimate and sends nothing,\n" +
			"and --max-credits refuses a run whose estimate is higher. A create whose outcome is unknown,\n" +
			"or that may have taken effect, is never sent again.\n\n" +
			"-o is checked before the create: a path the task's files would be refused at is refused then.\n" +
			"A --workspace that does not exist yet is created when the files are saved; if its parent may\n" +
			"not be writable, create it first, as make finds out only when it saves, after the task is paid\n" +
			"for (the task keeps its files, and download gets them later).\n\n" +
			"stderr says how the task moves: with --format json, a JSON line with its id once the API accepted\n" +
			"it, then one for each new status. A make killed while it waits leaves that id there, and in\n" +
			"meshy operations list: wait for it with meshy tasks wait.\n\n" +
			"When the wait ends early, the task keeps running, and the result's next commands wait for it\n" +
			"(with -o, and save its files). Running make again creates a new task and pays again.\n\n" +
			"Exit codes as for create --wait: 0 when the task SUCCEEDED, 1 when it FAILED or was CANCELED,\n" +
			"8 when --timeout passed first, 130 on Ctrl-C. With -o, 1 also when the API sent no link to the\n" +
			"model (nothing is saved, though a path ending in .png still gets the preview when the API linked\n" +
			"one; the task keeps the model, and download gets it later), 3 when that is because\n" +
			"the login lacks the permission to download files (sign in again, then save the task's files as the\n" +
			"error's hint says, without running make again), and 9 when the account's plan does not download\n" +
			"the model (meshy download --help).",
		Example: "  meshy make \"a lovely baby husky\" --dry-run\n" +
			"  meshy make \"a lovely baby husky\" -o husky.glb\n" +
			"  meshy make ./photo.png -o out/ --max-credits 30",
		Args: cobra.ExactArgs(1),
	}
	cmd.Flags().BoolVar(&dryRun, flagDryRun, false, "print the request and the credit estimate, and send nothing")
	cmd.Flags().IntVar(&maxCredits, flagMaxCredits, 0, "refuse to start when the credit estimate is higher than this")
	cmd.Flags().Float64Var(&timeout, flagTimeout, defaultTimeout, "seconds to wait for the task; it keeps running after that, and the API advises allowing up to 60 min")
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
		if cmd.Flags().Changed(flagMaxCredits) && plan.credits > maxCredits {
			return nil, nil, output.Errorf(output.CodeUsage, "the estimate is %d credits (%s), above --%s %d; nothing was sent",
				plan.credits, plan.command(), flagMaxCredits, maxCredits)
		}
		// make is written for the creates it sends, their local files
		// included, so it keeps the catalog it was built with.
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

// request is the create's request.
func (p makePlan) request(cat *catalog.Catalog, dryRun bool) (*catalog.Command, catalog.Request, error) {
	c := cat.Find(p.path)
	if c == nil {
		return nil, catalog.Request{}, fmt.Errorf("make: no API command %s", p.command())
	}
	req := catalog.Request{Path: map[string]string{}, Query: map[string]any{}, Header: map[string]any{}, Body: maps.Clone(p.body)}
	if err := files.InlineMedia(c, req.Body, dryRun); err != nil {
		return nil, catalog.Request{}, err
	}
	return c, req, nil
}

// makeDryRunResult is the result of make --dry-run.
type makeDryRunResult struct {
	DryRun           bool             `json:"dry_run"`
	Route            string           `json:"route"`
	Command          string           `json:"command"`
	EstimatedCredits int              `json:"estimated_credits"`
	Request          exec.PlanRequest `json:"request"`
	Note             string           `json:"note"`
}

func makeDryRun(ctx context.Context, cat *catalog.Catalog, x *exec.Executor, plan makePlan) (any, []output.Warning, error) {
	c, req, err := plan.request(cat, true)
	if err != nil {
		return nil, nil, err
	}
	r, warnings, err := x.Run(ctx, c, req, exec.Options{DryRun: true})
	if err != nil {
		return nil, warnings, err
	}
	return makeDryRunResult{
		DryRun: true, Route: plan.route, Command: plan.command(), EstimatedCredits: plan.credits, Request: r.(exec.Plan).Request,
		Note: "Estimates only: prices are at " + pricingDocs + ", and `meshy balance get` shows your balance. " + exec.PlanNote,
	}, warnings, nil
}

// makeResult is the result of make, and of its error: the route and the
// estimate, then the task as create --wait reports it.
type makeResult struct {
	Route            string                 `json:"route"`
	EstimatedCredits int                    `json:"estimated_credits"`
	TaskID           string                 `json:"task_id,omitempty"`
	Task             *tasks.Task            `json:"task"`
	Submission       *operations.Submission `json:"submission,omitempty"`
	Wait             *waitInfo              `json:"wait,omitempty"`
	Next             *nextCommands          `json:"next,omitempty"`
	Downloads        *files.Downloads       `json:"downloads,omitempty"`
}

// runMake sends the create and waits for its task as create --wait -o
// does, with -o checked before the create.
func runMake(ctx context.Context, inv *Invocation, cat *catalog.Catalog, x *exec.Executor, plan makePlan, budget time.Duration, save *saveFiles) (any, []output.Warning, error) {
	c, req, err := plan.request(cat, false)
	if err != nil {
		return nil, nil, err
	}
	o := exec.Options{Reconcile: reconcileCommand(inv, &v2Tasks)}
	if save != nil {
		// A path that would be refused once the task is paid for is
		// refused before the create.
		out := save.output
		o.BeforeSubmit = func() error { return files.PreflightTask(out, inv.Globals.Workspace, makeOutput) }
	}
	r, warnings, err := x.Run(ctx, c, req, o)
	if err == nil {
		// On an error it returns no warnings: they are in the error.
		r, warnings, err = createAndWait(ctx, inv, x, &v2Tasks, r, warnings, budget, save)
	}
	e, failed := errors.AsType[*output.Error](err)
	if err != nil && !failed {
		return nil, warnings, err
	}
	if failed {
		r = e.Result
	}
	res := &makeResult{Route: plan.route, EstimatedCredits: plan.credits}
	switch v := r.(type) {
	case exec.CreateResult:
		// The create failed: its submission says whether it was sent, and
		// whatever it may have created is the task.
		sub := v.Submission
		res.Submission = &sub
		if sub.TaskID != nil {
			res.TaskID, res.Next = *sub.TaskID, nextWith(inv, &v2Tasks, *sub.TaskID, save)
		}
	case *waitResult:
		res.TaskID, res.Task, res.Submission, res.Wait, res.Next, res.Downloads = v.TaskID, v.Task, v.Submission, &v.Wait, v.Next, v.Downloads
	}
	if failed {
		e.Result = res
		e.Warnings = append(warnings, e.Warnings...)
		return nil, nil, e
	}
	return res, warnings, nil
}
