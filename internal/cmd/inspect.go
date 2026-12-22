package cmd

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/meshy-dev/meshy-cli/internal/files"
	"github.com/meshy-dev/meshy-cli/internal/inspect"
	"github.com/meshy-dev/meshy-cli/internal/js"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

// newInspectCommand is inspect, the local checks on models and task
// results: faces, the face-count gate, and model, the facts of a local
// model file.
func newInspectCommand() *cobra.Command {
	group := &cobra.Command{Use: "inspect", Short: "Local checks on models and task results (face-count gate, model facts)"}
	group.AddCommand(newInspectFacesCommand(), newInspectModelCommand())
	return group
}

// newInspectModelCommand is inspect model, which measures a local model
// file: no API, no credential, no network.
func newInspectModelCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "model <file>",
		Short: "Measure a local model: size, grounding, faces, textures, rig and clips",
		Long: "Measure a local .glb, .gltf, .obj or .stl and report the facts a delivery is checked against:\n" +
			"the bounding box (size, centre, lowest point), triangles, vertices, meshes, every texture's\n" +
			"pixel size, skins and joints, and each animation's name and duration. It reports and never\n" +
			"judges: compare the numbers with the request's limits. No API, no credential, no network.\n\n" +
			"glTF is in metres with +Y up, and its box is in the scene's space (node transforms applied,\n" +
			"skinned meshes in their stored pose, no animation playing). OBJ and STL define no unit and no\n" +
			"up axis: units, up_axis, height and bottom are null, and the box is in the file's numbers. A\n" +
			"value that cannot be measured is null, with a warning that says why; FBX is not read.",
		Example: "  meshy inspect model car.glb\n" +
			"  meshy inspect model character.glb --format json | jq '.result.bounds.size'",
		Args: cobra.ExactArgs(1),
		RunE: RunE(func(ctx context.Context, _ *Invocation, args []string) (any, []output.Warning, error) {
			facts, warnings, err := inspect.InspectModel(ctx, args[0], inspect.MaxModelJSON)
			if err != nil {
				return nil, nil, err
			}
			return facts, warnings, nil
		}),
	}
}

// facesResult is the result of inspect faces, in 0.8.8's key order.
type facesResult struct {
	inspect.Verdict
	Source     any                 `json:"source"`
	TaskID     *string             `json:"task_id"`
	Status     *string             `json:"status"`
	Suggestion *inspect.Suggestion `json:"suggestion"`
	SavedJSON  *savedJSON          `json:"saved_json"`
}

type modelSource struct {
	Kind          string `json:"kind"`
	Path          string `json:"path"`
	Format        string `json:"format"`
	MeshInstances int    `json:"mesh_instances"`
}

type taskJSONSource struct {
	Kind  string `json:"kind"`
	Path  string `json:"path"`
	Shape string `json:"shape"`
}

type apiSource struct {
	Kind         string `json:"kind"`
	TaskID       string `json:"task_id"`
	Endpoint     string `json:"endpoint"`
	RequestsMade int    `json:"requests_made"`
}

// savedJSON is the file --save-json wrote.
type savedJSON struct {
	Path  string `json:"path"`
	Bytes int    `json:"bytes"`
}

