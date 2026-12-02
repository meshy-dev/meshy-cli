package files

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// The local commands (mesh prepare-print) read and write files on disk
// without a task or a sidecar. These wrappers give them the same
// containment checks and no-overwrite publication the downloads use, with
// errors that do not talk about downloads.

// Within resolves target against the working directory and checks that it
// is inside root (also resolved against the working directory) once every
// symbolic link is resolved, returning its real path. A symbolic link at
// target itself is refused unless followLink is set: a command may read
// through a link, but writing through one could land the bytes anywhere.
// label names the target in the error.
func Within(target, root, label string, followLink bool) (string, error) {
	abs, err := filepath.Abs(target)
	if err != nil {
		return "", pathError("resolve", target, err)
	}
	realRoot, err := realPath(root)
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
