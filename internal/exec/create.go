package exec

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"

	"github.com/meshy-dev/meshy-cli/apiv2/client"
	"github.com/meshy-dev/meshy-cli/internal/catalog"
	"github.com/meshy-dev/meshy-cli/internal/credential"
	"github.com/meshy-dev/meshy-cli/internal/operations"
	"github.com/meshy-dev/meshy-cli/internal/output"
	"github.com/meshy-dev/meshy-cli/internal/version"
)

// CreateResult is the result of a create: the task the API returned, and
// the journal record of the submission.
type CreateResult struct {
	// Task is the task object as the API returned it; null on a replay,
	// which sends nothing (get the task with meshy tasks get).
	Task       json.RawMessage       `json:"task"`
	Submission operations.Submission `json:"submission"`
}

// create sends a POST exactly once: it journals the request, sends it, and
// records what came back, as apiv2/client.ClassifyCreate reads it. The POST
// is never sent again, by this run or by a later run with the same
// --operation-id, except as Do sends any call again once after a 401 with a
// login another process refreshed meanwhile: the API refuses a 401 before
// it creates anything. When the outcome cannot be known (no response once
// the request was written, a 3xx, a 408, a 499, a 5xx, or a 2xx without a
// task id) the error is submission_unknown, exit 10.
func (x *Executor) create(ctx context.Context, c *catalog.Command, call Call, cred credential.Credential, o Options) (any, []output.Warning, error) {
	operationID, beforeSubmit, list := o.OperationID, o.BeforeSubmit, o.reconcile()
	base, err := x.BaseURL()
	if err != nil {
		return nil, nil, err
	}
	dir, err := operations.Dir(x.Getenv)
	if err != nil {
		return nil, nil, output.Errorf(output.CodeLocalIO, "cannot locate the operations journal: %v; nothing was submitted", err)
	}
	store := &operations.Store{Root: dir, PID: os.Getpid(), CLIVersion: version.Version, Now: x.Now}
	id := operationID
	if id == "" {
		id = newOperationID()
	}
	origin := credential.Origin(base)
	identityFor := func(cred credential.Credential, target Call) operations.Identity {
		fingerprint, verified := cred.Identity(origin)
		return operations.Identity{
			Resource:              c.Name(),
			Endpoint:              c.HTTPPath,
			APIOrigin:             origin,
			CredentialFingerprint: fingerprint,
			CredentialVerified:    verified,
			PayloadFingerprint:    payloadFingerprint(target),
		}
	}
	identity := func(cred credential.Credential) operations.Identity {
		return identityFor(cred, call)
	}
	findLegacy := func(cred credential.Credential, cause error) (*operations.Record, bool) {
		if o.LegacyPayload == nil || !isPayloadOnlyConflict(cause) {
			return nil, false
		}
		legacyCall, ok := o.LegacyPayload()
		if !ok {
			return nil, false
		}
		legacyOld, legacyErr := store.Find(id, identityFor(cred, legacyCall))
		if legacyErr != nil || legacyOld == nil {
			return nil, false
		}
		return legacyOld, true
	}
	// cred is what the run would send, not yet refreshed when the source is
	// a credential.Peeker. The journal decides an --operation-id first,
	// matching cred, as Begin would: one it holds is replayed or refused
	// from its record (a request that differs, an id sharing its file, a
	// record it cannot read) with nothing sent, not even a token refresh.
	// Only a new operation resolves the credential it is sent with,
	// refreshed when due, before anything is written: a credential that
	// fails, for a moment or for good, leaves no record, and the same
	// --operation-id can be submitted once it works. Begin binds the record
	// to that credential.
	localIO := func(err error) error {
		if e, ok := errors.AsType[*output.Error](err); ok && e.Code == output.CodeLocalIO {
			e.Message += "; nothing was submitted"
			if errors.Is(err, operations.ErrNoAccess) {
				e.Hint = noJournalHint(operationID, operationID == "" || store.Lacks(operationID))
			}
		}
		return err
	}
	if operationID != "" {
		old, err := store.Find(id, identity(cred))
		if err != nil {
			if legacyOld, ok := findLegacy(cred, err); ok {
				old, err = legacyOld, nil
			}
		}
		if err != nil {
			return nil, nil, localIO(err)
		}
		if old != nil {
			return replay(old, list, cred)
		}
	}
	// A new operation: the local check (such as an output path that would be
	// refused once the task is paid for) runs before the credential is
	// refreshed or the operation recorded, so a refusal sends nothing, not
	// even a token refresh, and leaves no record.
	if beforeSubmit != nil {
		if err := beforeSubmit(); err != nil {
			return nil, nil, err
		}
	}
	// Only an OAuth login can have changed for sending (a refresh); a static
	// key keeps the value read first, which the journal was matched with.
	if _, peeked := x.Credentials.(credential.Peeker); peeked && cred.Kind == credential.OAuth {
		if cred, err = x.Credential(ctx); err != nil {
			return nil, nil, err
		}
	}
	rec, existing, err := store.Begin(id, identity(cred))
	if err != nil {
		if legacyOld, ok := findLegacy(cred, err); ok {
			rec, existing, err = legacyOld, true, nil
		}
	}
	if err != nil {
		return nil, nil, localIO(err)
	}
	if existing {
		return replay(rec, list, cred)
	}

	unknownState := func(reason string, resp *Response, cause error) error {
		status := 0
		var details any
		if resp != nil {
			status, details = resp.Status, ResponseError(call, resp, cred, SpecRoute).Details
		}
		var warnings []output.Warning
		if _, err := store.Update(id, operations.Patch{State: operations.Unknown, HTTPStatus: status, Error: reason}); err != nil {
			warnings = append(warnings, journalWarning(err))
		}
		e := &output.Error{
			Code:       output.CodeSubmissionUnknown,
			Message:    fmt.Sprintf("%s was sent but its outcome is unknown (%s); the server may or may not have created a task", c.Name(), reason),
			HTTPStatus: status,
			Recovery:   &output.Recovery{Action: "reconcile", Command: list},
			Hint:       EnvCredentialNote(cred) + resolveHint(list, id, rec.StartedAt),
			Details:    details,
			Result:     CreateResult{Task: nil, Submission: operations.Submission{State: operations.Unknown, OperationID: id}},
			Warnings:   warnings,
			Err:        cause,
		}
		if isInterrupt(cause) {
			e.Code = output.CodeInterrupted
			e.Message = fmt.Sprintf("interrupted while %s was in flight; the server may or may not have created a task (operation %s)", c.Name(), id)
		}
		return e
	}
	// definite records an outcome in which the server created no task.
	definite := func(state operations.State, status int, e *output.Error) error {
		if _, err := store.Update(id, operations.Patch{State: state, HTTPStatus: status, Error: e.Message}); err != nil {
			e.Warnings = append(e.Warnings, journalWarning(err))
		}
		e.Result = CreateResult{Submission: operations.Submission{State: state, OperationID: id}}
		if operationID != "" {
			pinnedID(e, id)
		}
		return e
	}

	notSent := func(cause error) error {
		if isInterrupt(cause) {
			return definite(operations.NotSubmitted, 0, &output.Error{
				Code: output.CodeInterrupted, Message: "interrupted before the request was sent; nothing was submitted", Err: cause,
			})
		}
		e := SendFailure(call, cause)
		e.Message += "; the request was not sent, nothing was submitted"
		return definite(operations.NotSubmitted, 0, e)
	}
	resp, err := x.Do(ctx, cred, call)
	out := client.ClassifyCreate(resp, err)
	switch out.Outcome {
	case client.NotSent:
		return nil, nil, notSent(err)
	case client.Rejected:
		return nil, nil, definite(operations.Rejected, resp.Status, x.ResponseError(call, resp, cred, SpecRoute))
	case client.Unknown:
		switch {
		case resp == nil:
			return nil, nil, unknownState(out.Reason, nil, err)
		case resp.Status >= 200 && resp.Status <= 299:
			// A 2xx without a task id: its body is no error to report.
			return nil, nil, unknownState(out.Reason, &Response{Status: resp.Status}, out.Err)
		}
		return nil, nil, unknownState(out.Reason, resp, nil)
	}

	taskID, requestID := out.TaskID, out.RequestID
	sub := operations.Submission{State: operations.Accepted, OperationID: id, TaskID: &taskID, RequestID: optional(requestID)}
	if _, err := store.Update(id, operations.Patch{State: operations.Accepted, TaskID: taskID, RequestID: requestID, HTTPStatus: resp.Status}); err != nil {
		// The server has the task; its id must survive. A local write
		// failure is local_io, never an unknown submission.
		return nil, nil, &output.Error{
			Code:    output.CodeLocalIO,
			Message: fmt.Sprintf("task %s was created, but the operation journal could not be updated: %v", taskID, err),
			Hint:    fmt.Sprintf("The journal still says started; once it is writable, record the task with: meshy operations resolve %s --task-id %s", id, taskID),
			Result:  CreateResult{Task: resp.Body, Submission: sub},
			Err:     err,
		}
	}
	return CreateResult{Task: resp.Body, Submission: sub}, nil, nil
}

