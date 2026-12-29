package operations

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	clock := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	return &Store{
		Root:       t.TempDir(),
		PID:        4242,
		CLIVersion: "1.0.0-test",
		Now: func() time.Time {
			clock = clock.Add(time.Second)
			return clock
		},
		Alive: func(int) bool { return false },
	}
}

var ident = Identity{
	Resource:              "rigging.create",
	Endpoint:              "/v2/rigging",
	APIOrigin:             "https://api.meshy.ai",
	CredentialFingerprint: "cred",
	CredentialVerified:    true,
	PayloadFingerprint:    "payload",
}

func outErr(t *testing.T, err error) *output.Error {
	t.Helper()
	e, ok := errors.AsType[*output.Error](err)
	if !ok {
		t.Fatalf("error %T %v is not an *output.Error", err, err)
	}
	return e
}

func TestBeginWritesAStartedRecordInTheZeroXFormat(t *testing.T) {
	s := newStore(t)
	rec, existing, err := s.Begin("op-1", ident)
	if err != nil || existing {
		t.Fatal(existing, err)
	}
	b, err := os.ReadFile(filepath.Join(s.Root, "op-1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]any
	json.Unmarshal(b, &keys)
	// Every key the 0.x releases write, and no other: they read these
	// files too.
	want := []string{"api_origin", "cli_version", "credential_fingerprint", "endpoint", "error", "http_status", "operation_id",
		"payload_fingerprint", "pid", "request_id", "resource", "schema_version", "started_at", "state", "task_id", "updated_at"}
	got := make([]string, 0, len(keys))
	for k := range keys {
		got = append(got, k)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("keys %v, want %v", got, want)
	}
	if rec.State != Started || rec.StartedAt != "2026-11-30T12:00:01.000Z" || rec.PID != 4242 || keys["task_id"] != nil {
		t.Errorf("record %+v", rec)
	}
	if info, _ := os.Stat(filepath.Join(s.Root, "op-1.json")); info.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Errorf("record mode %v is readable by others", info.Mode())
	}
}

func TestBeginWithAnExistingID(t *testing.T) {
	cases := map[string]struct {
		change  func(*Identity)
		differs []string
	}{
		"same request":      {func(*Identity) {}, nil},
		"another payload":   {func(i *Identity) { i.PayloadFingerprint = "other" }, []string{"payload"}},
		"another command":   {func(i *Identity) { i.Resource = "remesh.create" }, []string{"resource"}},
		"another site":      {func(i *Identity) { i.APIOrigin = "https://api.meshy.cn" }, []string{"origin"}},
		"another key":       {func(i *Identity) { i.CredentialFingerprint = "other" }, []string{"credential"}},
		"unverified caller": {func(i *Identity) { i.CredentialVerified = false }, []string{"credential_unverified"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s := newStore(t)
			if _, _, err := s.Begin("op-1", ident); err != nil {
				t.Fatal(err)
			}
			again := ident
			tc.change(&again)
			rec, existing, err := s.Begin("op-1", again)
			if !existing || rec == nil || rec.OperationID != "op-1" {
				t.Fatalf("existing %v record %+v", existing, rec)
			}
			if tc.differs == nil {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			e := outErr(t, err)
			if e.Code != output.CodeOperationConflict {
				t.Fatalf("error %+v", e)
			}
			if got := e.Result.(map[string]any)["conflict"].([]string); !slices.Equal(got, tc.differs) {
				t.Errorf("conflict %v, want %v", got, tc.differs)
			}
		})
	}
}

func TestUpdate(t *testing.T) {
	s := newStore(t)
	s.Begin("op-1", ident)
	rec, err := s.Update("op-1", Patch{State: Accepted, TaskID: "task-1", RequestID: "req-1", HTTPStatus: 202})
	if err != nil {
		t.Fatal(err)
	}
	read, err := s.Read("op-1")
	if err != nil || *read.TaskID != "task-1" || *read.RequestID != "req-1" || *read.HTTPStatus != 202 || read.State != Accepted ||
		read.UpdatedAt == read.StartedAt || read.UpdatedAt != rec.UpdatedAt {
		t.Fatalf("record %+v %v", read, err)
	}
	if _, err := s.Update("op-missing", Patch{State: Unknown}); outErr(t, err).Code != output.CodeLocalIO {
		t.Errorf("updating a missing record: %v", err)
	}
}

func TestReadAndListRecordsTheZeroXReleasesWrote(t *testing.T) {
	s := newStore(t)
	fixture, err := os.ReadFile(filepath.Join("testdata", "zero-x_op_1.json"))
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(s.Root, "zero-x_op_1.json"), fixture, 0o600)
	rec, err := s.Read("zero-x op/1")
	if err != nil || rec.State != Unknown || *rec.HTTPStatus != 503 || rec.Resource != "text-to-3d" {
		t.Fatalf("record %+v %v", rec, err)
	}
	// Another id whose file name is the same is not this record.
	if _, err := s.Read("zero-x_op_1"); outErr(t, err).Code != output.CodeNotFound {
		t.Errorf("read under a colliding id: %v", err)
	}

	s.Begin("op-new", ident)
	os.WriteFile(filepath.Join(s.Root, "garbage.json"), []byte("{"), 0o600)
	recs, unreadable, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 || recs[0].OperationID != "zero-x op/1" || recs[1].OperationID != "op-new" {
		t.Errorf("records %+v, want the older one first", recs)
	}
	if len(unreadable) != 1 || filepath.Base(unreadable[0]) != "garbage.json" {
		t.Errorf("unreadable %v", unreadable)
	}
}

// Dir prefers MESHY_STATE_DIR, accepts its alias, and defaults to the
// configuration directory.
func TestDir(t *testing.T) {
	config := filepath.Join(t.TempDir(), "config")
	state, legacyState := filepath.Join(t.TempDir(), "state"), filepath.Join(t.TempDir(), "legacy-state")
	cases := map[string]struct {
		state       string
		legacyState string
		want        string
	}{
		"no state directory":                        {"", "", filepath.Join(config, "operations")},
		"a blank state directory":                   {"  ", "", filepath.Join(config, "operations")},
		"the state directory, trimmed":              {" " + state + " ", "", filepath.Join(state, "operations")},
		"the legacy alias, trimmed":                 {"", " " + legacyState + " ", filepath.Join(legacyState, "operations")},
		"the state directory takes precedence":      {" " + state + " ", legacyState, filepath.Join(state, "operations")},
		"blank state directory uses the legacy one": {"  ", legacyState, filepath.Join(legacyState, "operations")},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			env := map[string]string{
				"MESHY_CONFIG_DIR":    config,
				"MESHY_STATE_DIR":     c.state,
				"DSH_MESHY_STATE_DIR": c.legacyState,
			}
			if got, err := Dir(func(k string) string { return env[k] }); err != nil || got != c.want {
				t.Errorf("Dir = %q, %v; want %q", got, err, c.want)
			}
		})
	}
}

