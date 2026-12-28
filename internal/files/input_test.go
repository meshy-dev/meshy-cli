package files

import (
	"bytes"
	"encoding/base64"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/catalog"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

func pngBytes(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// write puts a file in a directory whose name has a space and CJK
// characters, as Windows user folders often do.
func write(t *testing.T, name string, b []byte) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "照片 文件")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

var mediaCommand = &catalog.Command{
	Path: []string{"widgets", "create"},
	Params: []catalog.Param{
		{Name: "image-url", Field: "image_url", In: catalog.InBody},
		{Name: "image-urls", Field: "image_urls", In: catalog.InBody},
		{Name: "model-url", Field: "model_url", In: catalog.InBody},
		{Name: "video-url", Field: "video_url", In: catalog.InBody},
	},
	Media: []catalog.Media{{Field: "image_url", Kind: catalog.MediaImage}, {Field: "image_urls", Kind: catalog.MediaImage}, {Field: "model_url", Kind: catalog.MediaModel}, {Field: "video_url", Kind: catalog.MediaVideo}},
}

func TestInlineMedia(t *testing.T) {
	photo := pngBytes(t)
	photoPath := write(t, "photo 1.png", photo)
	glb := append([]byte("glTF"), 2, 0, 0, 0)
	glbPath := write(t, "car.glb", glb)
	objPath := write(t, "car.obj", []byte("v 0 0 0\n"))
	// An MP4 starts with an ftyp box naming an mp4 brand; a QuickTime file's
	// names qt, which its content alone does not tell as a video.
	mp4 := []byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom")
	mp4Path := write(t, "clip", mp4)
	mov := []byte("\x00\x00\x00\x14ftypqt  \x00\x00\x00\x00qt  ")
	movPath := write(t, "clip.mov", mov)
	mkvPath := write(t, "clip.mkv", []byte("some video"))

	cases := map[string]struct {
		body map[string]any
		want map[string]any
	}{
		"a local image": {map[string]any{"image_url": photoPath},
			map[string]any{"image_url": "data:image/png;base64," + base64.StdEncoding.EncodeToString(photo)}},
		"each local item of a list": {map[string]any{"image_urls": []any{"https://h.test/a.png", photoPath}},
			map[string]any{"image_urls": []any{"https://h.test/a.png", "data:image/png;base64," + base64.StdEncoding.EncodeToString(photo)}}},
		"a GLB known by its content": {map[string]any{"model_url": glbPath},
			map[string]any{"model_url": "data:model/gltf-binary;base64," + base64.StdEncoding.EncodeToString(glb)}},
		"another model by its extension; the API decides": {map[string]any{"model_url": objPath},
			map[string]any{"model_url": "data:model/obj;base64," + base64.StdEncoding.EncodeToString([]byte("v 0 0 0\n"))}},
		"an MP4 known by its content": {map[string]any{"video_url": mp4Path},
			map[string]any{"video_url": "data:video/mp4;base64," + base64.StdEncoding.EncodeToString(mp4)}},
		"a QuickTime file by its extension": {map[string]any{"video_url": movPath},
			map[string]any{"video_url": "data:video/quicktime;base64," + base64.StdEncoding.EncodeToString(mov)}},
		"a video the CLI cannot name, as the API takes one": {map[string]any{"video_url": mkvPath},
			map[string]any{"video_url": "data:application/octet-stream;base64," + base64.StdEncoding.EncodeToString([]byte("some video"))}},
		"URLs and data URIs as typed": {map[string]any{"image_url": "HTTPS://h.test/a.png?x=1", "model_url": "data:model/gltf-binary;base64,Z2xURg=="},
			map[string]any{"image_url": "HTTPS://h.test/a.png?x=1", "model_url": "data:model/gltf-binary;base64,Z2xURg=="}},
		"a value that is not a string": {map[string]any{"image_url": 7.0},
			map[string]any{"image_url": 7.0}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if err := InlineMedia(mediaCommand, c.body, false); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(c.body, c.want) {
				t.Errorf("body = %.200v\nwant %.200v", c.body, c.want)
			}
		})
	}
}

func TestInlineMediaDryRunNamesTheFile(t *testing.T) {
	p := write(t, "photo.png", pngBytes(t))
	body := map[string]any{"image_url": p}
	if err := InlineMedia(mediaCommand, body, true); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(p)
	want := "data:image/png;base64,<" + strconv.FormatInt(fi.Size(), 10) + " bytes of " + p + ">"
	if body["image_url"] != want {
		t.Errorf("dry run = %q, want %q", body["image_url"], want)
	}
}

