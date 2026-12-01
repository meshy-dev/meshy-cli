// Package tasks follows a v2 task to its end: polling GET /v2/tasks/{id}
// until a final status (Wait) and reading its Server-Sent Events stream
// (Follow).
package tasks

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// The task statuses after which a task never changes.
var terminalStatuses = map[string]bool{"SUCCEEDED": true, "FAILED": true, "CANCELED": true}

// Task is a v2 task object as the API sent it, with the few fields the CLI
// reads decoded alongside. It encodes back to the same object (same keys,
// values and order; only whitespace may differ), so result.task is the v2
// task object.
type Task struct {
	// Raw is the task object as received.
	Raw json.RawMessage
	// ID is the task's id.
	ID string
	// Status is PENDING, IN_PROGRESS, SUCCEEDED, FAILED or CANCELED.
	Status string
	// Progress is 0 to 100, or nil when the object had none.
	Progress *int
	// ErrorMessage is task_error.message, "" when there is none.
	ErrorMessage string
}

// Terminal reports whether the task reached a final status.
func (t *Task) Terminal() bool { return terminalStatuses[t.Status] }

// MarshalJSON writes the task object as the API sent it.
func (t *Task) MarshalJSON() ([]byte, error) { return t.Raw, nil }

// ParseTask decodes a task object. A body that is not a JSON object with a
// string status is not a task: nothing about the task can be learned from
// it.
func ParseTask(body []byte) (*Task, error) {
	var fields struct {
		ID        string          `json:"id"`
		Status    *string         `json:"status"`
		Progress  *int            `json:"progress"`
		TaskError json.RawMessage `json:"task_error"`
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, fmt.Errorf("a body that is not a task object: %s", excerpt(trimmed))
	}
	if err := json.Unmarshal(trimmed, &fields); err != nil {
		return nil, fmt.Errorf("a body that is not a task object: %v", err)
	}
	if fields.Status == nil || *fields.Status == "" {
		return nil, fmt.Errorf("a task object without a status: %s", excerpt(trimmed))
	}
	t := &Task{Raw: json.RawMessage(trimmed), ID: fields.ID, Status: *fields.Status, Progress: fields.Progress}
	var taskError struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(fields.TaskError, &taskError) == nil {
		t.ErrorMessage = taskError.Message
	}
	return t, nil
}

// excerpt is the start of a body, for an error message.
func excerpt(b []byte) string {
	const n = 200
	if len(b) > n {
		return string(b[:n]) + "…"
	}
	if len(b) == 0 {
		return "(empty)"
	}
	return string(b)
}
