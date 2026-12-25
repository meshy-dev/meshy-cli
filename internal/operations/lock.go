package operations

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// The journal lock is a file created with O_EXCL, at the path and with the
// timings the 0.x releases use, so the two versions exclude each other. A
// lock older than lockStale was left by a process that died, and is broken.
const (
	lockStale = 60 * time.Second
	lockPoll  = 25 * time.Millisecond
)

// lockTimeout is how long to wait for a held lock; tests shorten it.
var lockTimeout = 10 * time.Second

// locked runs fn holding the journal lock.
func (s *Store) locked(fn func() error) error {
	path := filepath.Join(s.Root, "locks", "operations.lock")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return noAccess("cannot create the operations journal under %s: %v", s.Root, err)
	}
	deadline := time.Now().Add(lockTimeout)
	for {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			f.Close()
			defer os.Remove(path)
			return fn()
		}
		if !errors.Is(err, fs.ErrExist) {
			return noAccess("cannot take the operations journal lock %s: %v", path, err)
		}
		// A stale lock that cannot be removed (the journal is not writable
		// here) is waited for like a held one, not tried without end.
		var stuck error
		if info, err := os.Stat(path); err == nil && time.Since(info.ModTime()) > lockStale {
			if stuck = os.Remove(path); stuck == nil || errors.Is(stuck, fs.ErrNotExist) {
				continue
			}
		}
		if time.Now().After(deadline) {
			if stuck != nil {
				return noAccess("cannot remove the operations journal lock %s, left by a process that died: %v", path, stuck)
			}
			return &output.Error{
				Code:     output.CodeLocalIO,
				Message:  "timed out after " + lockTimeout.String() + " waiting for the lock " + path + "; if no other meshy process is running, delete that file",
				Recovery: &output.Recovery{Action: "retry"},
			}
		}
		time.Sleep(lockPoll)
	}
}
