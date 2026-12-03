package inspect

import (
	"io"
	"os"

	"github.com/meshy-dev/meshy-cli/internal/files"
)

// MaxTaskJSON is the engineering limit for a local task JSON, enforced
// while reading, never by truncating.
const MaxTaskJSON = 16 << 20

// The shapes of task JSON ExtractTask accepts.
const (
	// ShapeAPI is a task object as the API returns it (id and status).
	ShapeAPI = "api"
	// ShapeMeta is a download sidecar: the task under "task".
	ShapeMeta = "meta.json"
	// ShapeV1Envelope and ShapeV1Result are 0.x envelopes whose
	// result.task is the 0.x task view (task_id), with or without the
	// task as the API sent it under raw.
	ShapeV1Envelope = "v1-envelope"
	ShapeV1Result   = "v1-result"
	// ShapeV2Envelope is this CLI's envelope of tasks get, tasks wait or
	// create --wait: the v2 task object under result.task.
	ShapeV2Envelope = "v2-envelope"
)

// ExtractTask finds the task in a task JSON of any shape the CLI writes or
// the API returns.
func ExtractTask(v any) (task map[string]any, shape string, ok bool) {
	o, ok := v.(map[string]any)
	if !ok {
		return nil, "", false
	}
	_, hasID := o["id"].(string)
	if _, hasStatus := o["status"].(string); hasID && hasStatus {
		return o, ShapeAPI, true
	}
	if meta, ok := o["task"].(map[string]any); ok {
		if _, ok := meta["id"].(string); ok {
			return meta, ShapeMeta, true
		}
	}
	result, ok := o["result"].(map[string]any)
	if !ok {
		return nil, "", false
	}
	rt, ok := result["task"].(map[string]any)
	if !ok {
		return nil, "", false
	}
	if id, ok := rt["task_id"].(string); ok {
		// A 0.x task view carries the same fields under task_id; fold it back.
		if raw, ok := rt["raw"].(map[string]any); ok {
			return raw, ShapeV1Envelope, true
		}
		folded := make(map[string]any, len(rt)+1)
		for k, v := range rt {
			folded[k] = v
		}
		folded["id"] = id
		return folded, ShapeV1Result, true
	}
	if _, ok := rt["id"].(string); ok {
		return rt, ShapeV2Envelope, true
	}
	return nil, "", false
}

// LoadedTask is a task read from a local file.
type LoadedTask struct {
	// Path is the file's absolute path.
	Path  string
	Task  map[string]any
	Shape string
}

// ReadTaskJSON reads a task from a local JSON file. Every problem with the
// file is a usage error: the caller named it, so a bad file is a mistake to
// report, not a fact about the model.
func ReadTaskJSON(path string, maxBytes int64) (*LoadedTask, error) {
	abs, err := files.Abs(path)
	if err != nil {
		return nil, usage("--task-json: cannot open %s (%s)", path, errnoName(err))
	}
	f, err := os.Open(abs)
	if err != nil {
		return nil, usage("--task-json: cannot open %s (%s)", path, errnoName(err))
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil, usage("--task-json: not a regular file: %s", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, usage("--task-json: cannot read %s (%s)", path, errnoName(err))
	}
	if int64(len(b)) > maxBytes {
		return nil, usage("--task-json: %s exceeds %d bytes (task JSON limit); refusing to read further", path, maxBytes)
	}
	v, ok := ParseJSON(b)
	if !ok {
		return nil, usage("--task-json: %s is not valid JSON", path)
	}
	task, shape, ok := ExtractTask(v)
	if !ok {
		return nil, usage("--task-json: %s does not contain a task (expected an API task object with id+status, a download meta.json with \"task\", or a CLI envelope with result.task)", path)
	}
	return &LoadedTask{Path: abs, Task: task, Shape: shape}, nil
}
