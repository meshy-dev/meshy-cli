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
	stlPath := write(t, "car.STL", []byte("solid car\nendsolid car\n"))
	threeMFPath := write(t, "car.3mf", []byte("PK\x03\x04 a 3MF zip"))
	usdzPath := write(t, "car.usdz", []byte("PK\x03\x04 a USDZ zip"))
	gltfPath := write(t, "car.gltf", []byte(`{"asset":{"version":"2.0"}}`))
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
		"a glTF by its extension": {map[string]any{"model_url": gltfPath},
			map[string]any{"model_url": "data:model/gltf+json;base64,eyJhc3NldCI6eyJ2ZXJzaW9uIjoiMi4wIn19"}},
		// The API refuses model/obj, model/stl, model/3mf and
		// model/vnd.usdz+zip data URIs whatever they hold, and takes the
		// same files as application/octet-stream.
		"an OBJ as application/octet-stream": {map[string]any{"model_url": objPath},
			map[string]any{"model_url": "data:application/octet-stream;base64,diAwIDAgMAo="}},
		"an STL as application/octet-stream": {map[string]any{"model_url": stlPath},
			map[string]any{"model_url": "data:application/octet-stream;base64,c29saWQgY2FyCmVuZHNvbGlkIGNhcgo="}},
		"a 3MF as application/octet-stream": {map[string]any{"model_url": threeMFPath},
			map[string]any{"model_url": "data:application/octet-stream;base64,UEsDBCBhIDNNRiB6aXA="}},
		"a USDZ as application/octet-stream": {map[string]any{"model_url": usdzPath},
			map[string]any{"model_url": "data:application/octet-stream;base64,UEsDBCBhIFVTRFogemlw"}},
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

// The API takes a video of up to 200,000,000 bytes inline; the CLI reads
// one that size rather than refusing it as too large.
func TestInlineMediaTakesAVideoTheAPITakes(t *testing.T) {
	p := filepath.Join(t.TempDir(), "long.mp4")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	f.Write([]byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom"))
	if err := f.Truncate(200_000_000); err != nil {
		t.Fatal(err)
	}
	f.Close()
	body := map[string]any{"video_url": p}
	if err := InlineMedia(mediaCommand, body, true); err != nil {
		t.Fatal(err)
	}
	if want := "data:video/mp4;base64,<200000000 bytes of " + p + ">"; body["video_url"] != want {
		t.Errorf("video_url = %q, want %q", body["video_url"], want)
	}
}

func TestInlineMediaRefuses(t *testing.T) {
	dir := t.TempDir()
	text := write(t, "notes.png", []byte("not an image at all"))
	big := filepath.Join(dir, "big.glb")
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	// 200 MiB and one byte: one byte more than the CLI reads.
	if err := f.Truncate(209_715_201); err != nil {
		t.Fatal(err)
	}
	f.Close()

	cases := map[string]struct {
		body map[string]any
		want string
	}{
		"a path with no file":                    {map[string]any{"image_url": filepath.Join(dir, "missing.png")}, "--image-url: no file"},
		"a Windows path that does not exist":     {map[string]any{"image_url": `C:\Users\me\照片 1.png`}, `--image-url: no file C:\Users\me\照片 1.png`},
		"a URL scheme the API does not fetch":    {map[string]any{"image_url": "ftp://h.test/a.png"}, "a ftp: URL cannot be sent"},
		"a directory":                            {map[string]any{"model_url": dir}, "is not a regular file"},
		"an image field given something else":    {map[string]any{"image_url": text}, "is not an image the CLI recognizes"},
		"a file larger than any inline request":  {map[string]any{"model_url": big}, "more than the CLI sends inline (209715200)"},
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