// replay answers a create whose --operation-id has a record for the same
// request, without sending anything. cred matched the record, whose
// identity includes the credential's source.
func replay(rec *operations.Record, list string, cred credential.Credential) (any, []output.Warning, error) {
	sub := operations.SubmissionOf(rec)
	switch rec.State {
	case operations.Accepted:
		if rec.TaskID != nil {
			sub.Replayed = true
			return CreateResult{Submission: sub}, []output.Warning{{
				Code:    "operation_replayed",
				Message: fmt.Sprintf("operation %s was already accepted as task %s on %s; no new request was sent", rec.OperationID, *rec.TaskID, rec.UpdatedAt),
			}}, nil
		}
	case operations.Started, operations.Unknown:
		return nil, nil, &output.Error{
			Code:     output.CodeSubmissionUnknown,
			Message:  fmt.Sprintf("operation %s is recorded as %s since %s; reconcile it before submitting again (nothing was sent now)", rec.OperationID, rec.State, rec.UpdatedAt),
			Recovery: &output.Recovery{Action: "reconcile", Command: list},
			Hint:     EnvCredentialNote(cred) + resolveHint(list, rec.OperationID, rec.StartedAt),
			Result:   CreateResult{Submission: sub},
		}
	}
	detail := "no detail"
	if rec.Error != nil {
		detail = *rec.Error
	}
	return nil, nil, &output.Error{
		Code: output.CodeOperationConflict,
		Message: fmt.Sprintf("operation %s was already %s on %s (%s); use a new --operation-id to submit again, or release this one with: meshy operations resolve %s --not-created",
			rec.OperationID, rec.State, rec.UpdatedAt, detail, rec.OperationID),
		Result: CreateResult{Submission: sub},
	}
}

