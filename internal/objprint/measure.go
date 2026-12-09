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
// be told (an option it does not know with values after it, options it
// cannot read, or more than one existing file among its readings) is
// listed with no file and a warning, so neither the count nor the largest
// side is reported.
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
		// Which file it names is not known, so neither is how many files
		// the textures are.
		plan.texturesUnknown = true
		plan.warnings = append(plan.warnings, output.Warning{
			Code:    warnUnreadable,
			Message: fmt.Sprintf("%s has '%s', %s; its texture is not measured", mtl, st.line, why),
		})
		add(Texture{Ref: st.line})
	}
	for _, st := range textureStatements(text) {
		if st.unknownOption {
			untold(st, "whose options inspect model does not know")
			continue
		}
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
// it: names are the file names its readings give, the one that takes
// every optional value first, and none when no reading has valid values.
// unknownOption is set when a reading meets an option it does not know
// with values after it, so no name can be trusted.
type textureStatement struct {
	line          string
	names         []string
	unknownOption bool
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
		st.names, st.unknownOption = textureNames(rest)
		out = append(out, st)
	}
	return out
}

// textureNames returns the file names rest can mean, reading its options
// every way the MTL format allows: the optional numbers of -o, -s and -t
// before a name make several readings ("-s 1 07 a.png" is "a.png" or
// "07 a.png"), each followed to its end. A number is never an option, so
// a reading that starts at a negative value ("-o 0 -0.5 a.png" read with
// one value) goes on as a name. A word that starts with "-" and is neither
// an option nor a number is a name when nothing follows it, and otherwise
// an option it does not know (unknown).
func textureNames(rest string) (names []string, unknown bool) {
	next := func(s string) (string, string) {
		s = strings.TrimLeftFunc(s, js.IsSpace)
		if i := strings.IndexFunc(s, js.IsSpace); i >= 0 {
			return s[:i], s[i:]
		}
		return s, ""
	}
	var read func(s string) bool
	read = func(s string) bool {
		word, after := next(s)
		switch {
		case word == "":
			return true
		case !strings.HasPrefix(word, "-") || isNumber(word):
			if name := trim(s); !slices.Contains(names, name) {
				names = append(names, name)
			}
			return true
		}
		opt, known := textureOptions[asciiLower(word)]
		if !known {
			if trim(after) != "" {
				return false
			}
			if !slices.Contains(names, word) {
				names = append(names, word)
			}
			return true
		}
		for range opt.args {
			value, rest := next(after)
			if value == "" || !opt.valid(value) {
				return true // no valid reading this way
			}
			after = rest
		}
		readings := []string{after}
		for range opt.optional {
			value, rest := next(readings[len(readings)-1])
			if !isNumber(value) {
				break
			}
			readings = append(readings, rest)
		}
		for i := len(readings) - 1; i >= 0; i-- {
			if !read(readings[i]) {
				return false
			}
		}
		return true
	}
	if !read(rest) {
		return nil, true
	}
	return names, false
}
