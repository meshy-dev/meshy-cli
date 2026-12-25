// Package operations is the local journal of create requests, the record
// that makes a create at most once.
//
// A record is written before the POST leaves (state started) and updated
// when its outcome is known: accepted (the server returned the task), rejected
// (it refused the request), not_submitted (the request never left) or unknown
// (it was sent and nothing proves what happened). Reusing an operation id
// replays the record instead of sending again, when the request is the same.
//
// Records live under <state dir>/operations/ when MESHY_STATE_DIR (or its
// alias) is set, or under <config dir>/operations/ otherwise. Each
// operation has one file in the format the 0.x releases write, under the same
// lock, so either version can list and resolve the other's records. They hold
// no secret: the credential and the request are kept only as one-way digests,
// and a failure keeps the error message it ended with.
//
// It is a local record, not a server-side idempotency key: it cannot tell
// whether the server created a task whose response was lost.
package operations

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/config"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

// State is where a create stands.
type State string

// States.
const (
	Started      State = "started"
	Accepted     State = "accepted"
	Rejected     State = "rejected"
	Unknown      State = "unknown"
	NotSubmitted State = "not_submitted"
)

// States lists every state, in the order a record moves through them.
var States = []State{Started, Accepted, Rejected, Unknown, NotSubmitted}

// schemaVersion is the record format, shared with the 0.x releases.
const schemaVersion = 1

// Record is one journaled create.
type Record struct {
	SchemaVersion int    `json:"schema_version"`
	OperationID   string `json:"operation_id"`
	State         State  `json:"state"`
	// Resource is the command ("rigging.create").
	Resource string `json:"resource"`
	// Endpoint is the API path it posts to.
	Endpoint              string      `json:"endpoint"`
	APIOrigin             string      `json:"api_origin"`
	CredentialFingerprint string      `json:"credential_fingerprint"`
	PayloadFingerprint    string      `json:"payload_fingerprint"`
	StartedAt             string      `json:"started_at"`
	UpdatedAt             string      `json:"updated_at"`
	TaskID                *string     `json:"task_id"`
	RequestID             *string     `json:"request_id"`
	HTTPStatus            *int        `json:"http_status"`
	Error                 *string     `json:"error"`
	PID                   int         `json:"pid"`
	CLIVersion            string      `json:"cli_version"`
	Resolution            *Resolution `json:"resolution,omitempty"`
}

// Resolution is the caller's reconciliation of a started or unknown record.
type Resolution struct {
	// As is created or not_created.
	As            string `json:"as"`
	PreviousState State  `json:"previous_state"`
	At            string `json:"at"`
}

// Identity is what makes two creates the same request.
type Identity struct {
	Resource              string
	Endpoint              string
	APIOrigin             string
	CredentialFingerprint string
	// CredentialVerified is false when nothing stable identifies the
	// account; such a credential may start an operation but is never
	// granted a replay of one.
	CredentialVerified bool
	PayloadFingerprint string
}

// Store is the journal in one directory.
type Store struct {
	Root       string
	PID        int
	CLIVersion string
	// Now and Alive replace the clock and the process check when set
	// (tests).
	Now   func() time.Time
	Alive func(pid int) bool

	// beforeCreate, when set, runs in Begin after it found no record and
	// before it writes one (tests: another process wins that race).
	beforeCreate func()
}

// StateDirEnv names the base directory for the operations journal.
const StateDirEnv = "MESHY_STATE_DIR"

// hostStateDirEnv is the older name, read when StateDirEnv is not set. A
// host app still needs it: DeepSeek Harness runs its shell in a sandbox that
// cannot write the configuration directory, and lets its plugin set only
// DSH_* variables.
const hostStateDirEnv = "DSH_MESHY_STATE_DIR"

// Dir is the journal directory: operations under MESHY_STATE_DIR, then its
// alias, else under the configuration directory. A relative value is
// relative to the working directory, as config.Dir takes its own.
func Dir(getenv func(string) string) (string, error) {
	if dir := strings.TrimSpace(getenv(StateDirEnv)); dir != "" {
		return filepath.Join(dir, "operations"), nil
	}
	if dir := strings.TrimSpace(getenv(hostStateDirEnv)); dir != "" {
		return filepath.Join(dir, "operations"), nil
	}
	dir, err := config.Dir(getenv)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "operations"), nil
}

