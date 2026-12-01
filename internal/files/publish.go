package files

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// createTemp creates an empty temporary file beside target, so publishing it
// is a rename or a link within one file system.
func createTemp(target string) (*os.File, error) {
	f, err := os.CreateTemp(filepath.Dir(target), "."+filepath.Base(target)+".*.tmp")
	if err != nil {
		return nil, pathError("create a file in", filepath.Dir(target), err)
	}
	// A saved model is not a secret, and slicers and engines running as
	// another user must be able to read it.
	if err := f.Chmod(0o644); err != nil {
		f.Close()
		os.Remove(f.Name())
		return nil, pathError("create a file in", filepath.Dir(target), err)
	}
	return f, nil
}

// errExists is the error of a publish that found the target taken.
var errExists = errors.New("the file exists")

// publish moves the finished temporary file tmp to target and removes tmp,
// whether or not it succeeds.
//
// Without replace, target must not exist when the file lands: tmp is hard
// linked to it, which fails if anything got there first (checking and then
// renaming would replace a file that appeared in between). Where the file
// system has no hard links, target is created exclusively and tmp copied
// into it. With replace, tmp is renamed over target, which must be a
// regular file if it exists.
func publish(tmp, target string, replace bool) error {
	defer os.Remove(tmp)
	if replace {
		if fi, err := os.Lstat(target); err == nil && !fi.Mode().IsRegular() {
			return output.Errorf(output.CodeLocalIO, "refusing to replace %s: it is not a regular file", target)
		}
		if err := os.Rename(tmp, target); err != nil {
			return pathError("write", target, err)
		}
		return nil
	}
	err := os.Link(tmp, target)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, fs.ErrExist):
		return refuseExisting(target)
	}
	// No hard links here: create the target exclusively and copy.
	dst, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return refuseExisting(target)
	}
	if err != nil {
		return pathError("write", target, err)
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
		return pathError("write", target, err)
	}
	return nil
}

func refuseExisting(target string) *output.Error {
	return &output.Error{
		Code:     output.CodeLocalIO,
		Message:  "refusing to overwrite " + target + ", which an earlier download of this task did not write; delete it or choose another output path",
		Recovery: &output.Recovery{Action: "choose_path"},
		Err:      errExists,
	}
}

// writeFile publishes b at target, as publish does.
func writeFile(target string, b []byte, replace bool) error {
	f, err := createTemp(target)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(f.Name())
		return pathError("write", target, err)
	}
	return publish(f.Name(), target, replace)
}