func TestListOfNoJournal(t *testing.T) {
	recs, unreadable, err := (&Store{Root: filepath.Join(t.TempDir(), "none")}).List()
	if err != nil || recs == nil || len(recs) != 0 || unreadable != nil {
		t.Fatalf("%v %v %v", recs, unreadable, err)
	}
}

func TestResolve(t *testing.T) {
	cases := map[string]struct {
		state    State
		taskID   string // empty: --not-created
		alive    bool
		force    bool
		conflict bool
		want     State // the record's state after; "" when it was released
	}{
		"unknown, task found":           {state: Unknown, taskID: "t-9", want: Accepted},
		"unknown, no task":              {state: Unknown, want: ""},
		"started by a dead process":     {state: Started, taskID: "t-9", want: Accepted},
		"started by a live process":     {state: Started, taskID: "t-9", alive: true, conflict: true},
		"started by a live one, forced": {state: Started, alive: true, force: true, want: ""},
		"accepted, same task":           {state: Accepted, taskID: "t-1", want: Accepted},
		"accepted, another task":        {state: Accepted, taskID: "t-9", conflict: true},
		"accepted, not created":         {state: Accepted, conflict: true},
		"rejected, task found":          {state: Rejected, taskID: "t-9", conflict: true},
		"rejected, released":            {state: Rejected, want: ""},
		"not submitted, released":       {state: NotSubmitted, want: ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s := newStore(t)
			s.Alive = func(pid int) bool { return tc.alive && pid == 4242 }
			s.Begin("op-1", ident)
			if tc.state != Started {
				task := ""
				if tc.state == Accepted {
					task = "t-1"
				}
				s.Update("op-1", Patch{State: tc.state, TaskID: task})
			}
			res, err := s.Resolve("op-1", tc.taskID, tc.force)
			if tc.conflict {
				if e := outErr(t, err); e.Code != output.CodeOperationConflict {
					t.Fatalf("error %+v", e)
				}
				if rec, _ := s.Read("op-1"); rec.State != tc.state {
					t.Errorf("a refused resolve changed the record to %s", rec.State)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if res.PreviousState != tc.state {
				t.Errorf("previous state %s", res.PreviousState)
			}
			if tc.want == "" {
				if res.Resolution != "not_created" || res.Record != nil || res.ArchivedTo == nil {
					t.Fatalf("result %+v", res)
				}
				if _, err := s.Read("op-1"); outErr(t, err).Code != output.CodeNotFound {
					t.Errorf("the id was not released: %v", err)
				}
				b, err := os.ReadFile(*res.ArchivedTo)
				if err != nil || !strings.Contains(string(b), `"as": "not_created"`) || filepath.Dir(*res.ArchivedTo) != filepath.Join(s.Root, "resolved") {
					t.Errorf("archive %s: %s %v", *res.ArchivedTo, b, err)
				}
				// The id is free: the same operation id starts afresh.
				if _, existing, err := s.Begin("op-1", ident); existing || err != nil {
					t.Errorf("begin after release: %v %v", existing, err)
				}
				return
			}
			rec, err := s.Read("op-1")
			if err != nil || rec.State != tc.want || *rec.TaskID != tc.taskID || res.Resolution != "created" {
				t.Fatalf("record %+v result %+v %v", rec, res, err)
			}
		})
	}
	if _, err := newStore(t).Resolve("op-none", "", false); outErr(t, err).Code != output.CodeNotFound {
		t.Errorf("resolving a missing operation: %v", err)
	}
}

// The vectors are the 0.x releases' safeSegment, so both versions find the
// same file for an id.
func TestFileSegmentMatchesTheZeroXReleases(t *testing.T) {
	cases := map[string]string{
		"zero-x op/1":            "zero-x_op_1",
		"..a..b..":               "a..b",
		"CON":                    "_CON",
		"con.txt":                "_con.txt",
		"a  b//c":                "a_b_c",
		"":                       "op",
		"ok-id_1.2":              "ok-id_1.2",
		"é漢字":                    "_",
		strings.Repeat("x", 130): strings.Repeat("x", 120),
	}
	for in, want := range cases {
		if got := fileSegment(in); got != want {
			t.Errorf("fileSegment(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLock(t *testing.T) {
	s := newStore(t)
	lock := filepath.Join(s.Root, "locks", "operations.lock")
	os.MkdirAll(filepath.Dir(lock), 0o700)

	t.Run("a lock left by a dead process is broken", func(t *testing.T) {
		os.WriteFile(lock, nil, 0o600)
		old := time.Now().Add(-2 * time.Minute)
		os.Chtimes(lock, old, old)
		if _, _, err := s.Begin("op-stale", ident); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(lock); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("lock left behind: %v", err)
		}
	})
	t.Run("a dead process's lock in a journal that cannot be written ends the wait", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("POSIX permissions as a non-root user")
		}
		defer func(d time.Duration) { lockTimeout = d }(lockTimeout)
		lockTimeout = 50 * time.Millisecond
		os.WriteFile(lock, nil, 0o600)
		defer os.Remove(lock)
		old := time.Now().Add(-2 * time.Minute)
		os.Chtimes(lock, old, old)
		os.Chmod(filepath.Dir(lock), 0o500)
		defer os.Chmod(filepath.Dir(lock), 0o700)
		_, _, err := s.Begin("op-stuck", ident)
		if e := outErr(t, err); e.Code != output.CodeLocalIO || !errors.Is(err, ErrNoAccess) || !strings.Contains(e.Message, lock) {
			t.Fatalf("error %+v", e)
		}
	})
	t.Run("a held lock times out as local_io", func(t *testing.T) {
		defer func(d time.Duration) { lockTimeout = d }(lockTimeout)
		lockTimeout = 50 * time.Millisecond
		os.WriteFile(lock, nil, 0o600)
		defer os.Remove(lock)
		_, _, err := s.Begin("op-held", ident)
		if e := outErr(t, err); e.Code != output.CodeLocalIO || !strings.Contains(e.Message, lock) {
			t.Fatalf("error %+v", e)
		}
		if _, err := os.Stat(filepath.Join(s.Root, "op-held.json")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("a record was written without the lock: %v", err)
		}
		// On Windows readers wait for the lock too; elsewhere they need none.
		if runtime.GOOS != "windows" {
			if _, _, err := s.List(); err != nil {
				t.Errorf("List needed the lock: %v", err)
			}
			return
		}
		if _, _, err := s.List(); outErr(t, err).Code != output.CodeLocalIO {
			t.Errorf("List did not wait for the lock: %v", err)
		}
		if _, err := s.Read("op-stale"); outErr(t, err).Code != output.CodeLocalIO {
			t.Errorf("Read did not wait for the lock: %v", err)
		}
	})
}

func TestProcessAlive(t *testing.T) {
	if !processAlive(os.Getppid()) {
		t.Error("the parent process is not alive")
	}
	if (&Store{}).alive(os.Getpid()) {
		t.Error("the current process counts as another live process")
	}
}

func TestProcessAliveAfterExit(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if processAlive(cmd.Process.Pid) {
		t.Errorf("process %d still counts as alive after it exited", cmd.Process.Pid)
	}
}

// Two ids can share a file name; a second one must not take over the
// first one's record.
func TestBeginRefusesAnIDThatSharesAnotherOnesFile(t *testing.T) {
	s := newStore(t)
	if _, _, err := s.Begin("a b", ident); err != nil {
		t.Fatal(err)
	}
	_, _, err := s.Begin("a_b", ident)
	if e := outErr(t, err); e.Code != output.CodeOperationConflict || !strings.Contains(e.Message, "a b") {
		t.Fatalf("error %+v", e)
	}
	if rec, err := s.Read("a b"); err != nil || rec.OperationID != "a b" {
		t.Errorf("the first record was replaced: %+v %v", rec, err)
	}
}

func TestCheckID(t *testing.T) {
	cases := map[string]bool{
		"op-1":                                 true,
		"batch_2026.12-01":                     true,
		"_x":                                   true,
		"0193a1b2-0000-7000-8000-000000000001": true,
		strings.Repeat("a", 120):               true,
		strings.Repeat("a", 121):               false,
		"":                                     false,
		"draft batch":                          false,
		"-batch":                               false,
		".hidden":                              false,
		"a/b":                                  false,
		"a$b":                                  false,
		"é":                                    false,
	}
	for id, ok := range cases {
		if err := CheckID(id); (err == nil) != ok {
			t.Errorf("CheckID(%q) = %v, want ok=%v", id, err, ok)
		}
	}
}

// Even when two processes both believe they hold the lock (both broke the
// same stale lock), only one can put a new record in place; the other is
// refused before it sends anything.
func TestCreateNeverReplacesARecord(t *testing.T) {
	s := newStore(t)
	rec := &Record{SchemaVersion: schemaVersion, OperationID: "op-1", State: Started}
	path := filepath.Join(s.Root, "op-1.json")
	if err := s.create(path, rec); err != nil {
		t.Fatal(err)
	}
	other := *rec
	other.State = Accepted
	if err := s.create(path, &other); !errors.Is(err, errExists) {
		t.Fatalf("second create: %v, want errExists", err)
	}
	if got, _ := readFile(path); got.State != Started {
		t.Errorf("the record was replaced: %+v", got)
	}
	entries, _ := os.ReadDir(s.Root)
	if len(entries) != 1 {
		t.Errorf("left behind %d files, want only the record", len(entries))
	}
}

func TestReadingAJournalThatWasNeverWrittenCreatesNothing(t *testing.T) {
	root := filepath.Join(t.TempDir(), "operations")
	s := &Store{Root: root}
	if recs, _, err := s.List(); err != nil || len(recs) != 0 {
		t.Fatalf("%v %v", recs, err)
	}
	if _, err := s.Read("op"); outErr(t, err).Code != output.CodeNotFound {
		t.Errorf("read: %v", err)
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("reading created the journal: %v", err)
	}
}

func TestBeginLosesTheRaceToAnotherProcess(t *testing.T) {
	s := newStore(t)
	other := &Store{Root: s.Root, PID: 7, Now: s.Now}
	s.beforeCreate = func() {
		// The other process writes the same id, bypassing the lock the
		// way a second taker of a stale lock would.
		if err := other.create(other.path("op-1"), &Record{SchemaVersion: schemaVersion, OperationID: "op-1", State: Started, PID: 7}); err != nil {
			t.Error(err)
		}
	}
	_, _, err := s.Begin("op-1", ident)
	if e := outErr(t, err); e.Code != output.CodeOperationConflict || !strings.Contains(e.Message, "nothing was submitted") {
		t.Fatalf("error %+v", e)
	}
	if rec, _ := readFile(s.path("op-1")); rec.PID != 7 {
		t.Errorf("the other process's record was replaced: %+v", rec)
	}
}

// A 0.x process may read a record without the lock while this one updates
// or releases it. On Windows that takes a rename and remove that work on a
// file open with delete sharing.
func TestUpdateAndReleaseWhileAReaderHasTheRecordOpen(t *testing.T) {
	s := newStore(t)
	s.Begin("op-1", ident)
	reader, err := openShared(s.path("op-1"))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if _, err := s.Update("op-1", Patch{State: Unknown}); err != nil {
		t.Fatalf("update with a reader open: %v", err)
	}
	// The update put a new file in place; hold that one for the release.
	current, err := openShared(s.path("op-1"))
	if err != nil {
		t.Fatal(err)
	}
	defer current.Close()
	if _, err := s.Resolve("op-1", "", false); err != nil {
		t.Fatalf("release with a reader open: %v", err)
	}
}

// On macOS and Linux a read needs no write access to the journal, and a
// journal that cannot be looked at is an error, not an empty one.
func TestReadingWithoutWriteAccess(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("POSIX permissions as a non-root user")
	}
	s := newStore(t)
	s.Begin("op-1", ident)
	os.Chmod(s.Root, 0o500)
	defer os.Chmod(s.Root, 0o700)
	if recs, _, err := s.List(); err != nil || len(recs) != 1 {
		t.Fatalf("list of a read-only journal: %v %v", recs, err)
	}
	if _, err := s.Read("op-1"); err != nil {
		t.Fatalf("show of a read-only journal: %v", err)
	}

	parent := filepath.Dir(s.Root)
	os.Chmod(parent, 0o000)
	defer os.Chmod(parent, 0o700)
	if _, _, err := s.List(); outErr(t, err).Code != output.CodeLocalIO {
		t.Errorf("list of an unreachable journal: %v", err)
	}
	if _, err := s.Read("op-1"); outErr(t, err).Code != output.CodeLocalIO {
		t.Errorf("show of an unreachable journal: %v", err)
	}
}

// Find reads under the journal lock: a record another process is still
// writing (its file created, its content not yet in) is read once that
// process is done, not reported as broken.
func TestFindWaitsForARecordBeingWritten(t *testing.T) {
	s := newStore(t)
	if _, _, err := s.Begin("op-1", ident); err != nil {
		t.Fatal(err)
	}
	full, err := os.ReadFile(s.path("op-1"))
	if err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(s.Root, "locks", "operations.lock")
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path("op-1"), full[:5], 0o600); err != nil {
		t.Fatal(err)
	}
	type found struct {
		rec *Record
		err error
	}
	done := make(chan found, 1)
	go func() {
		rec, err := s.Find("op-1", ident)
		done <- found{rec, err}
	}()
	time.Sleep(4 * lockPoll) // the writer is still at it
	if err := os.WriteFile(s.path("op-1"), full, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if got := <-done; got.err != nil || got.rec == nil || got.rec.OperationID != "op-1" {
		t.Errorf("Find = %+v, %v; want the record once written", got.rec, got.err)
	}
}
