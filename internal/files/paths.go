// Package files moves files between the local disk and the API: local
// files sent inline as data URIs (input.go), and a task's files saved to
// disk (download.go).
package files

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/meshy-dev/meshy-cli/internal/js"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

// realPath is the real path of p: the deepest part that exists, with every
// symbolic link in it resolved, and the rest appended as written. On Windows
// the existing part also takes the case it has on disk.
func realPath(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	var missing []string
	cur := abs
	for {
		real, err := filepath.EvalSymlinks(cur)
		if err == nil {
			return filepath.Join(append([]string{real}, missing...)...), nil
		}
		if !errors.Is(err, fs.ErrNotExist) && !isNotDir(err) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs, nil
		}
		missing = append([]string{filepath.Base(cur)}, missing...)
		cur = parent
	}
}

// isNotDir reports an error from a path whose parent is a file.
func isNotDir(err error) bool { return errors.Is(err, syscall.ENOTDIR) }

// inside reports whether path is root or below it, with root spelled the
// same way in both. Both are absolute and clean; paths on different volumes
// are never inside one another. filepath.Rel ignores case on Windows, where
// a case-sensitive directory can hold both ws and WS, so the spelling is
// checked too; below asks the file system about any other spelling. A UNC
// share root (\\host\share) is given its trailing separator first, which
// joining "." to it would add.
func inside(root, path string) bool {
	root, path = withRootSeparator(root), withRootSeparator(path)
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return filepath.Join(root, rel) == filepath.Clean(path)
}

// withRootSeparator spells a path that is only a UNC share root
// (\\host\share) with its trailing separator. Go 1.27's filepath.Rel never
// returns when one of two spellings of a share root has the separator and
// the other does not (golang/go#79784, fixed in Go 1.28).
func withRootSeparator(p string) string {
	if v := filepath.VolumeName(p); len(v) > 2 && v == p {
		return p + string(filepath.Separator)
	}
	return p
}

// within checks that target, a file or directory the CLI is about to write,
// is inside root once every symbolic link is resolved, and is not itself a
// symbolic link (writing through one could land the bytes anywhere). It
// returns the target's real path. label names the target in the error.
func within(target, root, label string) (string, error) {
	if fi, err := os.Lstat(target); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
		return "", output.Errorf(output.CodeLocalIO, "%s %s is a symbolic link; refusing to write through it", label, target)
	}
	realRoot, err := realPath(root)
	if err != nil {
		return "", output.Errorf(output.CodeLocalIO, "cannot resolve %s: %v", root, err)
	}
	real, err := realPath(target)
	if err != nil {
		return "", output.Errorf(output.CodeLocalIO, "cannot resolve %s: %v", target, err)
	}
	if !inside(realRoot, real) && !below(realRoot, real) {
		return "", output.Errorf(output.CodeLocalIO, "%s %s is outside %s", label, target, realRoot)
	}
	return real, nil
}

// below reports whether an existing ancestor of path is the directory root
// is. On a case-insensitive volume two spellings of one directory differ as
// strings, so this asks the file system.
func below(root, path string) bool {
	rootInfo, err := os.Stat(root)
	if err != nil {
		return false
	}
	for cur := path; ; {
		if fi, err := os.Stat(cur); err == nil && os.SameFile(fi, rootInfo) {
			return true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return false
		}
		cur = parent
	}
}

// sameDir reports whether two directory paths name one directory, however
// each is spelled (case, Unicode form, a symbolic link on the way).
func sameDir(a, b string) bool {
	if a == b {
		return true
	}
	ai, err := os.Stat(a)
	if err != nil {
		return false
	}
	bi, err := os.Stat(b)
	return err == nil && os.SameFile(ai, bi)
}

var fileExt = regexp.MustCompile(`\.[A-Za-z0-9]{2,6}$`)

// LooksLikeFile reports whether an output path names a file rather than a
// directory: it ends in an extension of 2 to 6 letters or digits, and not
// in a path separator.
func LooksLikeFile(p string) bool {
	if strings.HasSuffix(p, "/") || strings.HasSuffix(p, string(filepath.Separator)) {
		return false
	}
	return fileExt.MatchString(p)
}

var (
	unsafeChars     = regexp.MustCompile(`[^A-Za-z0-9._-]+`)
	windowsReserved = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[1-9]|lpt[1-9])(\..*)?$`)
)

// safeName turns s into one file name every platform accepts: ASCII
// letters, digits, '.', '_' and '-', no leading or trailing dots, no
// Windows device name. It returns fallback when nothing is left.
func safeName(s, fallback string) string {
	s = unsafeChars.ReplaceAllString(s, "_")
	s = strings.Trim(s, ".")
	if s == "" {
		s = fallback
	}
	if windowsReserved.MatchString(s) {
		s = "_" + s
	}
	if len(s) > 120 {
		s = s[:120]
	}
	return s
}

// extOf is the lowercase extension of a file name without the dot, or ""
// when it has none of 1 to 8 letters or digits. The extension is Node's
// path.extname, as in 0.8.8: a name that is only a dot and an extension
// (.png) has none.
func extOf(name string) string {
	e := strings.ToLower(strings.TrimPrefix(js.Extname(name), "."))
	for _, r := range e {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return ""
		}
	}
	if len(e) > 8 {
		return ""
	}
	return e
}

func stripExt(p string) string { return strings.TrimSuffix(p, js.Extname(p)) }

// namesAFormat refuses a file path whose name is only a dot and an
// extension (out/.glb): it has no extension as Node's path.extname reads
// it, so it names no format. A model or an image of known format could not
// match it, and an image of unknown format would be saved as .png.png.
// Download and Preflight both ask, so a create is refused before it is sent.
func namesAFormat(outputPath string) error {
	if extOf(outputPath) != "" {
		return nil
	}
	name := filepath.Base(outputPath)
	return output.Errorf(output.CodeUsage, "-o %s: the file name %s is only an extension; give a name such as model%s, or a directory", outputPath, name, name)
}

var (
	plainWord        = regexp.MustCompile(`^[A-Za-z0-9_./:@%+=,-]+$`)
	plainWindowsWord = regexp.MustCompile(`^[A-Za-z0-9_./:\\-]+$`)
)

// powerShellQuotes doubles each character PowerShell takes for a single
// quote, the typographic ones included, so it stays literal inside a
// single-quoted string.
var powerShellQuotes = strings.NewReplacer("'", "''", "\u2018", "\u2018\u2018", "\u2019", "\u2019\u2019", "\u201a", "\u201a\u201a", "\u201b", "\u201b\u201b")

// ShellWord quotes s for a command line the user can paste: as is when it
// holds only characters the shell leaves alone, otherwise in single quotes,
// which take everything literally. On Windows the shell is PowerShell, where
// a quote inside single quotes is doubled; elsewhere it is a POSIX shell.
func ShellWord(s string) string {
	if filepath.Separator == '\\' {
		if s != "" && plainWindowsWord.MatchString(s) {
			return s
		}
		return "'" + powerShellQuotes.Replace(s) + "'"
	}
	if s != "" && plainWord.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func pathError(action, path string, err error) *output.Error {
	return &output.Error{Code: output.CodeLocalIO, Message: fmt.Sprintf("cannot %s %s: %v", action, path, err), Err: err}
}