// A local file of the API's limit for its kind is sent, and one byte more is
// a usage error that names the limit and what to do instead, in a dry run
// too.
func TestInlineMediaHoldsTheAPILimits(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]struct {
		field, file, mime string
		head              []byte
		max               int64
		want              []string
	}{
		"an image": {"image_url", "photo.png", "image/png", pngBytes(t), 20_000_000,
			[]string{"--image-url: ", "20000001 bytes", "limit of 20 MB for an inline image", "the limit is the same for a URL"}},
		"a model": {"model_url", "car.glb", "model/gltf-binary", []byte("glTF\x02\x00\x00\x00"), 104_857_600,
			[]string{"--model-url: ", "104857601 bytes", "limit of 100 MB for an inline model", "give a public http(s) URL instead", "400 MB"}},
		"a video": {"video_url", "long.mp4", "video/mp4", []byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom"), 200_000_000,
			[]string{"--video-url: ", "200000001 bytes", "limit of 200 MB for an inline video", "the limit is the same for a URL"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			p := filepath.Join(dir, c.file)
			if err := os.WriteFile(p, c.head, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(p, c.max); err != nil {
				t.Fatal(err)
			}
			body := map[string]any{c.field: p}
			if err := InlineMedia(mediaCommand, body, true); err != nil {
				t.Fatal(err)
			}
			if want := "data:" + c.mime + ";base64,<" + strconv.FormatInt(c.max, 10) + " bytes of " + p + ">"; body[c.field] != want {
				t.Errorf("%s = %q, want %q", c.field, body[c.field], want)
			}
			if err := os.Truncate(p, c.max+1); err != nil {
				t.Fatal(err)
			}
			for _, dryRun := range []bool{true, false} {
				err := InlineMedia(mediaCommand, map[string]any{c.field: p}, dryRun)
				e, ok := errors.AsType[*output.Error](err)
				if !ok || e.Code != output.CodeUsage {
					t.Fatalf("one byte over: %v, want a usage error", err)
				}
				for _, want := range c.want {
					if !strings.Contains(e.Message, want) {
						t.Errorf("message %q lacks %q", e.Message, want)
					}
				}
			}
		})
	}
}

// The limits are the ones the API reference gives each media flag, so a spec
// refresh that moves one fails here.
func TestInlineLimitsAreTheReferences(t *testing.T) {
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	says := map[string]*regexp.Regexp{
		catalog.MediaImage: regexp.MustCompile(`(?:up to|at most) 20 MB\b`),
		catalog.MediaModel: regexp.MustCompile("up to 400 MB from a URL(?:, downloaded within 120 seconds,)? or 100 MB as a `data:` URI"),
		catalog.MediaVideo: regexp.MustCompile(`at most 200 MB \(200,000,000 bytes\) either way`),
	}
	sameAs := regexp.MustCompile("in the same formats and sizes as `([a-z_]+)`")
	n := 0
	for _, c := range cat.Commands {
		for _, m := range c.Media {
			n++
			text := c.Param(m.Field).Description
			if ref := sameAs.FindStringSubmatch(text); ref != nil {
				text = c.Param(ref[1]).Description
			}
			if re := says[m.Kind]; re == nil || !re.MatchString(text) {
				t.Errorf("%s --%s (%s): the reference does not give the limit in inlineLimits: %s", c.Name(), c.Param(m.Field).Name, m.Kind, text)
			}
		}
	}
	if n == 0 {
		t.Error("no media flags")
	}
}

func TestInlineMediaRefuses(t *testing.T) {
	dir := t.TempDir()
	text := write(t, "notes.png", []byte("not an image at all"))
	cases := map[string]struct {
		body map[string]any
		want string
	}{
		"a path with no file":                    {map[string]any{"image_url": filepath.Join(dir, "missing.png")}, "--image-url: no file"},
		"a Windows path that does not exist":     {map[string]any{"image_url": `C:\Users\me\照片 1.png`}, `--image-url: no file C:\Users\me\照片 1.png`},
		"a URL scheme the API does not fetch":    {map[string]any{"image_url": "ftp://h.test/a.png"}, "a ftp: URL cannot be sent"},
		"a directory":                            {map[string]any{"model_url": dir}, "is not a regular file"},
		"an image field given something else":    {map[string]any{"image_url": text}, "is not an image the CLI recognizes"},
		"the item of a list, named by its place": {map[string]any{"image_urls": []any{"https://h.test/a.png", text}}, "--image-urls (item 2):"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			err := InlineMedia(mediaCommand, c.body, false)
			e, ok := errors.AsType[*output.Error](err)
			if !ok || e.Code != output.CodeUsage || !strings.Contains(e.Message, c.want) {
				t.Fatalf("error = %v, want a usage error containing %q", err, c.want)
			}
		})
	}
}

