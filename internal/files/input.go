package files

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/meshy-dev/meshy-cli/internal/catalog"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

// MaxInlineBytes bounds a local file the CLI reads to send inline. It is
// not an API limit: the API's own limits, in each media flag's description,
// are all at or below it (the largest, a video for video-to-motion, is
// 200,000,000 bytes), and the API enforces them. It only keeps the CLI from
// reading a file far larger than any request the API takes.
const MaxInlineBytes = 200 << 20

var urlScheme = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*://`)

// InlineMedia rewrites the media fields of a create's body: a value that is
// a local file path becomes a data URI of the file. An http(s) URL or a
// data: URI is sent as typed, and so is anything that is not a string; the
// API checks formats and sizes. With dryRun the file is checked but not
// read, and its data URI is shown as a placeholder naming the file.
func InlineMedia(c *catalog.Command, body map[string]any, dryRun bool) error {
	for _, m := range c.Media {
		v, ok := body[m.Field]
		if !ok {
			continue
		}
		label := m.Field
		if p := c.Param(m.Field); p != nil {
			label = "--" + p.Name
		}
		switch v := v.(type) {
		case string:
			s, err := inline(v, m.Kind, label, dryRun)
			if err != nil {
				return err
			}
			body[m.Field] = s
		case []any:
			for i, item := range v {
				s, ok := item.(string)
				if !ok {
					continue
				}
				s, err := inline(s, m.Kind, fmt.Sprintf("%s (item %d)", label, i+1), dryRun)
				if err != nil {
					return err
				}
				v[i] = s
			}
		}
	}
	return nil
}

// inline is one media value as the API takes it.
func inline(value, kind, label string, dryRun bool) (string, error) {
	lower := strings.ToLower(value)
	switch {
	case value == "", strings.HasPrefix(lower, "data:"), strings.HasPrefix(lower, "http://"), strings.HasPrefix(lower, "https://"):
		return value, nil
	case urlScheme.MatchString(value):
		scheme, _, _ := strings.Cut(value, ":")
		return "", output.Errorf(output.CodeUsage, "%s: a %s: URL cannot be sent; give an http(s) URL, a data: URI or a local file path", label, scheme)
	}

	fi, err := os.Stat(value)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", output.Errorf(output.CodeUsage, "%s: no file %s (give a local file path, an http(s) URL or a data: URI)", label, value)
	case err != nil:
		return "", pathError("read", value, err)
	case !fi.Mode().IsRegular():
		return "", output.Errorf(output.CodeUsage, "%s: %s is not a regular file", label, value)
	case fi.Size() > MaxInlineBytes:
		return "", output.Errorf(output.CodeUsage, "%s: %s is %d bytes, more than the CLI sends inline (%d); give a public http(s) URL to it instead", label, value, fi.Size(), MaxInlineBytes)
	}
	content, err := readFile(value, dryRun)
	if err != nil {
		return "", pathError("read", value, err)
	}
	mime, err := mediaType(kind, value, content[:min(len(content), 512)])
	if err != nil {
		return "", output.Errorf(output.CodeUsage, "%s: %v", label, err)
	}
	if dryRun {
		abs, _ := filepath.Abs(value)
		return fmt.Sprintf("data:%s;base64,<%d bytes of %s>", mime, fi.Size(), abs), nil
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(content), nil
}

// readFile reads a file, or only its first 512 bytes (enough to tell its
// type) when head is set.
func readFile(path string, head bool) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if !head {
		return io.ReadAll(f)
	}
	b := make([]byte, 512)
	n, err := io.ReadFull(f, b)
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		err = nil
	}
	return b[:n], err
}

// modelTypes are the media types of model files the CLI names by their
// extension. A GLB is known by its content.
var modelTypes = map[string]string{
	"gltf": "model/gltf+json",
	"obj":  "model/obj",
	"stl":  "model/stl",
	"3mf":  "model/3mf",
	"usdz": "model/vnd.usdz+zip",
}

// videoTypes are the media types of video files the CLI names by their
// extension when their content does not say: a QuickTime file, mostly.
var videoTypes = map[string]string{
	"mp4": "video/mp4",
	"mov": "video/quicktime",
	"avi": "video/x-msvideo",
}

// mediaType is the type a data URI of the file declares. An image is known
// by its content, and one the CLI cannot recognize is refused, since it
// could only be sent with a type that is not an image. Any model or video
// file is sent; the API says which formats it takes inline, and takes a
// video it is not told the type of as application/octet-stream.
func mediaType(kind, path string, head []byte) (string, error) {
	if kind == catalog.MediaVideo {
		if t := http.DetectContentType(head); strings.HasPrefix(t, "video/") {
			return t, nil
		}
		if t, ok := videoTypes[extOf(path)]; ok {
			return t, nil
		}
		return "application/octet-stream", nil
	}
	if kind == catalog.MediaImage {
		t := http.DetectContentType(head)
		if !strings.HasPrefix(t, "image/") {
			return "", fmt.Errorf("%s is not an image the CLI recognizes (its content reads as %s)", path, t)
		}
		return t, nil
	}
	if len(head) >= 4 && string(head[:4]) == "glTF" {
		return "model/gltf-binary", nil
	}
	if t, ok := modelTypes[extOf(path)]; ok {
		return t, nil
	}
	return "application/octet-stream", nil
}