// ErrNoAccess marks a failure to write the journal, or to look at it: the
// journal itself, not a record in it, is out of this process's reach.
var ErrNoAccess = errors.New("operations journal not accessible")

func noAccess(format string, args ...any) error {
	e := output.Errorf(output.CodeLocalIO, format, args...)
	e.Err = ErrNoAccess
	return e
}

// Lacks reports whether the journal certainly has no record of operation id,
// without the lock, so it also answers for a journal that cannot be written.
// A journal that cannot be looked at may have one.
func (s *Store) Lacks(id string) bool {
	_, err := os.Lstat(s.path(id))
	return errors.Is(err, fs.ErrNotExist)
}

// Begin starts operation id for a request, under the journal lock. When a
// record with that id exists for the same request it is returned with
// existing set, and nothing is written. When it exists for a different
// request, Begin fails with operation_conflict naming what differs.
// Otherwise it writes a started record.
func (s *Store) Begin(id string, ident Identity) (rec *Record, existing bool, err error) {
	err = s.locked(func() error {
		old, err := readFile(s.path(id))
		if err != nil {
			return err
		}
		if old != nil {
			rec, existing = old, true
			return sameOperation(old, id, ident)
		}
		ts := s.timestamp()
		rec = &Record{
			SchemaVersion:         schemaVersion,
			OperationID:           id,
			State:                 Started,
			Resource:              ident.Resource,
			Endpoint:              ident.Endpoint,
			APIOrigin:             ident.APIOrigin,
			CredentialFingerprint: ident.CredentialFingerprint,
			PayloadFingerprint:    ident.PayloadFingerprint,
			StartedAt:             ts,
			UpdatedAt:             ts,
			PID:                   s.PID,
			CLIVersion:            s.CLIVersion,
		}
		if s.beforeCreate != nil {
			s.beforeCreate()
		}
		if err := s.create(s.path(id), rec); errors.Is(err, errExists) {
			return &output.Error{
				Code:    output.CodeOperationConflict,
				Message: fmt.Sprintf("operation %s was started by another process at the same moment; nothing was submitted. Run it again to see that operation's outcome", id),
			}
		} else if err != nil {
			return err
		}
		return nil
	})
	return rec, existing, err
}

// Find decides operation id as Begin does, under the journal lock, and
// writes nothing: the record of the same request, an error for a record of
// another one (or another id stored in the same journal file) or one it
// cannot read, and neither when there is no record. The lock keeps it from
// reading a record another process is still writing.
func (s *Store) Find(id string, ident Identity) (*Record, error) {
	if ok, err := s.present(); err != nil || !ok {
		return nil, err
	}
	var rec *Record
	err := s.locked(func() error {
		old, err := readFile(s.path(id))
		if err != nil || old == nil {
			return err
		}
		if err := sameOperation(old, id, ident); err != nil {
			return err
		}
		rec = old
		return nil
	})
	return rec, err
}

// sameOperation checks that record old, read for operation id, is that
// operation's for the request ident describes.
func sameOperation(old *Record, id string, ident Identity) error {
	if old.OperationID != id {
		return &output.Error{
			Code: output.CodeOperationConflict,
			Message: fmt.Sprintf("operation id %s is stored in the same journal file as operation %s; nothing was submitted. Use another --operation-id",
				id, old.OperationID),
		}
	}
	return conflictWith(old, id, ident)
}

func conflictWith(old *Record, id string, ident Identity) error {
	result := map[string]any{"submission": SubmissionOf(old)}
	if !ident.CredentialVerified {
		result["conflict"] = []string{"credential_unverified"}
		return &output.Error{
			Code: output.CodeOperationConflict,
			Message: fmt.Sprintf("operation %s already exists, but the current credential carries no account identity, so it cannot be confirmed as the same account; "+
				"nothing was submitted. Log in again, or use a new --operation-id", id),
			Recovery: &output.Recovery{Action: "login"},
			Result:   result,
		}
	}
	var differs []string
	if old.Resource != ident.Resource {
		differs = append(differs, "resource")
	}
	if old.APIOrigin != ident.APIOrigin {
		differs = append(differs, "origin")
	}
	if old.CredentialFingerprint != ident.CredentialFingerprint {
		differs = append(differs, "credential")
	}
	if old.PayloadFingerprint != ident.PayloadFingerprint {
		differs = append(differs, "payload")
	}
	if len(differs) == 0 {
		return nil
	}
	result["conflict"] = differs
	return &output.Error{
		Code: output.CodeOperationConflict,
		Message: fmt.Sprintf("operation %s already exists for a different request (%s differ); nothing was submitted. Use a new --operation-id for a new request",
			id, strings.Join(differs, ", ")),
		Result: result,
	}
}

