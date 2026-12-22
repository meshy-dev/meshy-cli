// Package inspect is the face-count gate behind meshy inspect faces, ported
// from meshy-cli 0.8.8: a local model and a task's top-level face_count get
// the verdict 0.8.8 gives them. 0.8.8 did not read output.face_count.
//
// Nothing here fabricates a number: a missing face_count is never 0, and a
// model that was never measured never passes. Only a finite, non-negative
// integer that the task actually carries is a known count; everything else
// is unknown, which the command turns into exit 13 rather than a pass.
// The limit counts triangles, and a count that may be of quads passes only
// when twice it is still within the limit.
// Strings are never parsed into numbers: a "1234" the server never meant as
// a count must not become one here.
//
// The gate answers exactly one question, whether the model is within the
// caller's limit of triangles. It knows nothing about rigging eligibility
// (mesh shape, textures, proportions), so nothing in this package says
// "rig-ready". When it fails it can describe a remesh that would help; it
// never runs one.
//
// Values come from JSON decoded with json.Decoder.UseNumber, and are judged
// as JavaScript would judge them after JSON.parse: a json.Number is a
// float64 (1e400 is Infinity), so the reasons and comparisons match 0.8.8's.
package inspect

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/meshy-dev/meshy-cli/internal/js"
)

// The verdicts.
const (
	Pass    = "pass"
	Fail    = "fail"
	Unknown = "unknown"
)

// Verdict is the gate's answer. The field order is the envelope's.
type Verdict struct {
	// FaceCount is the count read or measured, nil when there is none
	// (never a substituted 0).
	FaceCount *float64 `json:"face_count"`
	Limit     int64    `json:"limit"`
	// Comparison is always "lte": the model passes when its triangles are
	// <= Limit (see FaceCountUnit for a count that may be of quads).
	Comparison string `json:"comparison"`
	Verdict    string `json:"verdict"`
	// Reason says why the verdict is fail or unknown; nil for pass.
	Reason *string `json:"reason"`
	// FaceCountUnit is what an output.face_count counts: UnitTriangles, or
	// UnitQuadsOrTriangles when the task does not say its mesh is made of
	// triangles. It is left out for every other source, whose count is
	// triangles (--model) or was never labelled (a top-level face_count).
	FaceCountUnit string `json:"face_count_unit,omitempty"`
}

// The units of an output.face_count.
const (
	UnitTriangles        = "triangles"
	UnitQuadsOrTriangles = "quads_or_triangles"
)

// Value is a JSON value as a task carries it, with Present false when the
// key is absent (JavaScript's undefined, which differs from null).
type Value struct {
	Present bool
	V       any
}

// MaxSafeInteger is JavaScript's Number.MAX_SAFE_INTEGER, the largest
// --max-faces accepted.
const MaxSafeInteger = 1<<53 - 1

