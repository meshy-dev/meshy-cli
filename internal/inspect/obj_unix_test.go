//go:build unix

package inspect

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/objprint"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

// An MTL file that exists but cannot be read leaves its textures unknown:
// inspect model still reports the geometry, while mesh prepare-print still
// refuses the OBJ.
func TestInspectOBJWithAnUnreadableMTL(t *testing.T) {
	dir := t.TempDir()
	for name, b := range map[string][]byte{
		"m.obj":      []byte("mtllib ok.mtl\nmtllib locked.mtl\nv 0 0 0\nv 1 0 0\nv 0 2 0\nf 1 2 3\n"),
		"ok.mtl":     []byte("newmtl a\nmap_Kd a.png\n"),
		"locked.mtl": []byte("newmtl b\nmap_Kd b.png\n"),
		"a.png":      pngOf(t, 64, 32),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	locked := filepath.Join(dir, "locked.mtl")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o644) })
	if _, err := os.ReadFile(locked); err == nil {
		t.Skip("this user reads a file without read permission (root)")
	}

	got, warnings, err := InspectModel(t.Context(), filepath.Join(dir, "m.obj"), MaxModelJSON)
	if err != nil {
		t.Fatal(err)
	}
	if got.Geometry.Triangles != 1 || got.Bounds.Max != vec(1, 2, 0) || got.Textures.Count != nil || got.Textures.MaxDimension != nil ||
		len(got.Textures.Images) != 1 || *got.Textures.Images[0].Width != 64 {
		t.Errorf("%s", jsonOf(t, got))
	}
	if c := codes(warnings); len(c) != 1 || c[0] != "material_dependency_unreadable" || !strings.Contains(warnings[0].Message, "locked.mtl") {
		t.Errorf("warnings %v", warnings)
	}

	_, err = objprint.Prepare(filepath.Join(dir, "m.obj"), objprint.Options{HeightMM: 75})
	var e *output.Error
	if !errors.As(err, &e) || e.Code != output.CodeLocalIO {
		t.Errorf("prepare-print: %v, want the local_io refusal it gave before", err)
	}
}
