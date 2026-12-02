package files

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// createTemp creates an empty temporary file beside target, so publishing it
// is a rename or a link within one file system. Its mode is 0644 less the
// umask: a model has to be readable by the slicer or engine that opens it,
// only its owner may change it (the sidecar decides what a later download
// may replace), and a user who keeps files private has a umask that says
// so.
func createTemp(target string) (*os.File, error) { return createTempMode(target, 0o644) }

// createTempMode is createTemp for a file created with mode perm, less the
// umask.
func createTempMode(target string, perm fs.FileMode) (*os.File, error) {
	dir := filepath.Dir(target)
	for range 100 {
		var b [6]byte
		_, _ = rand.Read(b[:])
		name := filepath.Join(dir, "."+filepath.Base(target)+"."+hex.EncodeToString(b[:])+".tmp")
		f, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, perm)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return nil, pathError("create a file in", dir, err)
		}
		return f, nil
	}
	return nil, output.Errorf(output.CodeLocalIO, "cannot create a temporary file in %s", dir)
}

// errExists is the error of a publish that found the target taken.
var errExists = errors.New("the file exists")

// link makes a hard link; tests make it fail as a volume without hard links
// does.
var link = os.Link

// publish moves the finished temporary file tmp to target and removes tmp,
// whether or not it succeeds.
//
// Without replace, target must not exist when the file lands: tmp is hard
// linked to it, which fails if anything got there first (checking and then
// renaming would replace a file that appeared in between). A volume without
// hard links (FAT and exFAT drives) gets the target created exclusively and
// tmp copied into it: it still replaces nothing, but the file is visible
// while it is copied, and inPlace says so. With replace, tmp is renamed
// over target, which must be a regular file if it exists.
func publish(tmp, target string, replace bool) (inPlace bool, err error) {
	defer os.Remove(tmp)
	if replace {
		if fi, err := os.Lstat(target); err == nil && !fi.Mode().IsRegular() {
			return false, &output.Error{
				Code:     output.CodeLocalIO,
				Message:  "refusing to replace " + target + ": it is not a regular file",
				Recovery: &output.Recovery{Action: "choose_path"},
			}
		}
		if err := os.Rename(tmp, target); err != nil {
			return false, pathError("write", target, err)
		}
		return false, nil
	}
	err = link(tmp, target)
	switch {
	case err == nil:
		return false, nil
	case errors.Is(err, fs.ErrExist):
		return false, refuseExisting(target)
	}
	// The copy keeps tmp's mode: a saved JSON body is its owner's alone.
	perm := fs.FileMode(0o644)
	if fi, err := os.Lstat(tmp); err == nil {
		perm = fi.Mode().Perm()
	}
	dst, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if errors.Is(err, fs.ErrExist) {
		return false, refuseExisting(target)
	}
	if err != nil {
		return false, pathError("write", target, err)
	}
	src, err := os.Open(tmp)
	if err == nil {
		_, err = io.Copy(dst, src)
		src.Close()
	}
	if cerr := dst.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(target)
		return false, pathError("write", target, err)
	}
	return true, nil
}

func refuseExisting(target string) *output.Error {
	return &output.Error{
		Code:     output.CodeLocalIO,
		Message:  "refusing to overwrite " + target + ", which no earlier download of this task saved under that name; delete it, choose another output path, or spell the path as the earlier download did",
		Recovery: &output.Recovery{Action: "choose_path"},
		Err:      errExists,
	}
}

// writeFile publishes b at target, as publish does.
func writeFile(target string, b []byte, replace bool) (inPlace bool, err error) {
	return writeFileMode(target, b, 0o644, replace)
}

// writeFileMode is writeFile for a file created with mode perm, less the
// umask.
func writeFileMode(target string, b []byte, perm fs.FileMode, replace bool) (inPlace bool, err error) {
	f, err := createTempMode(target, perm)
	if err != nil {
		return false, err
	}
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(f.Name())
		return false, pathError("write", target, err)
	}
	return publish(f.Name(), target, replace)
}