// ParseMaxFaces reads --max-faces: a plain positive integer. "3.5", "0",
// "-1" and "abc" are refused, as 0.8.8 refuses them.
func ParseMaxFaces(raw string) (int64, bool) {
	text := js.Trim(raw)
	if text == "" {
		return 0, false
	}
	for _, r := range text {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseUint(text, 10, 64)
	if err != nil || n < 1 || n > MaxSafeInteger {
		return 0, false
	}
	return int64(n), true
}

// JudgeCount judges a counted (or JSON) value against limit. Only a finite,
// non-negative integer is a known count; <= limit passes, anything larger
// fails, and everything else is unknown with a reason that names what was
// wrong.
func JudgeCount(raw Value, limit int64) Verdict {
	unknown := func(reason string) Verdict {
		return Verdict{Limit: limit, Comparison: "lte", Verdict: Unknown, Reason: &reason}
	}
	if !raw.Present {
		return unknown("face_count missing")
	}
	var n float64
	switch v := raw.V.(type) {
	case nil:
		return unknown("face_count is null")
	case string:
		shown := v
		if units := utf16.Encode([]rune(v)); len(units) > 40 {
			shown = string(utf16.Decode(units[:40])) + "…"
		}
		return unknown("face_count is a string, not a number (" + js.StringifyString(shown) + " is not parsed)")
	case json.Number:
		n = numberValue(v)
	case float64:
		n = v
	default:
		return unknown("face_count is not a number (got " + typeName(v) + ")")
	}
	if math.IsInf(n, 0) || math.IsNaN(n) {
		return unknown("face_count is not a finite number (got " + js.FormatNumber(n) + ")")
	}
	if n != math.Trunc(n) || n < 0 {
		return unknown("face_count is not a non-negative integer (got " + js.FormatNumber(n) + ")")
	}
	if n == 0 {
		n = 0 // -0 is a count of 0
	}
	count := n
	if n <= float64(limit) {
		return Verdict{FaceCount: &count, Limit: limit, Comparison: "lte", Verdict: Pass}
	}
	reason := "face_count " + js.FormatNumber(n) + " exceeds the limit " + strconv.FormatInt(limit, 10) +
		" by " + js.FormatNumber(n-float64(limit))
	return Verdict{FaceCount: &count, Limit: limit, Comparison: "lte", Verdict: Fail, Reason: &reason}
}

// terminal are the statuses after which a task never changes.
var terminal = map[string]bool{"SUCCEEDED": true, "FAILED": true, "CANCELED": true}

// Status is a task's status when it is a string, nil otherwise.
func Status(task map[string]any) *string {
	if s, ok := task["status"].(string); ok {
		return &s
	}
	return nil
}

// JudgeTask judges a task's face count against limit. A top-level
// face_count (saved tasks and fixtures written before API v2) is judged as
// it is. A task without one is judged by output.face_count, where API v2
// reports the delivered model's count (judgeOutputCount); the request echo
// only says what that count counts. A task that has not finished and carries
// no count is unknown because it is still running, and the reason says so
// rather than implying the count will never come.
func JudgeTask(task map[string]any, limit int64) Verdict {
	v, present := task["face_count"]
	if !present {
		if out, ok := task["output"].(map[string]any); ok {
			if ov, ok := out["face_count"]; ok {
				v, present = ov, true
				if ov != nil {
					return judgeOutputCount(ov, trianglesOnly(task), limit)
				}
			}
		}
	}
	verdict := JudgeCount(Value{Present: present, V: v}, limit)
	status := Status(task)
	if verdict.Verdict == Unknown && (!present || v == nil) && status != nil && !terminal[*status] {
		reason := "task is " + *status + "; no face count yet"
		verdict.Reason = &reason
	}
	return verdict
}

// shapedByTopology are the types of task whose own request's topology
// decides the mesh they deliver. A text-to-3d-refine is not one: it keeps
// its preview's mesh, whatever topology its request names.
var shapedByTopology = map[string]bool{
	"text-to-3d": true, "text-to-3d-preview": true, "image-to-3d": true, "multi-image-to-3d": true,
}

// trianglesOnly says whether the task's request made its mesh one of
// triangles. API v2 counts quads in the face_count of a quad mesh, and the
// task's output does not say which it delivered; only the request echo
// (input.topology) can, for the types it shapes. The echo leaves out
// defaults, and the default depends on the model, so a request that does
// not name "triangle" is not taken as one.
func trianglesOnly(task map[string]any) bool {
	kind, _ := task["type"].(string)
	in, _ := task["input"].(map[string]any)
	topology, _ := in["topology"].(string)
	return shapedByTopology[kind] && topology == "triangle"
}

// judgeOutputCount judges an output.face_count. The limit is a number of
// triangles, as --model counts them. A count of triangles is judged as it
// is. A count that may be of quads is n faces of one or two triangles each,
// so between n and 2n triangles: more than limit fails, 2n within limit
// passes, and anything between is unknown.
func judgeOutputCount(raw any, triangles bool, limit int64) Verdict {
	verdict := JudgeCount(Value{Present: true, V: raw}, limit)
	if verdict.FaceCount == nil {
		return verdict
	}
	if triangles {
		verdict.FaceCountUnit = UnitTriangles
		return verdict
	}
	verdict.FaceCountUnit = UnitQuadsOrTriangles
	n := *verdict.FaceCount
	if verdict.Verdict == Pass && 2*n > float64(limit) {
		reason := "face_count " + js.FormatNumber(n) + " may count quads (the task does not say its mesh is triangles): " +
			js.FormatNumber(n) + " to " + js.FormatNumber(2*n) + " triangles against the limit " + strconv.FormatInt(limit, 10)
		verdict.Verdict, verdict.Reason = Unknown, &reason
	}
	return verdict
}

// The range of target_polycount the remesh endpoint accepts.
const (
	minPolycount = 100
	maxPolycount = 300000
)

// Suggestion describes, and never runs, a remesh that would bring the model
// under the limit.
type Suggestion struct {
	Description string `json:"description"`
	// Command is one the caller may run; nil when it cannot be built safely
	// or takes more than one command, which Description then names.
	Command *string `json:"command"`
	// Executed is always false: inspect never submits a billable task.
	Executed bool `json:"executed"`
}

// safeToken is what a task id or path may hold to be echoed into a command.
func safeToken(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z', r >= '0' && r <= '9',
			r == '.', r == '_', r == ':', r == '/', r == '-':
		default:
			return false
		}
	}
	return true
}