func newInspectFacesCommand() *cobra.Command {
	var model, taskJSON, taskID, maxFaces, saveJSON string
	cmd := &cobra.Command{
		Use:   "faces",
		Short: "Face-count gate: pass, fail or unknown against --max-faces",
		Long: "Face-count gate: pass (exit 0) | fail (exit 12) | unknown (exit 13). Answers only whether the face\n" +
			"count <= --max-faces; a missing or malformed count is unknown, never 0. --max-faces counts triangles.\n" +
			"A task's count is its output.face_count, which counts quads on a quad mesh. Unless the task's own\n" +
			"request made a triangle mesh, that count passes only when twice it is within the limit, and is\n" +
			"unknown between the two; then measure the downloaded model with --model. Never downloads a model or\n" +
			"submits a remesh.\n\n" +
			"Choose one source: --model <file> (a local .glb or .gltf; no network, no credential), --task-json\n" +
			"<file> (a saved task, download meta.json or CLI envelope; no network, no credential), or --task-id\n" +
			"<id> (read once from the API).",
		Example: "  meshy inspect faces --model car.glb --max-faces 380000\n" +
			"  meshy inspect faces --task-json car/meta.json --max-faces 40000",
		Args: cobra.NoArgs,
	}
	f := cmd.Flags()
	f.StringVar(&model, "model", "", "local .glb/.gltf: count its triangles (every mesh instance of the scene); no network, no credential")
	f.StringVar(&taskJSON, "task-json", "", "saved task JSON (API task object, download meta.json or CLI envelope); no network, no credential")
	f.StringVar(&taskID, "task-id", "", "task id to read once from the API")
	f.StringVar(&maxFaces, "max-faces", "", "maximum accepted face count (required; e.g. 380000 for rigging; no default)")
	f.StringVar(&saveJSON, "save-json", "", "--task-id only: save the task JSON as received (never overwrites)")
	cmd.RunE = RunE(func(ctx context.Context, inv *Invocation, _ []string) (any, []output.Warning, error) {
		if !f.Changed("max-faces") {
			return nil, nil, output.Errorf(output.CodeUsage, "--max-faces <n> is required: the limit belongs to the caller (rigging accepts up to 380000 triangles); no default is assumed")
		}
		limit, ok := inspect.ParseMaxFaces(maxFaces)
		if !ok {
			return nil, nil, output.Errorf(output.CodeUsage, "--max-faces must be a positive integer (got '%s')", maxFaces)
		}
		given := 0
		for _, name := range []string{"model", "task-json", "task-id"} {
			if f.Changed(name) {
				given++
			}
		}
		switch {
		case given > 1:
			return nil, nil, output.Errorf(output.CodeUsage, "choose one source: --model <file>, --task-json <file>, or --task-id <id>, not more than one")
		case given == 0:
			return nil, nil, output.Errorf(output.CodeUsage, "a source is required: --model <file>, --task-json <file>, or --task-id <id>")
		case saveJSON != "" && !f.Changed("task-id"):
			return nil, nil, output.Errorf(output.CodeUsage, "--save-json only applies to the API source (--task-id)")
		}

		var r facesResult
		switch {
		case f.Changed("model"):
			counted, err := inspect.CountModelFaces(model, inspect.MaxModelJSON)
			if err != nil {
				return nil, nil, err
			}
			r.Verdict = inspect.JudgeCount(inspect.Value{Present: true, V: counted.Triangles}, limit)
			r.Source = modelSource{Kind: "model", Path: counted.Path, Format: counted.Format, MeshInstances: counted.MeshInstances}
		case f.Changed("task-json"):
			loaded, err := inspect.ReadTaskJSON(taskJSON, inspect.MaxTaskJSON)
			if err != nil {
				return nil, nil, err
			}
			r.Source = taskJSONSource{Kind: "task-json", Path: loaded.Path, Shape: loaded.Shape}
			judgeTask(&r, loaded.Task, limit, "")
		default:
			id := js.Trim(taskID)
			if id == "" {
				return nil, nil, output.Errorf(output.CodeUsage, "the task id is empty")
			}
			task, raw, err := readTaskOnce(ctx, inv, id)
			if err != nil {
				return nil, nil, err
			}
			if saveJSON != "" {
				if r.SavedJSON, err = saveRawJSON(saveJSON, inv.Globals.Workspace, raw); err != nil {
					return nil, nil, err
				}
			}
			r.Source = apiSource{Kind: "api", TaskID: id, Endpoint: "/v2/tasks/" + url.PathEscape(id), RequestsMade: 1}
			judgeTask(&r, task, limit, id)
		}

		switch r.Verdict.Verdict {
		case inspect.Fail:
			r.Suggestion = suggestionFor(&r, f.Changed("model"), model, limit)
			return nil, nil, &output.Error{Code: output.CodeCheckFailed, Message: "face count check failed: " + *r.Reason, Result: r}
		case inspect.Unknown:
			return nil, nil, &output.Error{
				Code:    output.CodeCheckUnknown,
				Message: "face count unknown: " + *r.Reason,
				Hint:    unknownHint(r.Verdict) + "download the model and count its triangles: meshy inspect faces --model <file.glb> --max-faces " + strconv.FormatInt(limit, 10),
				Result:  r,
			}
		}
		return r, nil, nil
	})
	return cmd
}

// unknownHint says why measuring the model would answer what the task's
// count did not.
func unknownHint(v inspect.Verdict) string {
	if v.FaceCountUnit == inspect.UnitQuadsOrTriangles {
		return "the task's face_count may count quads; "
	}
	return "the task carries no usable face count; "
}

// judgeTask fills r from a task: its verdict, id and status. fallbackID is
// the id the task was read by, when it carries none of its own.
func judgeTask(r *facesResult, task map[string]any, limit int64, fallbackID string) {
	r.Verdict = inspect.JudgeTask(task, limit)
	r.Status = inspect.Status(task)
	for _, key := range []string{"id", "task_id"} {
		if s, ok := task[key].(string); ok && s != "" {
			r.TaskID = &s
			return
		}
	}
	if fallbackID != "" {
		r.TaskID = &fallbackID
	}
}

func suggestionFor(r *facesResult, isModel bool, modelPath string, limit int64) *inspect.Suggestion {
	id := ""
	if r.TaskID != nil {
		id = *r.TaskID
	}
	if r.FaceCountUnit != "" { // judged by output.face_count
		s := inspect.DownloadRemeshSuggestion(id, limit)
		return &s
	}
	s := inspect.RemeshSuggestion(modelPath, isModel, id, limit)
	return &s
}

// readTaskOnce reads a task with one GET /v2/tasks/{id} and no retry: the
// gate never polls. (exec.Executor.Do sends it a second time only when an
// OAuth login was answered with a 401 and another process has refreshed it
// meanwhile.) It returns the task object (the body itself when it is not
// one of the known shapes) and the body as received.
func readTaskOnce(ctx context.Context, inv *Invocation, id string) (map[string]any, json.RawMessage, error) {
	x := newExecutor(inv)
	cred, err := x.Credential(ctx)
	if err != nil {
		return nil, nil, err
	}
	body, _, err := fetchTask(x, cred, &v2Tasks, id)(ctx)
	if err != nil {
		return nil, nil, err
	}
	v, ok := inspect.ParseJSON(body)
	if !ok {
		return nil, nil, output.Errorf(output.CodeProtocol, "GET /v2/tasks/%s returned a body that is not JSON", id)
	}
	if task, _, ok := inspect.ExtractTask(v); ok {
		return task, body, nil
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, nil, output.Errorf(output.CodeProtocol, "GET /v2/tasks/%s returned a body that is not a task object", id)
	}
	return obj, body, nil
}

// saveRawJSON saves the task JSON as the API sent it (indented), never
// over an existing file and inside --workspace when it is set.
func saveRawJSON(target, workspace string, body []byte) (*savedJSON, error) {
	path, n, err := files.SaveJSON(target, workspace, body, "--save-json target")
	if err != nil {
		return nil, err
	}
	return &savedJSON{Path: path, Bytes: n}, nil
}