// pinnedID adjusts the error of a create the caller named with
// --operation-id and the server did not take. The id now records that
// outcome, so running the same command again is refused until the id is
// released, as in the 0.x releases: the error is not retryable as it
// stands, and a recovery that would send it again (retry, wait) becomes
// releasing the id.
func pinnedID(e *output.Error, id string) {
	release := "meshy operations resolve " + id + " --not-created"
	e.Retryable = false
	if e.Recovery != nil && (e.Recovery.Action == "retry" || e.Recovery.Action == "wait") {
		e.Recovery = &output.Recovery{Action: "release_operation", Command: release}
	}
	note := fmt.Sprintf("Operation %s now records this outcome: to send the request again, release it with `%s` or use a new --operation-id.", id, release)
	if e.Hint != "" {
		note = e.Hint + " " + note
	}
	e.Hint = note
}

// EnvCredentialNote opens the hint of a request whose outcome is unknown
// when it was sent with the key in MESHY_API_KEY. The commands the hint
// prints carry --profile and --api-key-file, not an environment variable:
// run where MESHY_API_KEY is not the same, the list reads another
// account's tasks, which do not include this one. Empty for any other
// source.
func EnvCredentialNote(cred credential.Credential) string {
	if cred.Source != credential.SourceEnv {
		return ""
	}
	return "This request was sent with the API key in " + credential.APIKeyEnv + ", which no flag carries: " +
		"run the commands here with the same " + credential.APIKeyEnv + " set, or the list shows another account's tasks. "
}

