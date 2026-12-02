package files

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"syscall"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// The local commands (mesh prepare-print) read and write files on disk
// without a task or a sidecar. These wrappers give them the same
// containment checks and no-overwrite publication the downloads use, with
// errors that do not talk about downloads.

// Abs makes p absolute the way Node's path.resolve(p) did in 0.8.8: against
// the working directory as getcwd(3) spells it. filepath.Abs starts from
// os.Getwd, which prefers $PWD, so in a directory entered through a
// symbolic link it would read ../m.obj as the link's parent, not the
// parent the kernel (and every other tool) opens.
func Abs(p string) (string, error) {
	if filepath.IsAbs(p) || runtime.GOOS == "windows" {
		// On Windows GetFullPathName resolves \m.obj and C:m.obj against
		// the right drive, as Node does.
		return filepath.Abs(p)
	}
	wd, err := Getwd()
	if err != nil {
		return "", err
	}
	return filepath.Join(wd, p), nil
}

// Getwd is the working directory as getcwd(3) spells it, which is what
// Node's process.cwd() returns. os.Getwd prefers $PWD when it names the same
// directory, so after cd /tmp on macOS it would say /tmp where Node says
// /private/tmp.
func Getwd() (string, error) {
	if syscall.ImplementsGetwd {
		if wd, err := syscall.Getwd(); err == nil {
			return wd, nil
		}
	}
	return os.Getwd()
}

// Within resolves target and root as Abs does and checks that target is
// inside root once every symbolic link is resolved, returning its real
// path. A symbolic link at target itself is refused unless followLink is
// set: a command may read through a link, but writing through one could
// land the bytes anywhere. label names the target in the error.
func Within(target, root, label string, followLink bool) (string, error) {
	abs, err := Abs(target)
	if err != nil {
		return "", pathError("resolve", target, err)
	}
	rootAbs, err := Abs(root)
	if err != nil {
		return "", pathError("resolve", root, err)
	}
	realRoot, err := realPath(rootAbs)
	if err != nil {
		return "", output.Errorf(output.CodeLocalIO, "cannot resolve %s: %v", root, err)
	}
	if !followLink {
		if fi, err := os.Lstat(abs); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
			return "", output.Errorf(output.CodeLocalIO, "%s %s is a symbolic link; refusing to write through it", label, target)
		}
	}
	real, err := realPath(abs)
	if err != nil {
		return "", output.Errorf(output.CodeLocalIO, "cannot resolve %s: %v", target, err)
	}
	if !Contains(realRoot, real) {
		return "", output.Errorf(output.CodeLocalIO, "%s %s resolves outside %s", label, target, realRoot)
	}
	return real, nil
}

// RealPath is the real path of p: the deepest part that exists, with every
// symbolic link in it resolved, and the rest appended as written.
func RealPath(p string) (string, error) { return realPath(p) }

// Contains reports whether path is root or below it. Both are real paths;
// on a case-insensitive volume an existing ancestor of path that is the
// directory root is counts too, however it is spelled.
func Contains(root, path string) bool { return inside(root, path) || below(root, path) }

// SameDir reports whether two directory paths name one directory, however
// each is spelled.
func SameDir(a, b string) bool { return sameDir(a, b) }

// CreateTemp creates an empty temporary file beside target, to be published
// with PublishNew or renamed over target.
func CreateTemp(target string) (*os.File, error) { return createTemp(target) }

// ErrExists is the error of PublishNew when target already exists.
var ErrExists = errExists

// PublishNew moves the finished, closed temporary file tmp to target, which
// must not exist when the file lands, and removes tmp whether or not it
// succeeds. A target that is taken is ErrExists, for the caller to word.
func PublishNew(tmp, target string) error {
	_, err := publish(tmp, target, false)
	if errors.Is(err, errExists) {
		return ErrExists
	}
	return err
}
