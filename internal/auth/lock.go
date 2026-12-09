package auth

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// The lock that guards a credentials file is the one the 0.x releases take,
// so a Go process and a 0.x process running side by side (several agents on
// one machine is the normal case) never interleave their read-modify-write:
// locks/<file name>.lock next to the file, created with O_EXCL, removed on
// release. A lock older than lockStale is a crashed process's leftover and
// is broken.
const (
	lockTimeout = 30 * time.Second
	lockStale   = 60 * time.Second
	lockPoll    = 25 * time.Millisecond
)

func lockPathFor(file string) string {
	return filepath.Join(filepath.Dir(file), "locks", filepath.Base(file)+".lock")
}

// lockFile takes the exclusive lock keyed to file and returns its release.
func lockFile(ctx context.Context, file string) (release func(), err error) {
	lock := lockPathFor(file)
	if err := os.MkdirAll(filepath.Dir(lock), 0o700); err != nil {
		return nil, localIO(writeFailed(err), "creating the lock directory")
	}
	deadline := time.Now().Add(lockTimeout)
	var refused error
	for {
		f, err := os.OpenFile(lock, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		switch {
		case err == nil:
			return func() {
				_ = f.Close()
				_ = os.Remove(lock)
			}, nil
		case errors.Is(err, fs.ErrExist):
			refused = nil
			info, serr := os.Stat(lock)
			switch {
			case errors.Is(serr, fs.ErrNotExist):
				// The holder released it between the open and the stat.
				continue
			case serr != nil:
				refused = serr
			case time.Since(info.ModTime()) > lockStale:
				rerr := os.Remove(lock)
				if rerr == nil || errors.Is(rerr, fs.ErrNotExist) {
					continue
				}
				// A leftover that cannot be removed is waited on like a
				// held lock, so the deadline and Ctrl-C still end the wait.
				refused = writeFailed(rerr)
			}
		case runtime.GOOS == "windows" && errors.Is(err, fs.ErrPermission):
			// A lock file another process has just removed stays "delete
			// pending" while anything (an antivirus scan, a stat) still has
			// it open, and creating it again is refused as access denied
			// until then. A directory that does not let this process
			// create files answers the same, but there is no lock file
			// there: that is a write refused.
			refused = err
			if _, serr := os.Stat(lock); errors.Is(serr, fs.ErrNotExist) {
				refused = writeFailed(err)
			}
		default:
			return nil, localIO(writeFailed(err), "taking the credentials lock")
		}
		if time.Now().After(deadline) {
			if refused != nil {
				return nil, localIO(refused, "taking the credentials lock")
			}
			return nil, &output.Error{
				Code: output.CodeLocalIO,
				Message: fmt.Sprintf("timed out after %s waiting for the credentials lock at %s. If no other meshy process is running, delete that file.",
					lockTimeout, lock),
				Retryable: true,
				Recovery:  &output.Recovery{Action: "retry"},
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(lockPoll):
		}
	}
}

// withLock runs fn while holding the lock keyed to file.
func withLock[T any](ctx context.Context, file string, fn func() (T, error)) (T, error) {
	release, err := lockFile(ctx, file)
	if err != nil {
		var zero T
		return zero, err
	}
	defer release()
	// A command canceled while it waited, or before it started, changes
	// nothing.
	if err := ctx.Err(); err != nil {
		var zero T
		return zero, err
	}
	return fn()
}

func localIO(err error, doing string) *output.Error {
	return &output.Error{Code: output.CodeLocalIO, Message: fmt.Sprintf("%s: %v", doing, err), Err: err}
}
