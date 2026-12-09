package objprint

import (
	"path/filepath"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// Measurement is what inspect model reads from an OBJ, without writing
// anything: its box in the file's own axes and numbers, its counts, and the
// texture files its MTL files name.
type Measurement struct {
	// Min and Max are meaningful only when Vertices > 0.
	Min, Max  [3]float64
	Vertices  int
	Faces     int
	Triangles int64
	// Textures are found inside the OBJ's directory tree, as prepare-print
	// resolves them; Warnings name the references that are not.
	Textures []Texture
	Warnings []output.Warning
}

// Measure reads the OBJ at input (an absolute path) as pass 1 of Prepare
// reads it, with the same refusals, and resolves its materials as Prepare
// does.
func Measure(input string) (*Measurement, error) {
	sc, err := scan(input)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(input)
	plan, err := planMaterials(sc.mtllib, dir, dir, false)
	if err != nil {
		return nil, err
	}
	return &Measurement{
		Min:       sc.raw.min,
		Max:       sc.raw.max,
		Vertices:  sc.vertices,
		Faces:     sc.faces,
		Triangles: sc.triangles,
		Textures:  append([]Texture{}, plan.textures...),
		Warnings:  plan.warnings,
	}, nil
}
