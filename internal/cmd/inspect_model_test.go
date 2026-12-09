package cmd

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

// modelDir is a real directory holding sub/m.gltf: one triangle, 2 m tall,
// standing on the ground, whose buffer (sub/buf.bin) and texture
// (sub/tex/a b.png, 8×4) are files beside it, named by URIs with slashes and
// a percent-encoded space.
func modelDir(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var bin bytes.Buffer
	binary.Write(&bin, binary.LittleEndian, []float32{0, 0, 0, 1, 0, 0, 0, 2, 0})
	var img bytes.Buffer
	if err := png.Encode(&img, image.NewGray(image.Rect(0, 0, 8, 4))); err != nil {
		t.Fatal(err)
	}
	gltf := `{"asset":{"version":"2.0"},"scene":0,"scenes":[{"nodes":[0]}],"nodes":[{"mesh":0}],` +
		`"meshes":[{"primitives":[{"attributes":{"POSITION":0}}]}],` +
		`"accessors":[{"bufferView":0,"componentType":5126,"type":"VEC3","count":3,"min":[0,0,0],"max":[1,2,0]}],` +
		`"bufferViews":[{"buffer":0,"byteLength":36}],"buffers":[{"uri":"buf.bin","byteLength":36}],` +
		`"images":[{"uri":"tex/a%20b.png"}]}`
	for name, b := range map[string][]byte{"sub/m.gltf": []byte(gltf), "sub/buf.bin": bin.Bytes(), "sub/tex/a b.png": img.Bytes()} {
		p := filepath.Join(d, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

// checkModelEnvelope runs inspect model on path from dir and checks what
// it measured in modelDir.
func checkModelEnvelope(t *testing.T, dir, path string) {
	t.Helper()
	t.Chdir(dir)
	env := map[string]string{"MESHY_CONFIG_DIR": t.TempDir(), "MESHY_KEYRING": "file"}
	r := runEnv(t, env, "inspect", "model", path, "--format", "json")
	e := decodeEnvelope(t, r.stdout)
	if r.code != 0 || e["command"] != "inspect.model" || e["ok"] != true ||
		field(e, "result.file.path") != filepath.Join(dir, "sub", "m.gltf") || field(e, "result.file.format") != "gltf" ||
		field(e, "result.units") != "m" || field(e, "result.bounds.height") != 2.0 || field(e, "result.bounds.bottom") != 0.0 ||
		field(e, "result.bounds.center.x") != 0.5 || field(e, "result.geometry.triangles") != 1.0 ||
		field(e, "result.textures.max_dimension") != 8.0 || len(e["warnings"].([]any)) != 0 {
		t.Errorf("%s: exit %d\n%s", path, r.code, r.stdout)
	}
}

func TestInspectModel(t *testing.T) {
	d := modelDir(t)
	checkModelEnvelope(t, d, "sub/m.gltf")

	env := map[string]string{"MESHY_CONFIG_DIR": t.TempDir(), "MESHY_KEYRING": "file"}
	for name, args := range map[string][]string{
		"missing file":   {"inspect", "model", "none.glb"},
		"no file":        {"inspect", "model"},
		"two files":      {"inspect", "model", "sub/m.gltf", "sub/m.gltf"},
		"unknown format": {"inspect", "model", "sub/buf.bin"},
	} {
		r := runEnv(t, env, append(args, "--format", "json")...)
		if e := decodeEnvelope(t, r.stdout); r.code != 2 || field(e, "error.code") != "usage" || e["result"] != nil {
			t.Errorf("%s: exit %d\n%s", name, r.code, r.stdout)
		}
	}

	// Ctrl-C (a cancelled run) ends it interrupted, without the facts.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var out, errOut bytes.Buffer
	code := Execute(ctx, Options{
		Args:   []string{"inspect", "model", "sub/m.gltf", "--format", "json"},
		Stdout: &out,
		Stderr: &errOut,
		Getenv: func(k string) string { return env[k] },
	})
	if e := decodeEnvelope(t, out.String()); code != 130 || field(e, "error.code") != "interrupted" || e["result"] != nil {
		t.Errorf("cancelled: exit %d\n%s", code, out.String())
	}
}
