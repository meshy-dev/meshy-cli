// Package objprint prepares an OBJ for 3D printing, streaming it through two
// passes.
//
// Meshy exports Y-up OBJ files in arbitrary units; slicers want Z-up
// millimetres with the model standing on the build plate. The transform is
//
//	R(x, y, z) = (x, -z, y)      Y-up to Z-up; determinant +1, so face winding is kept
//	v' = s·R(v) + (tx, ty, tz)   s = height_mm / (zmax − zmin) of the rotated box,
//	                             XY centred on the origin, minimum Z on the plate (0)
//	n' = R(n)                    normals only rotate: no scale, no translation
//
// Every other line (vt, f, o, g, s, usemtl, mtllib, comments, blanks) is
// copied as it is, so topology, UVs and material bindings cannot drift.
// Extra fields on a v line (vertex colours, w) are kept after the three
// coordinates.
//
// Pass 1 folds every vertex into a bounding box; pass 2 rewrites the lines
// into a temporary file beside the target, which is published only once the
// whole rewrite succeeded. Nothing is written when validation fails, an
// existing output is never overwritten, and the input is replaced only in
// place (temporary file and rename).
//
// Material dependencies (mtllib, and the map_* textures inside those MTL
// files) are resolved relative to the input and only inside its directory
// tree. When the output lands in another directory they are copied beside
// it; a missing or escaping dependency is then a validation error unless
// only the geometry was asked for, because a "success" with a silently
// broken material is worse than a refusal. Every copy target is proven to
// lie inside the write root on its real path before any directory is
// created, so a symbolic link inside the target cannot redirect a copy.
//
// The command is a port of meshy-cli 0.8.8's mesh prepare-print, and gives
// the same result and the same bytes for the same input: see jsnum.go and
// lines.go for the JavaScript rules that takes.
package objprint

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/meshy-dev/meshy-cli/internal/files"
	"github.com/meshy-dev/meshy-cli/internal/js"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

const (
	// Rotation describes the axis change, as the result reports it.
	Rotation = "(x,y,z)->(x,-z,y)"
	// DefaultHeightMM is the target height without --height-mm.
	DefaultHeightMM = 75
	// DefaultMaxBytes is the largest input accepted: 2 GiB.
	DefaultMaxBytes = 2 << 30
	// minModelHeight is the rotated height at or below which a model is
	// flat and no scale can be derived.
	minModelHeight = 1e-6
)

// Options are the choices of one run.
type Options struct {
	// HeightMM is the target height in millimetres; it must be finite and
	// greater than 0.
	HeightMM float64
	// Output is the file to write, or an existing directory to write
	// <stem>.print.obj into. Empty means <stem>.print.obj beside the input.
	Output string
	// InPlace replaces the input itself; it excludes Output.
	InPlace bool
	// GeometryOnly never copies material dependencies, and a missing one is
	// only a warning.
	GeometryOnly bool
	// MaxBytes refuses a larger input; 0 means DefaultMaxBytes.
	MaxBytes int64
	// Root is the directory every write (the output and each copied
	// dependency) must stay inside, checked on real paths. Empty means the
	// output's directory; the command passes --workspace.
	Root string
}

// Vec3 is a point or an offset.
type Vec3 [3]Number

// Bbox is an axis-aligned bounding box.
type Bbox struct {
	Min Vec3 `json:"min"`
	Max Vec3 `json:"max"`
}

// Counts are the input's elements by kind, and its number of lines.
type Counts struct {
	Vertices   int `json:"vertices"`
	Normals    int `json:"normals"`
	UVs        int `json:"uvs"`
	Faces      int `json:"faces"`
	LinesTotal int `json:"lines_total"`
}

// Material is what happened to the material dependencies.
type Material struct {
	// Mtllib lists the mtllib references as written, in order, each once.
	Mtllib []string `json:"mtllib"`
	// Copied lists the dependencies this run copied beside the output.
	Copied []string `json:"copied"`
	// Missing lists the references (as written) that could not be
	// resolved inside the input's directory.
	Missing []string `json:"missing"`
}

