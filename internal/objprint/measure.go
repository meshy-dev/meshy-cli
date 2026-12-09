package objprint

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/meshy-dev/meshy-cli/internal/js"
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
// trailing backslash before any comment is one line; a texture
// statement's options are read as the MTL format defines them, so a name
// with spaces after them stays whole (textures); and an MTL file it cannot
// read, an MTL file or texture whose place it cannot check, or a texture
// statement it cannot tell the file of is a warning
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

// textures adds to plan the texture files the MTL text names, as
// measuring reads them (textureStatements). A statement whose file cannot
// be told (options it cannot read, more than one file it could name, or a
// first word like an unknown option and no file by the whole name) is
// listed with no file and a warning, so the largest side is not reported.
func (m *measuring) textures(plan *materialPlan, text, mtl, mtlDir, inputReal string,
	note func(ref string, l located, origin string), unreadable func(ref, origin string, err error) bool) error {
	add := func(t Texture) {
		if !slices.ContainsFunc(plan.textures, func(x Texture) bool {
			return x.Path == t.Path && (t.Path != "" || x.Ref == t.Ref)
		}) {
			plan.textures = append(plan.textures, t)
		}
	}
	untold := func(st textureStatement, why string) {
		plan.warnings = append(plan.warnings, output.Warning{
			Code:    warnUnreadable,
			Message: fmt.Sprintf("%s has '%s', %s; its texture is not measured", mtl, st.line, why),
		})
		add(Texture{Ref: st.line})
	}
	for _, st := range textureStatements(text) {
		if len(st.names) == 0 {
			untold(st, "whose options inspect model cannot read")
			continue
		}
		var (
			found   []Texture
			missing located
		)
		failed := false
		for i, name := range st.names {
			t, err := locateDependency(name, mtlDir, inputReal)
			if err != nil {
				unreadable(name, mtl, err)
				add(Texture{Ref: name})
				failed = true
				break
			}
			if t.kind == locatedFound {
				if !slices.ContainsFunc(found, func(x Texture) bool { return x.Path == t.real }) {
					found = append(found, Texture{Ref: name, Path: t.real})
				}
			} else if i == 0 {
				missing = t
			}
		}
		switch {
		case failed:
		case st.optionLike && hasSpace(st.names[0]):
			// An unknown option with values, even if a file has the
			// whole text for a name.
			untold(st, "whose options inspect model does not know")
		case len(found) == 1:
			add(found[0])
		case len(found) > 1:
			untold(st, fmt.Sprintf("which could name %d files", len(found)))
		default:
			note(st.names[0], missing, mtl)
			add(Texture{Ref: st.names[0]})
		}
	}
	return nil
}

// textureStatement is a texture statement of an MTL as measuring reads
// it: names are the files it can mean, the one that takes every optional
// value first, and none when its options cannot be read. optionLike is set
// when what follows the options starts like an option it does not know.
type textureStatement struct {
	line       string
	names      []string
	optionLike bool
}

// textureOption is how an MTL texture option is written: its values, the
// first args of them required, up to optional more numbers.
type textureOption struct {
	args, optional int
	valid          func(string) bool
}

func isNumber(s string) bool { _, ok := parseCoord(s); return ok }

func oneOf(words ...string) func(string) bool {
	return func(s string) bool { return slices.Contains(words, asciiLower(s)) }
}

// textureOptions are the options the MTL format defines for texture
// statements.
var textureOptions = map[string]textureOption{
	"-blendu":  {1, 0, oneOf("on", "off")},
	"-blendv":  {1, 0, oneOf("on", "off")},
	"-cc":      {1, 0, oneOf("on", "off")},
	"-clamp":   {1, 0, oneOf("on", "off")},
	"-bm":      {1, 0, isNumber},
	"-boost":   {1, 0, isNumber},
	"-texres":  {1, 0, isNumber},
	"-mm":      {2, 0, isNumber},
	"-o":       {1, 2, isNumber},
	"-s":       {1, 2, isNumber},
	"-t":       {1, 2, isNumber},
	"-imfchan": {1, 0, oneOf("r", "g", "b", "m", "l", "z")},
	"-type":    {1, 0, oneOf("sphere", "cube_top", "cube_bottom", "cube_front", "cube_back", "cube_left", "cube_right")},
}

// textureStatements reads the texture statements of an MTL, in order.
func textureStatements(text string) []textureStatement {
	var out []textureStatement
	for _, raw := range strings.Split(text, "\n") {
		line := trim(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key := keywordOf(line)
		if !isTextureKey(key) {
			continue
		}
		rest := trim(line[len(key):])
		if rest == "" {
			continue
		}
		st := textureStatement{line: line}
		st.names, st.optionLike = textureNames(rest)
		out = append(out, st)
	}
	return out
}

// textureNames reads the options at the start of rest and returns the file
// names the rest can be. Optional numbers right before the name make
// several: "-s 1 07 a b.png" is "a b.png" or "07 a b.png".
func textureNames(rest string) (names []string, optionLike bool) {
	next := func(s string) (string, string) {
		s = strings.TrimLeftFunc(s, js.IsSpace)
		if i := strings.IndexFunc(s, js.IsSpace); i >= 0 {
			return s[:i], s[i:]
		}
		return s, ""
	}
	s := rest
	for {
		s = strings.TrimLeftFunc(s, js.IsSpace)
		word, after := next(s)
		if !strings.HasPrefix(word, "-") {
			break
		}
		opt, known := textureOptions[asciiLower(word)]
		if !known {
			// A file named like an option, or an option it does not know.
			return []string{trim(s)}, true
		}
		s = after
		for range opt.args {
			value, after := next(s)
			if value == "" || !opt.valid(value) {
				return nil, false
			}
			s = after
		}
		// Optional numbers: if an option follows them they are all
		// values; if the name does, each split is a possible name.
		splits := []string{s}
		for range opt.optional {
			value, after := next(splits[len(splits)-1])
			if !isNumber(value) {
				break
			}
			splits = append(splits, after)
		}
		last := splits[len(splits)-1]
		if word, _ := next(last); strings.HasPrefix(word, "-") {
			s = last
			continue
		}
		if trim(last) == "" {
			// Every word a value: no name is left to tell.
			return nil, false
		}
		for i := len(splits) - 1; i >= 0; i-- {
			if name := trim(splits[i]); name != "" {
				names = append(names, name)
			}
		}
		return names, false
	}
	if name := trim(s); name != "" {
		return []string{name}, false
	}
	return nil, false
}
