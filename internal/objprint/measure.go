package objprint

import (
	"context"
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
	// Textures are the texture files its MTL files name, as prepare-print
	// resolves them inside the OBJ's directory tree; Warnings name the
	// references that are missing, outside or unreadable. TexturesKnown is
	// false when an MTL file could not be read, so Textures may miss some.
	Textures      []Texture
	TexturesKnown bool
	Warnings      []output.Warning
}

// Measure reads the OBJ at input (an absolute path) as pass 1 of Prepare
// reads it, with the same refusals, and resolves its materials as Prepare
// does, except that an MTL file it cannot read, or an MTL file or texture
// whose place it cannot check, is a warning (material_dependency_unreadable)
// rather than an error. A permission error on a folder on the way is
// reported as missing, as prepare-print reports it. Texture files are not
// opened here. A cancelled ctx stops the scan with ctx's error.
func Measure(ctx context.Context, input string) (*Measurement, error) {
	sc, err := scan(input, ctx.Err)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(input)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	plan, err := planMaterials(sc.mtllib, dir, dir, false, &measuring{stop: ctx.Err})
	if err != nil {
		return nil, err
	}
	return &Measurement{
		Min:           sc.raw.min,
		Max:           sc.raw.max,
		Vertices:      sc.vertices,
		Faces:         sc.faces,
		Triangles:     sc.triangles,
		Textures:      append([]Texture{}, plan.textures...),
		TexturesKnown: !plan.texturesUnknown,
		Warnings:      plan.warnings,
	}, nil
}