// A media field that the v2 API explicitly ignores when input_task_id is set
// is omitted without reading, uploading or size-checking local files; active
// media fields (missing/blank input_task_id, or non-shadowed fields such as
// texture_image_url) still enforce the 20 MB image limit, and an explicit
// empty list [] is preserved for server validation.
func TestInlineMediaPrecedenceShadowedAndActive(t *testing.T) {
	dir := t.TempDir()
	over := filepath.Join(dir, "huge.png")
	if err := os.WriteFile(over, pngBytes(t), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(over, 20_000_001); err != nil {
		t.Fatal(err)
	}

	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	cmdOf := func(path ...string) *catalog.Command {
		t.Helper()
		c := cat.Find(path)
		if c == nil {
			t.Fatalf("catalog lacks %v", path)
		}
		return c
	}

	// Shadowed group: non-blank input_task_id overrides the primary image input.
	for name, tc := range map[string]struct {
		cmd   *catalog.Command
		field string
		val   any
	}{
		"image-to-image reference_image_urls": {cmdOf("image-to-image", "create"), "reference_image_urls", []any{over}},
		"image-to-3d image_url":               {cmdOf("image-to-3d", "create"), "image_url", over},
		"multi-image-to-3d image_urls":        {cmdOf("multi-image-to-3d", "create"), "image_urls", []any{over}},
	} {
		for _, dryRun := range []bool{true, false} {
			t.Run("shadowed/"+name, func(t *testing.T) {
				body := map[string]any{"input_task_id": "0193a1b2-0000-7000-8000-0000000000aa", tc.field: tc.val}
				if err := InlineMedia(tc.cmd, body, dryRun); err != nil {
					t.Fatalf("dryRun=%v: shadowed oversized image rejected: %v", dryRun, err)
				}
				if _, kept := body[tc.field]; kept {
					t.Errorf("dryRun=%v: shadowed field %s was not omitted: %v", dryRun, tc.field, body)
				}
			})
		}
	}

	// Active group: limit still enforced when input_task_id is absent/blank,
	// or on non-shadowed texture_image_url; explicit empty [] is kept intact.
	for name, tc := range map[string]struct {
		cmd  *catalog.Command
		body map[string]any
	}{
		"image-to-image without input_task_id":             {cmdOf("image-to-image", "create"), map[string]any{"reference_image_urls": []any{over}}},
		"image-to-image with blank input_task_id":          {cmdOf("image-to-image", "create"), map[string]any{"input_task_id": "   ", "reference_image_urls": []any{over}}},
		"image-to-3d without input_task_id":                {cmdOf("image-to-3d", "create"), map[string]any{"image_url": over}},
		"image-to-3d non-shadowed texture_image_url":       {cmdOf("image-to-3d", "create"), map[string]any{"input_task_id": "0193a1b2-0000-7000-8000-0000000000aa", "texture_image_url": over}},
		"multi-image-to-3d non-shadowed texture_image_url": {cmdOf("multi-image-to-3d", "create"), map[string]any{"input_task_id": "0193a1b2-0000-7000-8000-0000000000aa", "texture_image_url": over}},
	} {
		t.Run("active/"+name, func(t *testing.T) {
			err := InlineMedia(tc.cmd, tc.body, true)
			e, ok := errors.AsType[*output.Error](err)
			if !ok || e.Code != output.CodeUsage || !strings.Contains(e.Message, "limit of 20 MB") {
				t.Fatalf("got %v, want usage error for 20 MB limit", err)
			}
		})
	}

	t.Run("explicit empty reference_image_urls is preserved", func(t *testing.T) {
		body := map[string]any{"input_task_id": "0193a1b2-0000-7000-8000-0000000000aa", "reference_image_urls": []any{}}
		if err := InlineMedia(cmdOf("image-to-image", "create"), body, true); err != nil {
			t.Fatal(err)
		}
		if v, ok := body["reference_image_urls"].([]any); !ok || len(v) != 0 {
			t.Errorf("reference_image_urls = %#v, want preserved empty []", body["reference_image_urls"])
		}
	})

	t.Run("malformed shadowed image list with non-string entry is preserved without reading files", func(t *testing.T) {
		for name, list := range map[string][]any{
			"single null":        {nil},
			"string and null":    {"https://example.com/a.png", nil},
			"oversized and null": {over, nil},
			"integer item":       {123},
		} {
			t.Run(name, func(t *testing.T) {
				body := map[string]any{
					"input_task_id": "0193a1b2-0000-7000-8000-0000000000aa",
					"image_urls":    list,
				}
				if err := InlineMedia(cmdOf("multi-image-to-3d", "create"), body, false); err != nil {
					t.Fatalf("unexpected inline error (should defer malformed list to request validation without reading files): %v", err)
				}
				got, ok := body["image_urls"].([]any)
				if !ok || len(got) != len(list) {
					t.Fatalf("image_urls = %#v, want malformed list preserved for request validation", body["image_urls"])
				}
			})
		}
	})
}