// resolveHint says how to close out an operation whose outcome is unknown.
func resolveHint(list, id, startedAt string) string {
	return fmt.Sprintf("Look for a task created around %s in `%s`, which lists the newest first, 10 to a page: "+
		"page on with --page-num 2, 3, … until the tasks are older than that. If it is there, "+
		"`meshy operations resolve %s --task-id <task-id>` binds it (a replay of this --operation-id returns it). "+
		"A miss right away does not prove the request created nothing: the server may still be finishing it. "+
		"Release the id with `meshy operations resolve %s --not-created` only if, several minutes after it was sent, "+
		"a fresh look paged back the same way still shows no such task. "+
		"While you cannot tell, leave the operation as it is and do not create again.", startedAt, list, id, id)
}

// noJournalHint is the way on for a create whose journal cannot be written,
// as in a sandbox that blocks the configuration directory: another directory
// for the journal. unrecorded is whether the journal has no record of the
// create. When it may have one, moving the journal would lose it, and the
// same --operation-id would create, and charge, again.
func noJournalHint(operationID string, unrecorded bool) string {
	if !unrecorded {
		return fmt.Sprintf("That journal may already have a record of operation %s, and a journal elsewhere would send this create again: do not set another %s for it. "+
			"Run this command where that journal can be written (outside the sandbox, if one blocks it).", operationID, operations.StateDirEnv)
	}
	return "Set " + operations.StateDirEnv + " to a directory this shell can write, by its absolute path, for new creates and keep it the same for them " +
		"(a journal knows only the creates recorded in it; keep earlier recorded operation IDs on the original journal, running outside the sandbox when it needs write access, so replaying them does not charge again), then run this command again. " +
		"Or run it outside the sandbox, if one blocks that path."
}

func journalWarning(err error) output.Warning {
	return output.Warning{Code: "journal_write_failed", Message: "operation journal update failed: " + err.Error()}
}

// payloadFingerprint is a digest of what a call sends besides the
// credential: path, query, headers and body. The body is the CLI's own
// encoding of the request, whose object keys are sorted, so the same
// request always has the same digest.
func payloadFingerprint(c Call) string {
	headers := map[string][]string{}
	for k, v := range c.Header {
		headers[http.CanonicalHeaderKey(k)] = v
	}
	b, _ := json.Marshal(struct {
		Method string              `json:"method"`
		Path   string              `json:"path"`
		Query  string              `json:"query"`
		Header map[string][]string `json:"header"`
		Body   json.RawMessage     `json:"body"`
	}{c.Method, c.Path, c.Query.Encode(), headers, nullIfEmpty(c.Body)})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func nullIfEmpty(b []byte) json.RawMessage {
	if b == nil {
		return json.RawMessage("null")
	}
	return b
}

// newOperationID is a random UUID (version 4).
func newOperationID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// isPayloadOnlyConflict reports whether err is an operation_conflict whose
// sole mismatch is the request payload fingerprint (credential, origin,
// resource, and operation id all matched).
func isPayloadOnlyConflict(err error) bool {
	e, ok := errors.AsType[*output.Error](err)
	if !ok || e.Code != output.CodeOperationConflict {
		return false
	}
	res, ok := e.Result.(map[string]any)
	if !ok {
		return false
	}
	differs, ok := res["conflict"].([]string)
	return ok && len(differs) == 1 && differs[0] == "payload"
}