// remeshTarget is the limit clamped to the range the endpoint accepts.
func remeshTarget(limit int64) string {
	return strconv.FormatInt(min(max(limit, minPolycount), maxPolycount), 10)
}

// DownloadRemeshSuggestion describes the remesh for a task judged by its
// output.face_count: download the model, then remesh the file. Remesh
// refuses some of these tasks by id (Meshy T3 Preview's, refines of its
// previews among them), and a task does not always say which it is. A
// local file has to be a GLB or a glTF; a task offers its GLB only when its
// formats include it, and convert makes one from the task when they do not.
// The file is named after the task: under one name for all, a second task's
// download would be refused and the remesh would take the first one's model.
func DownloadRemeshSuggestion(taskID string, limit int64) Suggestion {
	target := remeshTarget(limit)
	if !safeToken(taskID) || strings.ContainsAny(taskID, "/:") { // it names a file too
		taskID = "<task-id>"
	}
	file := taskID + ".glb"
	return Suggestion{
		Description: "Reduce the polycount with a remesh task targeting " + target +
			" faces (billable; not executed by inspect — run it yourself). Download the model first, since remesh does not take every task by id: " +
			"meshy download " + taskID + " -o " + file + " (for a task without a GLB, make one instead, also billable: meshy convert create --input-task-id " +
			taskID + " --target-formats glb --wait -o " + file + "); then: meshy remesh create --model-url " + file + " --target-polycount " + target,
	}
}

// RemeshSuggestion describes the remesh for a model file (modelPath, as
// the caller typed it) or a task (taskID, "" when unknown).
func RemeshSuggestion(modelPath string, isModel bool, taskID string, limit int64) Suggestion {
	target := remeshTarget(limit)
	flags := "--target-polycount " + target
	input, value, what := "--input-task-id", taskID, "task id"
	if isModel {
		input, value, what = "--model-url", modelPath, "path"
	}
	if safeToken(value) {
		command := "meshy remesh create " + input + " " + value + " " + flags
		return Suggestion{
			Description: "Reduce the polycount with a remesh task targeting " + target +
				" faces (billable; not executed by inspect — run it yourself): " + command,
			Command: &command,
		}
	}
	why := "the source task id is unknown"
	if value != "" {
		why = "the " + what + " contains characters that are not safe to echo into a command"
	}
	return Suggestion{
		Description: "Reduce the polycount with a remesh task targeting " + target +
			" faces (billable; not executed by inspect). " + why + "; run: meshy remesh create --model-url <file-or-url> " + flags,
	}
}

// numberValue is the float64 JSON.parse makes of a JSON number: the nearest
// value, or ±Infinity past the largest.
func numberValue(n json.Number) float64 {
	f, _ := strconv.ParseFloat(string(n), 64) // ±Inf with ErrRange on overflow, as JavaScript
	return f
}

// typeName is how 0.8.8 names a JSON value that is not a number.
func typeName(v any) string {
	switch v.(type) {
	case []any:
		return "array"
	case bool:
		return "boolean"
	default:
		return "object"
	}
}
