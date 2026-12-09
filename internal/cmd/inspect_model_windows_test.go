package cmd

import (
	"path/filepath"
	"testing"
)

// On Windows the model can be named with backslashes, relative or
// absolute, and the files its URIs name with slashes are still found.
func TestInspectModelWindowsPaths(t *testing.T) {
	d := modelDir(t)
	for _, p := range []string{`sub\m.gltf`, `.\sub\tex\..\m.gltf`, filepath.Join(d, "sub", "m.gltf")} {
		t.Run(p, func(t *testing.T) { checkModelEnvelope(t, d, p) })
	}
}
