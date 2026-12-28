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

// inlineLimit is the most the API takes of a file sent inline.
type inlineLimit struct {
	bytes int64
	// text is the limit as the API reference writes it.
	text string
	// instead is what to do with a larger file.
	instead string
}

// inlineLimits are the API's limits by what the file holds, counted on the
// file itself, not on its longer base64 text. Every media flag of a kind has
// the same one (TestInlineLimitsAreTheReferences). The reference gives an
// image's and a video's in bytes too; it does not say whether a model's
// 100 MB is 100,000,000 bytes or 100 MiB, so a file between the two is left
// to the API. An image and a video have the same limit by URL.
var inlineLimits = map[string]inlineLimit{
	catalog.MediaImage: {20_000_000, "20 MB", "the limit is the same for a URL, so make the image smaller"},
	catalog.MediaModel: {100 << 20, "100 MB", "give a public http(s) URL instead, which can be of a file of up to 400 MB"},
	catalog.MediaVideo: {200_000_000, "200 MB", "the limit is the same for a URL, so make the video shorter or smaller"},
}

var urlScheme = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*://`)

// mediaOverride identifies a media field of an operation that the v2 API
// explicitly ignores when another field takes precedence.
type mediaOverride struct {
	operationID string
	field       string
}

// shadowedMedia lists only the media fields with an explicit server-side
// precedence contract where a non-blank overriding field causes the API to
// ignore the media input:
//   - createImageToImageTask: input_task_id overrides reference_image_urls
//   - createImageTo3DTask: input_task_id overrides image_url
//   - createMultiImageTo3DTask: input_task_id overrides image_urls
//
// Texture inputs (texture_image_url, texture_image_urls) are not shadowed by
// input_task_id and remain active.
var shadowedMedia = map[mediaOverride]string{
	{"createImageToImageTask", "reference_image_urls"}: "input_task_id",
	{"createImageTo3DTask", "image_url"}:               "input_task_id",
	{"createMultiImageTo3DTask", "image_urls"}:         "input_task_id",
}

// isShadowed reports whether field on c is explicitly overridden by a
// non-blank higher-precedence string field in body. An explicit empty list
// (e.g. []) is kept so the API's minItems validation still applies.
func isShadowed(c *catalog.Command, field string, body map[string]any, val any) bool {
	if c == nil || c.OperationID == "" {
		return false
	}
	winner, ok := shadowedMedia[mediaOverride{c.OperationID, field}]
	if !ok {
		return false
	}
	s, ok := body[winner].(string)
	if !ok || strings.TrimSpace(s) == "" {
		return false
	}
	switch v := val.(type) {
	case string:
		return v != ""
	case []any:
		return len(v) > 0
	}
	return false
}

// InlineMedia rewrites the media fields of a create's body: a value that is
// a local file path becomes a data URI of the file. An http(s) URL or a
// data: URI is sent as typed, and so is anything that is not a string; the
// API checks their formats and sizes. A file over the API's limit for its
// kind is refused before it is read. When a higher-precedence field in body
// explicitly overrides a media field per the v2 contract, that shadowed
// field is omitted without reading or checking local files. With dryRun the
// file is checked but not read, and its data URI is shown as a placeholder
// naming the file.
func InlineMedia(c *catalog.Command, body map[string]any, dryRun bool) error {
	for _, m := range c.Media {
		v, ok := body[m.Field]
		if !ok {
			continue
		}
		if isShadowed(c, m.Field, body, v) {
			delete(body, m.Field)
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

	limit, limited := inlineLimits[kind]
	fi, err := os.Stat(value)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", output.Errorf(output.CodeUsage, "%s: no file %s (give a local file path, an http(s) URL or a data: URI)", label, value)
	case err != nil:
		return "", pathError("read", value, err)
	case !fi.Mode().IsRegular():
		return "", output.Errorf(output.CodeUsage, "%s: %s is not a regular file", label, value)
	case limited && fi.Size() > limit.bytes:
		return "", output.Errorf(output.CodeUsage, "%s: %s is %d bytes, over the API's limit of %s for an inline %s; %s",
			label, value, fi.Size(), limit.text, kind, limit.instead)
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