// Patch is the outcome a record is updated with.
type Patch struct {
	State      State
	TaskID     string
	RequestID  string
	HTTPStatus int
	Error      string
}

// Update records the outcome of operation id.
func (s *Store) Update(id string, p Patch) (*Record, error) {
	var rec *Record
	err := s.locked(func() error {
		var err error
		rec, err = s.read(id)
		if err != nil {
			return err
		}
		if rec == nil {
			return output.Errorf(output.CodeLocalIO, "operation record %s disappeared before it could be updated", id)
		}
		rec.State = p.State
		rec.TaskID = optional(p.TaskID)
		rec.RequestID = optional(p.RequestID)
		rec.HTTPStatus = nil
		if p.HTTPStatus != 0 {
			rec.HTTPStatus = &p.HTTPStatus
		}
		rec.Error = optional(p.Error)
		rec.UpdatedAt = s.timestamp()
		return s.write(s.path(id), rec)
	})
	return rec, err
}

// Read returns record id, or a not_found error naming the directory.
func (s *Store) Read(id string) (*Record, error) {
	if ok, err := s.present(); err != nil {
		return nil, err
	} else if !ok {
		return nil, s.notFound(id)
	}
	var rec *Record
	err := s.reading(func() error {
		var err error
		rec, err = s.read(id)
		return err
	})
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, s.notFound(id)
	}
	return rec, nil
}

// List returns every record, oldest first, and the files it could not read.
func (s *Store) List() ([]Record, []string, error) {
	if ok, err := s.present(); err != nil {
		return nil, nil, err
	} else if !ok {
		return []Record{}, nil, nil
	}
	var records []Record
	var unreadable []string
	err := s.reading(func() error {
		var err error
		records, unreadable, err = s.list()
		return err
	})
	return records, unreadable, err
}

// present reports whether the journal directory is there; reading a
// journal that was never written creates nothing. A directory that cannot
// be looked at is an error, not an empty journal.
func (s *Store) present() (bool, error) {
	_, err := os.Stat(s.Root)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	}
	return false, noAccess("cannot read the operations journal %s: %v", s.Root, err)
}

// reading runs a read of the journal. On Windows it holds the journal lock:
// Go opens files there without delete sharing, so a record open in this
// process would make another process's rename over it fail, and the 0.x
// releases rename under the lock. Elsewhere a rename never waits for
// readers, and a read needs no write access to the journal.
func (s *Store) reading(fn func() error) error {
	if runtime.GOOS == "windows" {
		return s.locked(fn)
	}
	return fn()
}

func (s *Store) list() ([]Record, []string, error) {
	entries, err := os.ReadDir(s.Root)
	if err != nil {
		return nil, nil, output.Errorf(output.CodeLocalIO, "cannot read the operations journal %s: %v", s.Root, err)
	}
	records := []Record{}
	var unreadable []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		path := filepath.Join(s.Root, e.Name())
		rec, err := readFile(path)
		if err != nil || rec == nil {
			unreadable = append(unreadable, path)
			continue
		}
		records = append(records, *rec)
	}
	slices.SortStableFunc(records, func(a, b Record) int { return strings.Compare(a.StartedAt, b.StartedAt) })
	return records, unreadable, nil
}

// ResolveResult is what resolve did.
type ResolveResult struct {
	OperationID   string `json:"operation_id"`
	PreviousState State  `json:"previous_state"`
	// Resolution is created or not_created.
	Resolution string `json:"resolution"`
	// Record is the record as it now stands; null after not_created, when
	// the id is free again.
	Record *Record `json:"record"`
	// ArchivedTo is where a released record was kept.
	ArchivedTo *string `json:"archived_to"`
}