// Report is the result of a run, with 0.8.8's keys in 0.8.8's order.
type Report struct {
	// Input is the input's absolute path.
	Input string `json:"input"`
	// Output is the written file's path (Input when in place).
	Output      string `json:"output"`
	HeightMM    Number `json:"height_mm"`
	Scale       Number `json:"scale"`
	Rotation    string `json:"rotation"`
	Translation Vec3   `json:"translation"`
	// BeforeBbox is the input's box, in its own axes and units.
	BeforeBbox Bbox `json:"before_bbox"`
	// AfterBbox is the output's box: Z up, millimetres.
	AfterBbox Bbox             `json:"after_bbox"`
	Counts    Counts           `json:"counts"`
	Material  Material         `json:"material"`
	InPlace   bool             `json:"in_place"`
	Warnings  []output.Warning `json:"warnings"`
}

// DefaultOutputPath is <stem>.print.obj beside input, the stem being the
// name without its extension as Node's path.extname finds it (a leading dot
// does not start one: .obj has none).
func DefaultOutputPath(input string) string {
	base := filepath.Base(input)
	return filepath.Join(filepath.Dir(input), strings.TrimSuffix(base, js.Extname(base))+".print.obj")
}

// Prepare rotates, scales and grounds the OBJ at input for printing. See
// the package comment for the maths and the file contract. Its errors are
// *output.Error (validation, local_io, not_found, usage); after a failure
// no output file exists.
func Prepare(input string, o Options) (*Report, error) {
	h := o.HeightMM
	if math.IsNaN(h) || math.IsInf(h, 0) || h <= 0 {
		return nil, output.Errorf(output.CodeValidation, "--height-mm must be a finite number greater than 0 (got %s)", js.FormatNumber(h))
	}
	if o.Output != "" && o.InPlace {
		return nil, errExclusive()
	}
	maxBytes := o.MaxBytes
	if maxBytes == 0 {
		maxBytes = DefaultMaxBytes
	}

	input, err := files.Abs(input)
	if err != nil {
		return nil, output.Errorf(output.CodeLocalIO, "cannot resolve %s: %v", input, err)
	}
	st, lst, err := statInput(input)
	if err != nil {
		return nil, err
	}
	if st.Size() == 0 {
		return nil, output.Errorf(output.CodeValidation, "input is empty: %s", input)
	}
	if st.Size() > maxBytes {
		return nil, output.Errorf(output.CodeLocalIO, "input is %d bytes, above the %d-byte limit for local OBJ processing: %s", st.Size(), maxBytes, input)
	}
	if o.InPlace && lst.Mode()&fs.ModeSymlink != 0 {
		return nil, output.Errorf(output.CodeLocalIO, "refusing to replace %s in place: it is a symbolic link", input)
	}
	inputDir := filepath.Dir(input)

	out := input
	if !o.InPlace {
		out = DefaultOutputPath(input)
		if o.Output != "" {
			if out, err = files.Abs(o.Output); err != nil {
				return nil, output.Errorf(output.CodeLocalIO, "cannot resolve %s: %v", o.Output, err)
			}
		}
		if fi, err := os.Stat(out); err == nil && fi.IsDir() {
			out = filepath.Join(out, filepath.Base(DefaultOutputPath(input)))
		}
		if _, err := os.Lstat(out); err == nil {
			return nil, &output.Error{
				Code:     output.CodeLocalIO,
				Message:  fmt.Sprintf("refusing to overwrite existing file: %s (choose another --output path, or pass --in-place to replace the input itself)", out),
				Recovery: &output.Recovery{Action: "choose_path"},
			}
		}
	}
	outputDir := filepath.Dir(out)

	// Pass 1: validate and measure. Nothing has been written yet.
	sc, err := scan(input, nil)
	if err != nil {
		return nil, err
	}
	if sc.vertices == 0 {
		return nil, output.Errorf(output.CodeValidation, "no vertex (v) lines found in %s", input)
	}
	rot := sc.rotated
	height := rot.max[2] - rot.min[2]
	if !(height > minModelHeight) {
		return nil, output.Errorf(output.CodeValidation,
			"degenerate model: rotated height is %s (≤ %s); every vertex shares the same up-axis value, so no scale can be derived",
			js.FormatNumber(height), js.FormatNumber(minModelHeight))
	}
	tf := transform{scale: h / height}
	// The operations and their order are 0.8.8's, so the result is the
	// same double. Each product is converted explicitly wherever a sum
	// could follow it: Go may fuse a multiply and an add into one
	// instruction that rounds once (arm64 does), and JavaScript never does.
	tf.translation = [3]float64{
		noNegZero(float64((-(rot.min[0] + rot.max[0]) / 2) * tf.scale)),
		noNegZero(float64((-(rot.min[1] + rot.max[1]) / 2) * tf.scale)),
		noNegZero(float64(-rot.min[2] * tf.scale)),
	}

	// Materials are decided before any write, so a broken binding is
	// refused up front.
	crossDir := !o.InPlace && !files.SameDir(outputDir, inputDir)
	wantCopies := crossDir && !o.GeometryOnly
	plan, err := planMaterials(sc.mtllib, inputDir, outputDir, wantCopies, nil)
	if err != nil {
		return nil, err
	}
	warnings := append([]output.Warning{}, plan.warnings...)

	// Every path this run writes must resolve inside the write root, the
	// output and each dependency copy, on real paths and before any
	// directory is created: a materials/ symbolic link pointing elsewhere
	// fails here.
	writeRoot := o.Root
	if writeRoot == "" {
		writeRoot = outputDir
	}
	if !o.InPlace {
		if _, err := files.Within(out, writeRoot, "output", false); err != nil {
			return nil, err
		}
	}
	for i := range plan.copies {
		c := &plan.copies[i]
		if c.real, err = files.Within(c.target, writeRoot, "material dependency target for '"+c.ref+"'", false); err != nil {
			return nil, err
		}
	}
	if wantCopies && len(plan.missing) > 0 {
		return nil, &output.Error{
			Code: output.CodeValidation,
			Message: fmt.Sprintf("material dependencies of %s cannot be carried to %s: %s — the output would reference files that are not there. "+
				"Pass --geometry-only to write only the geometry, or keep the output in the input's directory", input, outputDir, strings.Join(plan.missing, ", ")),
			Hint: "pass --geometry-only, or write the output next to the input",
		}
	}
	if crossDir && o.GeometryOnly && len(sc.mtllib) > 0 {
		warnings = append(warnings, output.Warning{
			Code:    warnNotCopied,
			Message: fmt.Sprintf("--geometry-only: %s referenced by the output were not copied to %s", strings.Join(sc.mtllib, ", "), outputDir),
		})
	}

	// Pass 2: rewrite into a temporary file beside the target, then
	// publish it.
	if !o.InPlace {
		if err := os.MkdirAll(outputDir, 0o777); err != nil {
			return nil, &output.Error{Code: output.CodeLocalIO, Message: fmt.Sprintf("cannot create output directory %s: %v", outputDir, err), Err: err}
		}
	}
	copied := []string{}
	if err := write(input, out, tf, o.InPlace, st.Mode().Perm(), func() error {
		for _, c := range plan.copies {
			done, err := copyDependency(c.source, c.real)
			if err != nil {
				return err
			}
			if done {
				copied = append(copied, c.target)
			} else {
				warnings = append(warnings, output.Warning{
					Code:    warnAlreadyThere,
					Message: c.target + " already exists with identical content; not copied again",
				})
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}

	var after Bbox
	for i := range 3 {
		after.Min[i] = Number(noNegZero(float64(rot.min[i]*tf.scale) + tf.translation[i]))
		after.Max[i] = Number(noNegZero(float64(rot.max[i]*tf.scale) + tf.translation[i]))
	}
	var before Bbox
	var translation Vec3
	for i := range 3 {
		before.Min[i], before.Max[i] = Number(sc.raw.min[i]), Number(sc.raw.max[i])
		translation[i] = Number(tf.translation[i])
	}
	return &Report{
		Input:       input,
		Output:      out,
		HeightMM:    Number(h),
		Scale:       Number(tf.scale),
		Rotation:    Rotation,
		Translation: translation,
		BeforeBbox:  before,
		AfterBbox:   after,
		Counts: Counts{
			Vertices:   sc.vertices,
			Normals:    sc.normals,
			UVs:        sc.uvs,
			Faces:      sc.faces,
			LinesTotal: sc.lines,
		},
		Material: Material{Mtllib: sc.mtllib, Copied: copied, Missing: plan.missing},
		InPlace:  o.InPlace,
		Warnings: warnings,
	}, nil
}

func errExclusive() *output.Error {
	return output.Errorf(output.CodeUsage, "--output/-o and --in-place are mutually exclusive: pick a new file or replace the input, not both")
}

func refuseExisting(target string, err error) *output.Error {
	return &output.Error{
		Code:     output.CodeLocalIO,
		Message:  "refusing to overwrite existing file: " + target + " (choose another --output path)",
		Recovery: &output.Recovery{Action: "choose_path"},
		Err:      err,
	}
}

func noNegZero(n float64) float64 {
	if n == 0 {
		return 0
	}
	return n
}

// statInput checks that input is a regular file, following a symbolic
// link, and returns what it and the link itself are.
func statInput(input string) (st, lst fs.FileInfo, err error) {
	lst, err = os.Lstat(input)
	if err != nil {
		if notFound(err) {
			return nil, nil, output.Errorf(output.CodeNotFound, "input file not found: %s", input)
		}
		return nil, nil, &output.Error{Code: output.CodeLocalIO, Message: fmt.Sprintf("cannot access %s: %v", input, err), Err: err}
	}
	st, err = os.Stat(input)
	if err != nil {
		if notFound(err) {
			return nil, nil, output.Errorf(output.CodeNotFound, "input file not found: %s (dangling symbolic link)", input)
		}
		return nil, nil, &output.Error{Code: output.CodeLocalIO, Message: fmt.Sprintf("cannot access %s: %v", input, err), Err: err}
	}
	if !st.Mode().IsRegular() {
		return nil, nil, output.Errorf(output.CodeValidation, "input is not a regular file: %s", input)
	}
	return st, lst, nil
}

// box is a bounding box as it is folded.
type box struct {
	min, max [3]float64
}

func emptyBox() box {
	inf := math.Inf(1)
	return box{min: [3]float64{inf, inf, inf}, max: [3]float64{-inf, -inf, -inf}}
}

func (b *box) fold(v [3]float64) {
	for i, c := range v {
		if c < b.min[i] {
			b.min[i] = c
		}
		if c > b.max[i] {
			b.max[i] = c
		}
	}
}

func rotate(v [3]float64) [3]float64 { return [3]float64{v[0], -v[2], v[1]} }

type scanResult struct {
	raw, rotated                         box
	vertices, normals, uvs, faces, lines int
	mtllib                               []string
	// triangles, counted only when measuring, takes each face of n
	// vertices as n - 2 triangles.
	triangles int64
}

// scan is pass 1: bounding boxes, counts and material references. Prepare
// passes a nil m and gets what it always did. Measure passes m: m.stop is
// asked every few thousand lines whether to give up, a record continued
// with a trailing backslash is read as one line, and faces are counted as
// triangles.
func scan(input string, m *measuring) (*scanResult, error) {
	sc := &scanResult{raw: emptyBox(), rotated: emptyBox(), mtllib: []string{}}
	seen := map[string]bool{}
	record := func(t string, lineNo int) error {
		switch keywordOf(t) {
		case "v":
			v, err := parseVec3(fields(t), lineNo, "v")
			if err != nil {
				return err
			}
			sc.raw.fold(v)
			sc.rotated.fold(rotate(v))
			sc.vertices++
		case "vn":
			if _, err := parseVec3(fields(t), lineNo, "vn"); err != nil {
				return err
			}
			sc.normals++
		case "vt":
			sc.uvs++
		case "f":
			sc.faces++
			if m != nil {
				// A comment can follow the vertex references.
				refsText, _, _ := strings.Cut(t, "#")
				if refs := len(fields(refsText)) - 1; refs > 2 {
					sc.triangles += int64(refs - 2)
				}
			}
		case "mtllib":
			if ref := trim(t[len("mtllib"):]); ref != "" && !seen[ref] {
				seen[ref] = true
				sc.mtllib = append(sc.mtllib, ref)
			}
		}
		return nil
	}
	// pending holds a measured record whose lines end in a backslash, and
	// pendingLine the number of its first line.
	var pending string
	pendingLine := 0
	n, err := forEachLine(input, func(text, _ string, lineNo int) error {
		if m != nil && lineNo%4096 == 0 {
			if err := m.stop(); err != nil {
				return err
			}
		}
		t := trim(text)
		if m == nil {
			if t == "" {
				return nil
			}
			return record(t, lineNo)
		}
		if pending != "" {
			t = trim(pending + " " + t)
		} else {
			pendingLine = lineNo
		}
		// A comment runs to the end of the line, so only a backslash
		// before it continues the record.
		code := t
		if i := strings.IndexByte(t, '#'); i >= 0 {
			code = trim(t[:i])
		}
		if strings.HasSuffix(code, "\\") {
			pending = code[:len(code)-1]
			return nil
		}
		pending = ""
		return record(t, pendingLine)
	})
	if err == nil && pending != "" {
		if t := trim(pending); t != "" {
			err = record(t, pendingLine)
		}
	}
	if err != nil {
		return nil, err
	}
	sc.lines = n
	return sc, nil
}

func parseVec3(tokens []string, lineNo int, kind string) ([3]float64, error) {
	var v [3]float64
	if len(tokens) < 4 {
		return v, output.Errorf(output.CodeValidation, "%s line %d has %d coordinate(s); expected 3", kind, lineNo, len(tokens)-1)
	}
	for i := range 3 {
		f, ok := parseCoord(tokens[i+1])
		if !ok {
			return v, output.Errorf(output.CodeValidation, "non-finite or unparseable coordinate '%s' in %s line %d", tokens[i+1], kind, lineNo)
		}
		v[i] = f
	}
	return v, nil
}

// negateToken negates a numeric token as text, so the input's precision
// survives the rotation.
func negateToken(tok string) string {
	if parseDecimal(tok) == 0 {
		return "0"
	}
	if rest, ok := strings.CutPrefix(tok, "-"); ok {
		return rest
	}
	if rest, ok := strings.CutPrefix(tok, "+"); ok {
		return "-" + rest
	}
	return "-" + tok
}

type transform struct {
	scale       float64
	translation [3]float64
}

// rewriteLine is one line of pass 2.
func rewriteLine(text string, lineNo int, tf transform) (string, error) {
	t := trim(text)
	if t == "" {
		return text, nil
	}
	switch keywordOf(t) {
	case "v":
		tokens := fields(t)
		v, err := parseVec3(tokens, lineNo, "v")
		if err != nil {
			return "", err
		}
		r := rotate(v)
		parts := []string{"v"}
		for i := range 3 {
			// The explicit conversion keeps the product rounded on its own:
			// Go may otherwise fuse the multiply and add (arm64 does), and
			// JavaScript never does.
			parts = append(parts, formatObjNumber(float64(r[i]*tf.scale)+tf.translation[i]))
		}
		return strings.Join(append(parts, tokens[4:]...), " "), nil
	case "vn":
		tokens := fields(t)
		if _, err := parseVec3(tokens, lineNo, "vn"); err != nil {
			return "", err
		}
		// (nx, ny, nz) becomes (nx, -nz, ny) by reordering the tokens, so
		// no precision is lost.
		parts := []string{"vn", tokens[1], negateToken(tokens[3]), tokens[2]}
		return strings.Join(append(parts, tokens[4:]...), " "), nil
	}
	return text, nil
}

// write runs pass 2 into a temporary file beside out and moves it there:
// over the input, with the input's permissions, in place; otherwise after
// before (the dependency copies) ran, and only if out still does not exist.
func write(input, out string, tf transform, inPlace bool, perm fs.FileMode, before func() error) error {
	tmp, err := files.CreateTemp(out)
	if err != nil {
		return err
	}
	name := tmp.Name()
	fail := func(err error) error {
		tmp.Close()
		os.Remove(name)
		if e, ok := errors.AsType[*output.Error](err); ok {
			return e
		}
		return &output.Error{Code: output.CodeLocalIO, Message: fmt.Sprintf("failed to write %s: %v", out, err), Err: err}
	}
	w := bufio.NewWriterSize(tmp, readChunk)
	_, err = forEachLine(input, func(text, eol string, lineNo int) error {
		line, err := rewriteLine(text, lineNo, tf)
		if err != nil {
			return err
		}
		if _, err := w.WriteString(line); err != nil {
			return err
		}
		_, err = w.WriteString(eol)
		return err
	})
	if err == nil {
		err = w.Flush()
	}
	if err == nil && inPlace {
		if err = tmp.Sync(); err == nil {
			// Best effort, as the input's mode may not be settable here.
			_ = tmp.Chmod(perm)
		}
	}
	if err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return fail(err)
	}
	if inPlace {
		if err := os.Rename(name, out); err != nil {
			os.Remove(name)
			return fail(err)
		}
		return nil
	}
	if err := before(); err != nil {
		os.Remove(name)
		return err
	}
	if err := files.PublishNew(name, out); err != nil {
		if errors.Is(err, files.ErrExists) {
			return refuseExisting(out, err)
		}
		return err
	}
	return nil
}
