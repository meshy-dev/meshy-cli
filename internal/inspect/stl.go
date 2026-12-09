package inspect

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"math"
	"os"
	"strconv"
	"strings"

	"github.com/meshy-dev/meshy-cli/internal/files"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

// openModel opens a local model file for reading: a regular file, path as
// the caller typed it in every error.
func openModel(path string) (*os.File, string, int64, error) {
	abs, err := files.Abs(path)
	if err != nil {
		return nil, "", 0, usage("cannot open %s (%s)", path, errnoName(err))
	}
	f, err := os.Open(abs)
	if err != nil {
		return nil, "", 0, usage("cannot open %s (%s)", path, errnoName(err))
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, "", 0, usage("cannot open %s (%s)", path, errnoName(err))
	}
	if !fi.Mode().IsRegular() {
		f.Close()
		return nil, "", 0, usage("not a regular file: %s", path)
	}
	return f, abs, fi.Size(), nil
}

// isGLB reports whether the file at path starts with the glTF binary
// magic; err is the usage error when it cannot be opened.
func isGLB(path string) (bool, error) {
	f, _, _, err := openModel(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	var magic [4]byte
	_, err = io.ReadFull(f, magic[:])
	return err == nil && string(magic[:]) == "glTF", nil
}

// stlMaxLine bounds one line of an ASCII STL; every stlCheckEvery
// triangles or lines the read stops if the run was cancelled.
const (
	stlMaxLine    = 1 << 20
	stlCheckEvery = 4096
)

// inspectSTL measures a binary or ASCII STL. A binary STL is one whose size
// is what its triangle count says (84 + 50 per triangle), whatever its
// header starts with: some exporters begin it with "solid" too.
func inspectSTL(ctx context.Context, path string) (*ModelFacts, []output.Warning, error) {
	f, abs, size, err := openModel(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	malformed := func(why string) error { return usage("%s is malformed (%s)", path, why) }

	b := newBox()
	var triangles, vertices int64
	var header [84]byte
	n, _ := io.ReadFull(f, header[:])
	if n == 84 && size == 84+50*int64(binary.LittleEndian.Uint32(header[80:])) {
		triangles = int64(binary.LittleEndian.Uint32(header[80:]))
		r := bufio.NewReaderSize(io.NewSectionReader(f, 84, size-84), 1<<16)
		var rec [50]byte
		for i := int64(0); i < triangles; i++ {
			if i%stlCheckEvery == 0 && ctx.Err() != nil {
				return nil, nil, ctx.Err()
			}
			if _, err := io.ReadFull(r, rec[:]); err != nil {
				return nil, nil, usage("%s is truncated (triangle %d)", path, i)
			}
			for v := range 3 {
				var p [3]float64
				for c := range 3 {
					p[c] = float64(math.Float32frombits(binary.LittleEndian.Uint32(rec[12+12*v+4*c:])))
				}
				if !finite(p) {
					return nil, nil, malformed("triangle " + strconv.FormatInt(i, 10) + " has a coordinate that is not a finite number")
				}
				b.add(p)
			}
		}
		vertices = 3 * triangles
	} else {
		if !bytes.HasPrefix(bytes.TrimLeft(header[:n], " \t\r\n"), []byte("solid")) {
			return nil, nil, usage("%s is not an STL model (neither a binary STL of the size its header gives nor an ASCII one)", path)
		}
		// An ASCII STL is solid … endsolid blocks of facet … endfacet
		// records of three vertices each. A record is counted once it is
		// complete, and a file that stops inside one is refused: a
		// truncated file must not pass for a smaller model.
		sc := bufio.NewScanner(io.NewSectionReader(f, 0, size))
		sc.Buffer(make([]byte, 0, 1<<16), stlMaxLine)
		line := 0
		inSolid, inFacet := false, false
		var facet [][3]float64
		at := func() string { return "line " + strconv.Itoa(line) }
		for sc.Scan() {
			line++
			if line%stlCheckEvery == 0 && ctx.Err() != nil {
				return nil, nil, ctx.Err()
			}
			fields := strings.Fields(sc.Text())
			if len(fields) == 0 {
				continue
			}
			switch fields[0] {
			case "solid":
				if inSolid {
					return nil, nil, malformed(at() + " starts a solid inside a solid")
				}
				inSolid = true
			case "facet":
				if !inSolid || inFacet {
					return nil, nil, malformed(at() + " starts a facet outside a solid or inside a facet")
				}
				inFacet, facet = true, facet[:0]
			case "vertex":
				if !inFacet || len(facet) == 3 {
					return nil, nil, malformed(at() + " is a vertex outside a facet, or a facet's fourth")
				}
				if len(fields) != 4 {
					return nil, nil, malformed(at() + " is a vertex without 3 coordinates")
				}
				var p [3]float64
				for c := range 3 {
					v, err := strconv.ParseFloat(fields[c+1], 64)
					if err != nil {
						return nil, nil, malformed(at() + " has a coordinate that is not a number")
					}
					p[c] = v
				}
				if !finite(p) {
					return nil, nil, malformed(at() + " has a coordinate that is not a finite number")
				}
				facet = append(facet, p)
			case "endfacet":
				if !inFacet || len(facet) != 3 {
					return nil, nil, malformed(at() + " ends a facet that does not have 3 vertices")
				}
				for _, p := range facet {
					b.add(p)
				}
				triangles++
				vertices += 3
				inFacet = false
			case "endsolid":
				if !inSolid || inFacet {
					return nil, nil, malformed(at() + " ends a solid inside a facet or outside a solid")
				}
				inSolid = false
			}
		}
		if err := sc.Err(); err != nil {
			return nil, nil, malformed("a line is longer than " + strconv.Itoa(stlMaxLine) + " bytes, or it cannot be read")
		}
		if inSolid || inFacet {
			return nil, nil, usage("%s is truncated (it ends inside a solid, without endsolid)", path)
		}
	}
	return unitless(abs, "stl", size, b, triangles, vertices, Textures{Count: ptr(0), Images: []Image{}})
}

func finite(p [3]float64) bool {
	for _, c := range p {
		if math.IsNaN(c) || math.IsInf(c, 0) {
			return false
		}
	}
	return true
}

// unitless reports a model whose format defines neither units nor an up
// axis (OBJ, STL): its box is in the file's own numbers.
func unitless(abs, format string, size int64, b box, triangles, vertices int64, textures Textures) (*ModelFacts, []output.Warning, error) {
	f := &ModelFacts{
		File:       FileFacts{Path: abs, Format: format, Bytes: size},
		Geometry:   Geometry{Triangles: triangles, Vertices: &vertices},
		Textures:   textures,
		Skins:      []Skin{},
		Joints:     ptr(0),
		Animations: []Animation{},
	}
	warnings := []output.Warning{}
	switch {
	case b.empty:
		warnings = append(warnings, output.Warning{Code: WarnNoGeometry, Message: "the file has no vertex, so there are no bounds"})
	case !b.finite():
		warnings = append(warnings, output.Warning{Code: WarnBoundsUnknown, Message: "the box's size is not a finite number; the bounds are unknown"})
	default:
		f.Bounds = b.bounds(-1, BoundsVertices)
	}
	return f, warnings, nil
}