// Resolve records what the caller found when reconciling a started or
// unknown record with the task list. A non-empty taskID binds that task (a
// replay then returns it without a new POST); an empty one releases the
// id, moving the record to resolved/ so the same --operation-id submits
// again. An accepted record is never changed (binding the task it already
// has is a no-op). A started record whose process is still running may
// still be in flight, so it is refused unless force.
func (s *Store) Resolve(id, taskID string, force bool) (*ResolveResult, error) {
	var res *ResolveResult
	err := s.locked(func() error {
		rec, err := s.read(id)
		if err != nil {
			return err
		}
		if rec == nil {
			return s.notFound(id)
		}
		previous := rec.State
		conflict := func(format string, args ...any) error {
			return &output.Error{
				Code:    output.CodeOperationConflict,
				Message: fmt.Sprintf(format, args...),
				Result:  map[string]any{"submission": SubmissionOf(rec)},
			}
		}
		created := taskID != ""
		switch {
		case previous == Accepted && created && rec.TaskID != nil && *rec.TaskID == taskID:
			res = &ResolveResult{OperationID: id, PreviousState: previous, Resolution: "created", Record: rec}
			return nil
		case previous == Accepted:
			return conflict("operation %s was accepted as task %s; there is nothing to resolve (a replay returns that task)", id, deref(rec.TaskID, "(unknown)"))
		case created && (previous == Rejected || previous == NotSubmitted):
			return conflict("operation %s is %s, so the server created no task for it; use --not-created to submit it again", id, previous)
		case previous == Started && !force && s.alive(rec.PID):
			return conflict("operation %s was started by process %d, which is still running, so its request may still be in flight; "+
				"wait for it to exit, or pass --force if that process is not meshy", id, rec.PID)
		}
		at := s.timestamp()
		stamp := &Resolution{PreviousState: previous, At: at}
		if created {
			stamp.As = "created"
			rec.State, rec.TaskID, rec.UpdatedAt, rec.Resolution = Accepted, &taskID, at, stamp
			if err := s.write(s.path(id), rec); err != nil {
				return err
			}
			res = &ResolveResult{OperationID: id, PreviousState: previous, Resolution: "created", Record: rec}
			return nil
		}
		stamp.As = "not_created"
		rec.UpdatedAt, rec.Resolution = at, stamp
		archived := filepath.Join(s.Root, "resolved", fileSegment(id)+"."+strings.NewReplacer(":", "-", ".", "-").Replace(at)+".json")
		if err := s.create(archived, rec); errors.Is(err, errExists) {
			return output.Errorf(output.CodeLocalIO, "cannot archive operation %s: %s already exists", id, archived)
		} else if err != nil {
			return err
		}
		if err := removeFile(s.path(id)); err != nil {
			return output.Errorf(output.CodeLocalIO, "operation %s was archived to %s but its record could not be removed: %v", id, archived, err)
		}
		res = &ResolveResult{OperationID: id, PreviousState: previous, Resolution: "not_created", ArchivedTo: &archived}
		return nil
	})
	return res, err
}

// Submission is the envelope's result.submission.
type Submission struct {
	State       State   `json:"state"`
	OperationID string  `json:"operation_id"`
	TaskID      *string `json:"task_id"`
	RequestID   *string `json:"request_id,omitempty"`
	// Replayed is set when the outcome came from the journal and nothing
	// was sent.
	Replayed bool `json:"replayed,omitempty"`
}

// SubmissionOf is the submission a record stands for.
func SubmissionOf(r *Record) Submission {
	return Submission{State: r.State, OperationID: r.OperationID, TaskID: r.TaskID}
}

func (s *Store) notFound(id string) error {
	return &output.Error{
		Code:     output.CodeNotFound,
		Message:  fmt.Sprintf("no operation %s in %s", id, s.Root),
		Recovery: &output.Recovery{Action: "none", Command: "meshy operations list"},
	}
}

func (s *Store) path(id string) string { return filepath.Join(s.Root, fileSegment(id)+".json") }

// read returns record id, or nil when there is none. A file whose
// operation_id differs belongs to another id with the same file name.
func (s *Store) read(id string) (*Record, error) {
	rec, err := readFile(s.path(id))
	if err != nil {
		return nil, err
	}
	if rec != nil && rec.OperationID != id {
		return nil, nil
	}
	return rec, nil
}

func readFile(path string) (*Record, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, output.Errorf(output.CodeLocalIO, "operation record %s is unreadable: %v", path, err)
	}
	var rec Record
	if err := json.Unmarshal(b, &rec); err != nil || rec.SchemaVersion != schemaVersion {
		if err == nil {
			err = fmt.Errorf("schema_version %d", rec.SchemaVersion)
		}
		return nil, output.Errorf(output.CodeLocalIO, "operation record %s is unreadable: %v", path, err)
	}
	return &rec, nil
}

