// Package inspect is the face-count gate behind meshy inspect faces, ported
// from meshy-cli 0.8.8 so the same input gives the same verdict.
//
// Nothing here fabricates a number: a missing face_count is never 0, and a
// model that was never measured never passes. Only a finite, non-negative
// integer that the task actually carries is a known count; everything else
// is unknown, which the command turns into exit 13 rather than a pass.
// Strings are never parsed into numbers: a "1234" the server never meant as
// a count must not become one here.
//
// The gate answers exactly one question, whether face_count <= the caller's
// limit. It knows nothing about rigging eligibility (mesh shape, textures,
// proportions), so nothing in this package says "rig-ready". When it fails
// it can describe a remesh that would help; it never runs one.
//
// Values come from JSON decoded with json.Decoder.UseNumber, and are judged
// as JavaScript would judge them after JSON.parse: a json.Number is a
// float64 (1e400 is Infinity), so the reasons and comparisons match 0.8.8's.
package inspect

import (
	"encoding/json"
	"math"
	"strconv"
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
	// FaceCount is the measured value when known, nil for unknown (never a
	// substituted 0).
	FaceCount *float64 `json:"face_count"`
	Limit     int64    `json:"limit"`
	// Comparison is always "lte": the count passes when <= Limit.
	Comparison string `json:"comparison"`
	Verdict    string `json:"verdict"`
	// Reason says why the verdict is fail or unknown; nil for pass.
	Reason *string `json:"reason"`
}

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

// JudgeTask judges a task's top-level face_count against limit; nothing is
// derived from other fields. A task that has not finished and carries no
// count is unknown because it is still running, and the reason says so
// rather than implying the count will never come.
func JudgeTask(task map[string]any, limit int64) Verdict {
	v, present := task["face_count"]
	verdict := JudgeCount(Value{Present: present, V: v}, limit)
	status := Status(task)
	if verdict.Verdict == Unknown && (!present || v == nil) && status != nil && !terminal[*status] {
		reason := "task is " + *status + "; no face count yet"
		verdict.Reason = &reason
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
	// Command is one the caller may run; nil when it cannot be built safely.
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

// RemeshSuggestion describes the remesh for a model file (modelPath, as
// the caller typed it) or a task (taskID, "" when unknown). The target is
// the limit clamped to the range the endpoint accepts.
func RemeshSuggestion(modelPath string, isModel bool, taskID string, limit int64) Suggestion {
	target := min(max(limit, minPolycount), maxPolycount)
	flags := "--target-polycount " + strconv.FormatInt(target, 10)
	input, value, what := "--input-task-id", taskID, "task id"
	if isModel {
		input, value, what = "--model-url", modelPath, "path"
	}
	if safeToken(value) {
		command := "meshy remesh create " + input + " " + value + " " + flags
		return Suggestion{
			Description: "Reduce the polycount with a remesh task targeting " + strconv.FormatInt(target, 10) +
				" faces (billable; not executed by inspect — run it yourself): " + command,
			Command: &command,
		}
	}
	why := "the source task id is unknown"
	if value != "" {
		why = "the " + what + " contains characters that are not safe to echo into a command"
	}
	return Suggestion{
		Description: "Reduce the polycount with a remesh task targeting " + strconv.FormatInt(target, 10) +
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
