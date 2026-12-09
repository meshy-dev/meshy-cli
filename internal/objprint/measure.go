package objprint

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// Measurement is what inspect model reads from an OBJ, without writing
// anything: its box in the file's own axes and numbers, its counts, and the
// texture files its MTL files name.
type Measurement struct {
	// Min and Max are meaningful only when Vertices > 0.
	Min, Max  [3]float64
	Vertices  int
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
// does, except where measuring needs more: a record continued with a
// trailing backslash before any comment is one line; and an MTL file it
// cannot read, an MTL file or texture whose place it cannot check, or a
// texture statement with options (textures) is a warning
// (material_dependency_unreadable) rather than an error.
// A permission error on a folder on the way is reported as missing, as
// prepare-print reports it. Texture files are not opened here. A cancelled
// ctx stops the scan with ctx's error.
func Measure(ctx context.Context, input string) (*Measurement, error) {
	m := &measuring{stop: ctx.Err}
	sc, err := scan(input, m)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(input)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	plan, err := planMaterials(sc.mtllib, dir, dir, false, m)
	if err != nil {
		return nil, err
	}
	return &Measurement{
		Min:           sc.raw.min,
		Max:           sc.raw.max,
		Vertices:      sc.vertices,
		Triangles:     sc.triangles,
		Textures:      append([]Texture{}, plan.textures...),
		TexturesKnown: !plan.texturesUnknown,
		Warnings:      plan.warnings,
	}, nil
}

// textures adds to plan the texture files the MTL text names. A statement
// with options (map_Kd -s 1 1 1 a.png) is listed with no file and a
// warning, so neither the count nor the largest side is reported: where its options end and
// its name begins is not read here, and prepare-print's reading (the last
// word) can name another file. A single word that starts with "-" is a
// name.
func (m *measuring) textures(plan *materialPlan, text, mtl, mtlDir, inputReal string,
	note func(ref string, l located, origin string), unreadable func(ref, origin string, err error) bool) {
	add := func(t Texture) {
		if !slices.ContainsFunc(plan.textures, func(x Texture) bool {
			return x.Path == t.Path && (t.Path != "" || x.Ref == t.Ref)
		}) {
			plan.textures = append(plan.textures, t)
		}
	}
	for _, raw := range strings.Split(text, "\n") {
		line := trim(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key := keywordOf(line)
		if !isTextureKey(key) {
			continue
		}
		name := trim(line[len(key):])
		if name == "" {
			continue
		}
		if strings.HasPrefix(name, "-") && hasSpace(name) {
			// Which file it names is not known, so neither is how many
			// files the textures are.
			plan.texturesUnknown = true
			plan.warnings = append(plan.warnings, output.Warning{
				Code:    warnUnreadable,
				Message: fmt.Sprintf("%s has '%s', whose texture options inspect model does not read; its texture is not measured", mtl, line),
			})
			add(Texture{Ref: line})
			continue
		}
		t, err := locateDependency(name, mtlDir, inputReal)
		switch {
		case err != nil:
			unreadable(name, mtl, err)
			add(Texture{Ref: name})
		case t.kind != locatedFound:
			note(name, t, mtl)
			add(Texture{Ref: name})
		default:
			add(Texture{Ref: name, Path: t.real})
		}
	}
}