// errExists is a publish that found its target already there.
var errExists = errors.New("already exists")

// write replaces path with rec through a temporary file in the same
// directory (created with mode 0600), so a reader never sees half a record.
func (s *Store) write(path string, rec *Record) error {
	return s.publish(path, rec, false)
}

// create writes rec to path only if path does not exist yet, failing with
// errExists otherwise. It is what puts a new record or an archive in place:
// even two processes that both believe they hold the lock (both broke the
// same stale lock) cannot both create the same record.
func (s *Store) create(path string, rec *Record) error {
	return s.publish(path, rec, true)
}

// publish moves a temporary file holding rec to path: by rename, which
// replaces path, or exclusively, by a hard link that fails when path exists.
// Where the file system has no hard links, the exclusive form creates path
// with O_EXCL and writes it in place, as the 0.x releases do.
func (s *Store) publish(path string, rec *Record, exclusive bool) error {
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return noAccess("cannot create %s: %v", dir, err)
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return noAccess("cannot write %s: %v", path, err)
	}
	defer os.Remove(tmp.Name())
	_, werr := tmp.Write(b)
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	switch {
	case werr != nil:
	case !exclusive:
		werr = replaceFile(tmp.Name(), path)
	default:
		werr = os.Link(tmp.Name(), path)
		if werr != nil && !errors.Is(werr, fs.ErrExist) {
			werr = createInPlace(path, b)
		}
		if errors.Is(werr, fs.ErrExist) {
			return errExists
		}
	}
	if werr != nil {
		return noAccess("cannot write %s: %v", path, werr)
	}
	return nil
}

// createInPlace creates path with O_EXCL and writes b to it. A failed
// write removes the file it created, so the id stays free.
func createInPlace(path string, b []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(b)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		os.Remove(path)
	}
	return werr
}

// replaceFile renames tmp over file, in one directory, and removeFile
// removes file. Both go through os.Root because on Windows its rename and
// remove use POSIX semantics, which work on a file another process holds
// open with delete sharing, as the 0.x releases (Node) open it to read
// without the lock; os.Rename there fails while such a reader has it open.
func replaceFile(tmp, file string) error {
	root, err := os.OpenRoot(filepath.Dir(file))
	if err != nil {
		return err
	}
	defer root.Close()
	return root.Rename(filepath.Base(tmp), filepath.Base(file))
}

func removeFile(file string) error {
	root, err := os.OpenRoot(filepath.Dir(file))
	if err != nil {
		return err
	}
	defer root.Close()
	return root.Remove(filepath.Base(file))
}

func (s *Store) timestamp() string {
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	return now().UTC().Format("2006-01-02T15:04:05.000Z")
}

func (s *Store) alive(pid int) bool {
	if s.Alive != nil {
		return s.Alive(pid)
	}
	return pid > 0 && pid != os.Getpid() && processAlive(pid)
}

var (
	unsafeRun       = regexp.MustCompile(`[^A-Za-z0-9._-]+`)
	underscores     = regexp.MustCompile(`_{2,}`)
	windowsReserved = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[1-9]|lpt[1-9])(\..*)?$`)
)

// idPattern is what a new operation id may be: a single shell word that is
// not an option, so the commands the CLI prints with it run as printed. Its
// file name still comes from fileSegment, so two valid ids can share one
// (a and a.); Begin refuses the second.
var idPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,119}$`)

// CheckID refuses an operation id a create may not start under. Records
// the 0.x releases wrote under other ids can still be shown and resolved.
func CheckID(id string) error {
	if !idPattern.MatchString(id) {
		return fmt.Errorf("%q is not a valid operation id: use 1 to 120 letters, digits, '.', '_' or '-', starting with a letter, digit or '_'", id)
	}
	return nil
}

// fileSegment is the file name of an operation id, the way the 0.x
// releases derive it, so both find the same file. It is lossy: two ids can
// share one, which read tells apart by the operation_id inside.
func fileSegment(id string) string {
	s := unsafeRun.ReplaceAllString(id, "_")
	s = strings.Trim(s, ".")
	s = underscores.ReplaceAllString(s, "_")
	if s == "" {
		s = "op"
	}
	if windowsReserved.MatchString(s) {
		s = "_" + s
	}
	if len(s) > 120 {
		s = s[:120]
	}
	return s
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func deref(s *string, fallback string) string {
	if s == nil {
		return fallback
	}
	return *s
}
