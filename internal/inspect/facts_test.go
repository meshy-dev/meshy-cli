package inspect

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// fixture builds a glTF whose accessors live in one binary buffer.
type fixture struct {
	bin       []byte
	views     []any
	accessors []any
	// buffers are appended after buffer 0, the one bin holds.
	buffers []any
	// binDeclared, when not 0, is the byteLength buffer 0 declares.
	binDeclared int
}

// view appends data as a buffer view and returns its index.
func (f *fixture) view(data []byte, stride int) int {
	for len(f.bin)%4 != 0 {
		f.bin = append(f.bin, 0)
	}
	v := map[string]any{"buffer": 0, "byteOffset": len(f.bin), "byteLength": len(data)}
	if stride > 0 {
		v["byteStride"] = stride
	}
	f.bin = append(f.bin, data...)
	f.views = append(f.views, v)
	return len(f.views) - 1
}

// accessor appends acc over a new view of data and returns its index.
func (f *fixture) accessor(acc map[string]any, data []byte, stride int) int {
	acc["bufferView"] = f.view(data, stride)
	f.accessors = append(f.accessors, acc)
	return len(f.accessors) - 1
}

func le(values ...any) []byte {
	var b bytes.Buffer
	for _, v := range values {
		binary.Write(&b, binary.LittleEndian, v)
	}
	return b.Bytes()
}

// points is a float VEC3 accessor of the points, with their min and max.
func (f *fixture) points(ps ...[3]float32) int {
	lo, hi := []float32{ps[0][0], ps[0][1], ps[0][2]}, []float32{ps[0][0], ps[0][1], ps[0][2]}
	var data []any
	for _, p := range ps {
		for i, c := range p {
			lo[i], hi[i] = min(lo[i], c), max(hi[i], c)
			data = append(data, c)
		}
	}
	return f.accessor(map[string]any{"componentType": 5126, "type": "VEC3", "count": len(ps), "min": lo, "max": hi}, le(data...), 0)
}

// doc completes the glTF JSON: asset, buffer, views and accessors.
func (f *fixture) doc(js map[string]any, uri string) map[string]any {
	js["asset"] = map[string]any{"version": "2.0"}
	buf := map[string]any{"byteLength": len(f.bin)}
	if f.binDeclared != 0 {
		buf["byteLength"] = f.binDeclared
	}
	if uri != "" {
		buf["uri"] = uri
	}
	js["buffers"] = append([]any{buf}, f.buffers...)
	js["bufferViews"] = f.views
	js["accessors"] = f.accessors
	return js
}

// glb is the binary glTF of js, with the buffer as its BIN chunk.
func (f *fixture) glb(js map[string]any) []byte {
	text, err := json.Marshal(f.doc(js, ""))
	if err != nil {
		panic(err)
	}
	for len(text)%4 != 0 {
		text = append(text, ' ')
	}
	bin := append([]byte{}, f.bin...)
	for len(bin)%4 != 0 {
		bin = append(bin, 0)
	}
	out := le([]byte("glTF"), uint32(2), uint32(20+len(text)+8+len(bin)), uint32(len(text)), []byte("JSON"))
	out = append(out, text...)
	out = append(out, le(uint32(len(bin)), []byte("BIN\x00"))...)
	return append(out, bin...)
}

// oneMesh is a scene of one node drawing mesh 0 with the given node
// properties.
func oneMesh(node map[string]any, prims ...map[string]any) map[string]any {
	node["mesh"] = 0
	ps := make([]any, len(prims))
	for i, p := range prims {
		ps[i] = p
	}
	return map[string]any{"scene": 0, "scenes": []any{map[string]any{"nodes": []any{0}}}, "nodes": []any{node}, "meshes": []any{map[string]any{"primitives": ps}}}
}

func pos(accessor int) map[string]any {
	return map[string]any{"attributes": map[string]any{"POSITION": accessor}}
}

func inspectFile(t *testing.T, name string, b []byte) (*ModelFacts, []output.Warning) {
	t.Helper()
	f, w, err := InspectModel(t.Context(), write(t, name, b), MaxModelJSON)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return f, w
}

func vec(x, y, z float64) Vec3 { return Vec3{x, y, z} }

func codes(ws []output.Warning) []string {
	out := []string{}
	for _, w := range ws {
		out = append(out, w.Code)
	}
	return out
}

func TestInspectGLBBoundsPlacesEveryVertex(t *testing.T) {
	// A triangle with its right angle at the origin.
	tri := [][3]float32{{0, 0, 0}, {1, 0, 0}, {0, 1, 0}}
	cases := map[string]struct {
		node, parent          map[string]any
		min, max, size, cntr  Vec3
		height, bottom        float64
		method                string
		draco, wantApproxWarn bool
	}{
		"translated and scaled": {
			node: map[string]any{"translation": []any{0, 1, 0}, "scale": []any{2, 2, 2}},
			min:  vec(0, 1, 0), max: vec(2, 3, 0), size: vec(2, 2, 0), cntr: vec(1, 2, 0), height: 2, bottom: 1, method: BoundsVertices,
		},
		// The parent's scale applies after the child's translation:
		// x = 3 × (x + 1).
		"child of a scaled parent": {
			parent: map[string]any{"scale": []any{3, 3, 3}},
			node:   map[string]any{"translation": []any{1, 0, 0}},
			min:    vec(3, 0, 0), max: vec(6, 3, 0), size: vec(3, 3, 0), cntr: vec(4.5, 1.5, 0), height: 3, bottom: 0, method: BoundsVertices,
		},
		"matrix": {
			node: map[string]any{"matrix": []any{1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1, 0, 3, -1, 2, 1}},
			min:  vec(3, -1, 2), max: vec(4, 0, 2), size: vec(1, 1, 0), cntr: vec(3.5, -0.5, 2), height: 1, bottom: -1, method: BoundsVertices,
		},
		// 45° about Z: the vertices reach y = 0.707107; the declared box's
		// corner (1, 1) would reach 1.414214.
		"rotated vertices": {
			node: map[string]any{"rotation": []any{0, 0, math.Sin(math.Pi / 8), math.Cos(math.Pi / 8)}},
			min:  vec(-0.707107, 0, 0), max: vec(0.707107, 0.707107, 0), size: vec(1.414214, 0.707107, 0), cntr: vec(0, 0.353553, 0),
			height: 0.707107, bottom: 0, method: BoundsVertices,
		},
		"rotated, positions compressed": {
			node:  map[string]any{"rotation": []any{0, 0, math.Sin(math.Pi / 8), math.Cos(math.Pi / 8)}},
			draco: true,
			min:   vec(-0.707107, 0, 0), max: vec(0.707107, 1.414214, 0), size: vec(1.414214, 1.414214, 0), cntr: vec(0, 0.707107, 0),
			height: 1.414214, bottom: 0, method: BoundsAccessor, wantApproxWarn: true,
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			var f fixture
			a := f.points(tri...)
			prim := pos(a)
			if c.draco {
				// The positions are only in the (undecoded) Draco stream.
				acc := f.accessors[a].(map[string]any)
				delete(acc, "bufferView")
				prim["extensions"] = map[string]any{"KHR_draco_mesh_compression": map[string]any{"bufferView": 0, "attributes": map[string]any{"POSITION": 0}}}
			}
			scene := oneMesh(c.node, prim)
			if c.parent != nil {
				c.parent["children"] = []any{1}
				scene["nodes"] = []any{c.parent, c.node}
			}
			got, warnings := inspectFile(t, "m.glb", f.glb(scene))
			b := got.Bounds
			if b == nil {
				t.Fatalf("bounds null, warnings %v", warnings)
			}
			if b.Min != c.min || b.Max != c.max || b.Size != c.size || b.Center != c.cntr || *b.Height != c.height || *b.Bottom != c.bottom || b.Method != c.method {
				t.Errorf("got %+v height %v bottom %v\nwant min %v max %v size %v center %v height %v bottom %v %s",
					*b, *b.Height, *b.Bottom, c.min, c.max, c.size, c.cntr, c.height, c.bottom, c.method)
			}
			if approx := strings.Contains(strings.Join(codes(warnings), ","), WarnBoundsApproximate); approx != c.wantApproxWarn {
				t.Errorf("warnings %v, want bounds_approximate %v", warnings, c.wantApproxWarn)
			}
		})
	}
}

func TestInspectGLBReadsPackedPositions(t *testing.T) {
	// Normalized shorts (KHR_mesh_quantization) interleaved with a 6-byte
	// normal: stride 12. 32767 is 1; -32767 and -32768 are both -1.
	var f fixture
	data := le(int16(-32768), int16(0), int16(16384), int16(0), int16(0), int16(0),
		int16(32767), int16(-32767), int16(0), int16(0), int16(0), int16(0))
	a := f.accessor(map[string]any{"componentType": 5122, "normalized": true, "type": "VEC3", "count": 2}, data, 12)
	got, _ := inspectFile(t, "m.glb", f.glb(oneMesh(map[string]any{"scale": []any{2, 2, 2}}, pos(a))))
	if got.Bounds == nil || got.Bounds.Min != vec(-2, -2, 0) || got.Bounds.Max != vec(2, 0, 1.000031) {
		t.Errorf("bounds %+v", got.Bounds)
	}
}

func TestInspectGLBBoundsHoldOnlyDrawnVertices(t *testing.T) {
	// A triangle standing on the ground, and a vertex no index references
	// at y = -8.
	build := func(indicesView func(f *fixture, data []byte) int, skinned bool) []byte {
		var f fixture
		a := f.points([3]float32{0, 0, 0}, [3]float32{1, 0, 0}, [3]float32{0, 1, 0}, [3]float32{0, -8, 0})
		f.accessors = append(f.accessors, map[string]any{"componentType": 5125, "type": "SCALAR", "count": 3,
			"bufferView": indicesView(&f, le([]uint32{0, 1, 2}))})
		prim := map[string]any{"indices": len(f.accessors) - 1, "attributes": map[string]any{"POSITION": a}}
		if !skinned {
			return f.glb(oneMesh(map[string]any{}, prim))
		}
		// Every vertex follows one joint at the origin, bound there.
		attributes := prim["attributes"].(map[string]any)
		attributes["JOINTS_0"] = f.accessor(map[string]any{"componentType": 5121, "type": "VEC4", "count": 4}, le(
			[]uint8{0, 0, 0, 0}, []uint8{0, 0, 0, 0}, []uint8{0, 0, 0, 0}, []uint8{0, 0, 0, 0}), 0)
		attributes["WEIGHTS_0"] = f.accessor(map[string]any{"componentType": 5126, "type": "VEC4", "count": 4}, le(
			[]float32{1, 0, 0, 0}, []float32{1, 0, 0, 0}, []float32{1, 0, 0, 0}, []float32{1, 0, 0, 0}), 0)
		ibm := f.accessor(map[string]any{"componentType": 5126, "type": "MAT4", "count": 1}, le(
			[]float32{1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1}), 0)
		return f.glb(map[string]any{
			"scene":  0,
			"scenes": []any{map[string]any{"nodes": []any{0, 1}}},
			"nodes":  []any{map[string]any{"mesh": 0, "skin": 0}, map[string]any{}},
			"skins":  []any{map[string]any{"joints": []any{1}, "inverseBindMatrices": ibm}},
			"meshes": []any{map[string]any{"primitives": []any{prim}}},
		})
	}
	read := func(f *fixture, data []byte) int { return f.view(data, 0) }
	cases := map[string]struct {
		indicesView    func(f *fixture, data []byte) int
		skinned        bool
		height, bottom float64
		method         string
	}{
		"indices read":          {read, false, 1, 0, BoundsVertices},
		"skinned, indices read": {read, true, 1, 0, BoundsVertices},
		// Indices that cannot be read: the declared box, which holds the
		// undrawn vertex too.
		"indices in a placeholder buffer": {func(f *fixture, data []byte) int {
			f.buffers = append(f.buffers, map[string]any{"byteLength": len(data),
				"extensions": map[string]any{"EXT_meshopt_compression": map[string]any{"fallback": true}}})
			f.views = append(f.views, map[string]any{"buffer": len(f.buffers), "byteLength": len(data),
				"extensions": map[string]any{"EXT_meshopt_compression": map[string]any{"buffer": 0, "byteLength": len(data), "byteStride": 4, "count": 3, "mode": "TRIANGLES"}}})
			return len(f.views) - 1
		}, false, 9, -8, BoundsAccessor},
	}
	for name, c := range cases {
		got, w := inspectFile(t, "m.glb", build(c.indicesView, c.skinned))
		if b := got.Bounds; b == nil || *b.Height != c.height || *b.Bottom != c.bottom || b.Method != c.method {
			t.Errorf("%s: bounds %s, warnings %v; want height %v bottom %v %s", name, jsonOf(t, b), w, c.height, c.bottom, c.method)
		}
	}
}

func TestInspectGLBReadsMeshoptFallbackData(t *testing.T) {
	// A meshopt view is read through its uncompressed data wherever a
	// buffer holds it, a buffer marked fallback included; a placeholder
	// buffer without data is not read.
	meshopt := map[string]any{"EXT_meshopt_compression": map[string]any{"buffer": 0, "byteLength": 36, "byteStride": 12, "count": 3, "mode": "ATTRIBUTES"}}
	fallback := map[string]any{"EXT_meshopt_compression": map[string]any{"fallback": true}}
	tri := [][3]float32{{0, 0, 0}, {1, 0, 0}, {0, 1, 0}}
	cases := map[string]struct {
		buffer map[string]any // the view's buffer, nil for buffer 0
		method string
	}{
		"data in buffer 0": {nil, BoundsVertices},
		"fallback buffer with data": {map[string]any{"byteLength": 36, "extensions": fallback,
			"uri": "data:application/octet-stream;base64," + base64.StdEncoding.EncodeToString(le(tri))}, BoundsVertices},
		"placeholder without data": {map[string]any{"byteLength": 36, "extensions": fallback}, BoundsAccessor},
	}
	for name, c := range cases {
		var f fixture
		a := f.points(tri...)
		view := f.views[f.accessors[a].(map[string]any)["bufferView"].(int)].(map[string]any)
		view["extensions"] = meshopt
		if c.buffer != nil {
			f.buffers = append(f.buffers, c.buffer)
			view["buffer"], view["byteOffset"] = 1, 0
		}
		// 45° about Z, so the declared box is larger than the vertices'.
		got, w := inspectFile(t, "m.glb", f.glb(oneMesh(map[string]any{"rotation": []any{0, 0, math.Sin(math.Pi / 8), math.Cos(math.Pi / 8)}}, pos(a))))
		if got.Bounds == nil || got.Bounds.Method != c.method {
			t.Errorf("%s: bounds %s, warnings %v; want %s", name, jsonOf(t, got.Bounds), w, c.method)
		}
	}
}

func TestInspectGLBBoundsSayWhatTheyLeaveOut(t *testing.T) {
	tri := [][3]float32{{0, 0, 0}, {1, 0, 0}, {0, 1, 0}}
	// Default morph weights that move the shape: the box is of the base
	// shape, and a warning says so; zero weights move nothing.
	for name, c := range map[string]struct {
		weights []any
		warned  bool
	}{"weights 0.5": {[]any{0.5}, true}, "weights 0": {[]any{0}, false}} {
		var f fixture
		a := f.points(tri...)
		js := oneMesh(map[string]any{}, pos(a))
		js["meshes"].([]any)[0].(map[string]any)["weights"] = c.weights
		got, warnings := inspectFile(t, "m.glb", f.glb(js))
		if got.Bounds == nil || got.Bounds.Max != vec(1, 1, 0) || (len(warnings) == 1 && warnings[0].Code == WarnBoundsApproximate) != c.warned || len(warnings) > 1 {
			t.Errorf("%s: bounds %s, warnings %v", name, jsonOf(t, got.Bounds), warnings)
		}
	}
	// Quantized positions that cannot be read: the declared min and max
	// are stored as integers and normalized before they are placed.
	var f fixture
	a := f.accessor(map[string]any{"componentType": 5122, "normalized": true, "type": "VEC3", "count": 3,
		"min": []any{-32767, 0, 0}, "max": []any{32767, 16384, 0}}, le([]int16{0, 0, 0, 0, 0, 0, 0, 0, 0}), 0)
	delete(f.accessors[a].(map[string]any), "bufferView")
	got, _ := inspectFile(t, "m.glb", f.glb(oneMesh(map[string]any{}, pos(a))))
	if b := got.Bounds; b == nil || b.Method != BoundsAccessor || b.Min != vec(-1, 0, 0) || b.Max != vec(1, 0.500015, 0) {
		t.Errorf("quantized declared box: %s", jsonOf(t, b))
	}
}

func TestInspectGLBByteRanges(t *testing.T) {
	// A byte offset past 2 GiB, or one that is not a whole non-negative
	// number, is read as it is, never as 0 or rounded: the positions are
	// then not read, and the declared box is used. The view holds more
	// than the accessor, so an offset moved by a few bytes still fits.
	tri := [][3]float32{{0, 0, 0}, {1, 0, 0}, {0, 1, 0}}
	for len(tri) < 4097 {
		tri = append(tri, [3]float32{0, 0, 0})
	}
	cases := map[string]struct {
		set func(view, acc map[string]any)
		why string // in the warning; "" when the positions are read
	}{
		"as written":                 {func(view, acc map[string]any) {}, ""},
		"accessor offset past 2 GiB": {func(view, acc map[string]any) { acc["byteOffset"] = 1 << 31 }, "does not fit its buffer view"},
		"accessor offset negative":   {func(view, acc map[string]any) { acc["byteOffset"] = -4 }, "invalid byteOffset"},
		"accessor offset fractional": {func(view, acc map[string]any) { acc["byteOffset"] = 4.5 }, "invalid byteOffset"},
		"view offset past 2 GiB":     {func(view, acc map[string]any) { view["byteOffset"] = 1 << 31 }, "does not fit buffer 0"},
		// 4,096 strides of 2^52 bytes wrap around an int64.
		"view stride past 252":    {func(view, acc map[string]any) { view["byteStride"] = 1 << 52 }, "is malformed"},
		"view without byteLength": {func(view, acc map[string]any) { delete(view, "byteLength") }, "does not fit its buffer view"},
		"view stride 0":           {func(view, acc map[string]any) { view["byteStride"] = 0 }, "is malformed"},
		"view stride 14":          {func(view, acc map[string]any) { view["byteStride"] = 14 }, "is malformed"},
	}
	for name, c := range cases {
		var f fixture
		a := f.points(tri...)
		acc := f.accessors[a].(map[string]any)
		c.set(f.views[acc["bufferView"].(int)].(map[string]any), acc)
		if name != "view stride past 252" {
			acc["count"] = 3
		}
		got, w := inspectFile(t, "m.glb", f.glb(oneMesh(map[string]any{}, pos(a))))
		method := BoundsVertices
		if c.why != "" {
			method = BoundsAccessor
		}
		if b := got.Bounds; b == nil || b.Method != method || b.Max != vec(1, 1, 0) ||
			c.why != "" && (len(w) != 1 || !strings.Contains(w[0].Message, c.why)) {
			t.Errorf("%s: bounds %s, warnings %v; want %s (%s)", name, jsonOf(t, b), w, method, c.why)
		}
	}
	// A buffer is read only to the length it declares, even when its data
	// holds more, and one that declares none is not read.
	for name, c := range map[string]struct {
		buffer map[string]any
		why    string
	}{
		"declares 24 of 36 bytes": {map[string]any{"byteLength": 24}, "does not fit buffer 1"},
		"declares no byteLength":  {map[string]any{}, "has no valid byteLength"},
		"GLB BIN declares 24":     {nil, "does not fit buffer 0"},
	} {
		var f fixture
		a := f.points(tri[:3]...)
		view := f.views[f.accessors[a].(map[string]any)["bufferView"].(int)].(map[string]any)
		if c.buffer == nil {
			f.binDeclared = 24
		} else {
			c.buffer["uri"] = "data:application/octet-stream;base64," + base64.StdEncoding.EncodeToString(le(tri[:3]))
			f.buffers = append(f.buffers, c.buffer)
			view["buffer"], view["byteOffset"] = 1, 0
		}
		got, w := inspectFile(t, "m.glb", f.glb(oneMesh(map[string]any{}, pos(a))))
		if b := got.Bounds; b == nil || b.Method != BoundsAccessor || len(w) != 1 || !strings.Contains(w[0].Message, c.why) {
			t.Errorf("%s: bounds %s, warnings %v; want accessor bounds (%s)", name, jsonOf(t, b), w, c.why)
		}
	}
}

func TestInspectGLBSkinsPoseTheMesh(t *testing.T) {
	// Joint 0 at (1, 0, 0); joint 1 its child, bound at (1, 1, 0). The
	// inverse bind matrices undo each joint's bind position. Vertex 0
	// follows joint 0, vertex 1 joint 1, and vertex 2 (3, 1, 0) is 1/4
	// joint 0 and 3/4 joint 1.
	build := func(joint1 []any) []byte {
		var f fixture
		a := f.points([3]float32{0, 0, 0}, [3]float32{0, 1, 0}, [3]float32{3, 1, 0})
		joints := f.accessor(map[string]any{"componentType": 5121, "type": "VEC4", "count": 3}, le(
			[]uint8{0, 0, 0, 0}, []uint8{1, 0, 0, 0}, []uint8{0, 1, 0, 0}), 0)
		weights := f.accessor(map[string]any{"componentType": 5126, "type": "VEC4", "count": 3}, le(
			[]float32{1, 0, 0, 0}, []float32{1, 0, 0, 0}, []float32{0.25, 0.75, 0, 0}), 0)
		ibm := f.accessor(map[string]any{"componentType": 5126, "type": "MAT4", "count": 2}, le(
			[]float32{1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1, 0, -1, 0, 0, 1},
			[]float32{1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1, 0, -1, -1, 0, 1}), 0)
		prim := map[string]any{"attributes": map[string]any{"POSITION": a, "JOINTS_0": joints, "WEIGHTS_0": weights}}
		return f.glb(map[string]any{
			"scene":  0,
			"scenes": []any{map[string]any{"nodes": []any{0, 1}}},
			// The skinned mesh's own node transform is ignored.
			"nodes": []any{
				map[string]any{"mesh": 0, "skin": 0, "translation": []any{5, 5, 5}},
				map[string]any{"translation": []any{1, 0, 0}, "children": []any{2}},
				map[string]any{"translation": joint1},
			},
			"skins":  []any{map[string]any{"name": "Armature", "joints": []any{1, 2}, "inverseBindMatrices": ibm}},
			"meshes": []any{map[string]any{"primitives": []any{prim}}},
		})
	}
	cases := map[string]struct {
		joint1   []any
		min, max Vec3
	}{
		"stored pose is the bind pose": {[]any{0, 1, 0}, vec(0, 0, 0), vec(3, 1, 0)},
		// Joint 1 moved by (2, 1, 0): vertex 1 to (2, 2, 0), vertex 2 to
		// 1/4 (3, 1, 0) + 3/4 (5, 2, 0) = (4.5, 1.75, 0).
		"stored pose moves joint 1": {[]any{2, 2, 0}, vec(0, 0, 0), vec(4.5, 2, 0)},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			got, w := inspectFile(t, "m.glb", build(c.joint1))
			if got.Bounds == nil || got.Bounds.Min != c.min || got.Bounds.Max != c.max || got.Bounds.Method != BoundsVertices {
				t.Errorf("bounds %+v, warnings %v; want %v..%v", got.Bounds, w, c.min, c.max)
			}
			if len(got.Skins) != 1 || *got.Skins[0].Name != "Armature" || *got.Skins[0].Joints != 2 || *got.Joints != 2 {
				t.Errorf("skins %s joints %v", jsonOf(t, got.Skins), got.Joints)
			}
		})
	}
}

func TestInspectGLBCounts(t *testing.T) {
	var f fixture
	a := f.points([3]float32{0, 0, 0}, [3]float32{1, 0, 0}, [3]float32{0, 1, 0}, [3]float32{1, 1, 0})
	idx := f.accessor(map[string]any{"componentType": 5123, "type": "SCALAR", "count": 6}, le([]uint16{0, 1, 2, 1, 3, 2}), 0)
	prim := map[string]any{"indices": idx, "attributes": map[string]any{"POSITION": a}}
	js := map[string]any{
		"scene":  0,
		"scenes": []any{map[string]any{"nodes": []any{0, 1}}},
		"nodes":  []any{map[string]any{"mesh": 0}, map[string]any{"mesh": 0, "translation": []any{3, 0, 0}}},
		"meshes": []any{map[string]any{"primitives": []any{prim, prim}}, map[string]any{"primitives": []any{prim}}},
	}
	got, _ := inspectFile(t, "m.glb", f.glb(js))
	// Mesh 0 (two primitives of 2 triangles and 4 vertices) drawn twice;
	// mesh 1 is not drawn.
	g := got.Geometry
	if g.Triangles != 8 || *g.Vertices != 16 || *g.Meshes != 2 || *g.MeshInstances != 2 || *g.Primitives != 4 {
		t.Errorf("geometry %+v vertices %d meshes %d instances %d primitives %d", g, *g.Vertices, *g.Meshes, *g.MeshInstances, *g.Primitives)
	}
	if got.Bounds.Max != vec(4, 1, 0) || *got.Units != "m" || *got.UpAxis != "+y" || got.File.Format != "glb" || got.File.Bytes != int64(len(f.glb(js))) {
		t.Errorf("facts %+v bounds %+v", got, got.Bounds)
	}
}

func TestInspectGLTFReadsFilesBesideIt(t *testing.T) {
	dir := t.TempDir()
	var f fixture
	a := f.points([3]float32{0, 0, 0}, [3]float32{0, 2, 0}, [3]float32{1, 0, 0})
	if err := os.MkdirAll(filepath.Join(dir, "tex"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string][]byte{"buf.bin": f.bin, "tex/base color.png": pngOf(t, 300, 200)} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	js := oneMesh(map[string]any{}, pos(a))
	js["images"] = []any{
		map[string]any{"uri": "tex/base%20color.png", "name": "base"},
		map[string]any{"uri": "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngOf(t, 16, 64))},
		map[string]any{"uri": "tex/missing.png"},
	}
	text, _ := json.Marshal(f.doc(js, "buf.bin"))
	p := filepath.Join(dir, "m.gltf")
	if err := os.WriteFile(p, text, 0o644); err != nil {
		t.Fatal(err)
	}
	got, warnings, err := InspectModel(t.Context(), p, MaxModelJSON)
	if err != nil {
		t.Fatal(err)
	}
	if got.File.Format != "gltf" || got.Bounds == nil || got.Bounds.Max != vec(1, 2, 0) {
		t.Errorf("format %s bounds %+v warnings %v", got.File.Format, got.Bounds, warnings)
	}
	im := got.Textures.Images
	if *got.Textures.Count != 3 || len(im) != 3 ||
		*im[0].Width != 300 || *im[0].Height != 200 || *im[0].Name != "base" || im[0].Location != ImageFile || *im[0].URI != "tex/base%20color.png" ||
		*im[1].Width != 16 || *im[1].Height != 64 || im[1].Location != ImageDataURI || im[1].URI != nil ||
		im[2].Width != nil || im[2].Bytes != nil {
		t.Errorf("images %s", jsonOf(t, im))
	}
	// One image is missing, so the largest side is unknown, not 300.
	if got.Textures.MaxDimension != nil || strings.Join(codes(warnings), ",") != WarnImageUnmeasured || !strings.Contains(warnings[0].Message, "image 2: cannot open tex/missing.png (ENOENT)") {
		t.Errorf("max %v warnings %v", got.Textures.MaxDimension, warnings)
	}
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func pngOf(t *testing.T, w, h int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestImageSize(t *testing.T) {
	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, image.NewGray(image.Rect(0, 0, 640, 480)), nil); err != nil {
		t.Fatal(err)
	}
	// An APP1 segment before the frame header is skipped by its length.
	exif := append([]byte{0xff, 0xd8, 0xff, 0xe1, 0x00, 0x08}, []byte("Exif\x00\x00")...)
	jpgWithApp1 := append(exif, jpg.Bytes()[2:]...)
	// Identifier, then vkFormat, typeSize, pixelWidth, pixelHeight and the
	// rest of the 80-byte header and index.
	ktx2 := append(append([]byte("\xabKTX 20\xbb\r\n\x1a\n"), le(uint32(37), uint32(1), uint32(512), uint32(128))...), make([]byte, 52)...)
	riff := func(chunk string, body []byte) []byte {
		b := le([]byte("RIFF"), uint32(4+8+len(body)), []byte("WEBP"), []byte(chunk), uint32(len(body)))
		return append(b, append(body, make([]byte, 16)...)...)
	}
	cases := map[string]struct {
		b      []byte
		format string
		w, h   int
	}{
		"png":           {pngOf(t, 4096, 2048), "png", 4096, 2048},
		"jpeg":          {jpg.Bytes(), "jpeg", 640, 480},
		"jpeg app1":     {jpgWithApp1, "jpeg", 640, 480},
		"webp lossy":    {riff("VP8 ", append([]byte{0, 0, 0, 0x9d, 0x01, 0x2a}, le(uint16(1024), uint16(512))...)), "webp", 1024, 512},
		"webp lossless": {riff("VP8L", append([]byte{0x2f}, le(uint32((2048-1)|(256-1)<<14))...)), "webp", 2048, 256},
		"webp extended": {riff("VP8X", []byte{0, 0, 0, 0, 0xff, 0x0f, 0, 0xff, 0x07, 0}), "webp", 4096, 2048},
		"ktx2":          {ktx2, "ktx2", 512, 128},
		"gif":           {[]byte("GIF89a\x10\x00\x10\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00"), "", 0, 0},
		"truncated":     {pngOf(t, 8, 8)[:20], "", 0, 0},
		"jpeg no sof":   {[]byte{0xff, 0xd8, 0xff, 0xda, 0, 2, 0, 0}, "", 0, 0},
		// Headers that are not all there: the sides may be in the bytes,
		// but nothing says they are a whole header.
		"png cut in its IHDR":    {pngOf(t, 3, 2)[:24], "", 0, 0},
		"png without IHDR's CRC": {pngOf(t, 3, 2)[:29], "", 0, 0},
		"ktx2 without its index": {ktx2[:48], "", 0, 0},
		"webp chunk too short": {append(le([]byte("RIFF"), uint32(4+8+5), []byte("WEBP"), []byte("VP8L"), uint32(2)),
			append([]byte{0x2f}, le(uint32((2048-1)|(256-1)<<14))...)...), "", 0, 0},
		"jpeg sof cut":                    {[]byte{0xff, 0xd8, 0xff, 0xc0, 0x00, 0x11, 0x08, 0x01, 0xe0, 0x02, 0x80, 0x03}, "", 0, 0},
		"jpeg sof without its components": {[]byte{0xff, 0xd8, 0xff, 0xc0, 0x00, 0x08, 0x08, 0x01, 0xe0, 0x02, 0x80, 0x03, 0, 0}, "", 0, 0},
		"webp riff ends before its chunk": {append(le([]byte("RIFF"), uint32(4), []byte("WEBP"), []byte("VP8X"), uint32(10)),
			0, 0, 0, 0, 0xff, 0x0f, 0, 0xff, 0x07, 0, 0, 0), "", 0, 0},
		"jpeg sof too short": {[]byte{0xff, 0xd8, 0xff, 0xc0, 0x00, 0x05, 0x08, 0x01, 0xe0, 0x02, 0x80, 0x03, 0, 0, 0, 0}, "", 0, 0},
	}
	for name, c := range cases {
		format, w, h, ok := imageSize(bytes.NewReader(c.b), int64(len(c.b)))
		if ok != (c.format != "") || format != c.format || w != c.w || h != c.h {
			t.Errorf("%s: got %q %dx%d %v, want %q %dx%d", name, format, w, h, ok, c.format, c.w, c.h)
		}
	}
}

func TestInspectGLBEmbeddedImagesAndAnimations(t *testing.T) {
	var f fixture
	a := f.points([3]float32{0, 0, 0}, [3]float32{0, 1, 0}, [3]float32{1, 0, 0})
	imgView := f.view(pngOf(t, 1024, 2048), 0)
	unknownView := f.view([]byte("not an image at all, not at all"), 0)
	withMax := f.accessor(map[string]any{"componentType": 5126, "type": "SCALAR", "count": 3, "min": []any{0}, "max": []any{2.5}}, le([]float32{0, 1, 99}), 0)
	withoutMax := f.accessor(map[string]any{"componentType": 5126, "type": "SCALAR", "count": 3}, le([]float32{0.5, 1.25, 0.75}), 0)
	js := oneMesh(map[string]any{}, pos(a))
	js["images"] = []any{
		map[string]any{"bufferView": imgView, "mimeType": "image/png"},
		map[string]any{"bufferView": unknownView, "mimeType": "image/jpeg"},
	}
	js["animations"] = []any{
		// The declared max is the duration, whatever the data says.
		map[string]any{"name": "Walk", "channels": []any{map[string]any{"sampler": 0}, map[string]any{"sampler": 1}}, "samplers": []any{map[string]any{"input": withMax}, map[string]any{"input": withoutMax}}},
		// Sampler 1 is longer, but no channel plays it.
		map[string]any{"name": "Run", "channels": []any{map[string]any{"sampler": 0}}, "samplers": []any{map[string]any{"input": withoutMax}, map[string]any{"input": withMax}}},
		map[string]any{"channels": []any{map[string]any{"sampler": 0}}, "samplers": []any{map[string]any{"input": 99}}},
	}
	got, warnings := inspectFile(t, "m.glb", f.glb(js))
	im := got.Textures.Images
	if len(im) != 2 || *im[0].Format != "png" || *im[0].Width != 1024 || *im[0].Height != 2048 || im[0].Location != ImageEmbedded || *im[0].Bytes != int64(len(pngOf(t, 1024, 2048))) ||
		*im[1].MimeType != "image/jpeg" || im[1].Format != nil || got.Textures.MaxDimension != nil {
		t.Errorf("images %s max %v", jsonOf(t, im), got.Textures.MaxDimension)
	}
	an := got.Animations
	if len(an) != 3 || *an[0].Name != "Walk" || *an[0].DurationS != 2.5 || *an[0].Channels != 2 ||
		*an[1].Name != "Run" || *an[1].DurationS != 1.25 || an[2].Name != nil || an[2].DurationS != nil {
		t.Errorf("animations %s", jsonOf(t, an))
	}
	if got := strings.Join(codes(warnings), ","); got != WarnImageUnmeasured+","+WarnDurationUnknown {
		t.Errorf("warnings %v", warnings)
	}
}

func TestInspectGLBUnmeasurable(t *testing.T) {
	cases := map[string]struct {
		build   func(f *fixture) map[string]any
		warning string
	}{
		"no mesh": {func(f *fixture) map[string]any { return map[string]any{"scenes": []any{map[string]any{}}} }, WarnNoGeometry},
		"gpu instancing": {func(f *fixture) map[string]any {
			return oneMesh(map[string]any{"extensions": map[string]any{"EXT_mesh_gpu_instancing": map[string]any{}}}, pos(f.points([3]float32{})))
		}, WarnBoundsUnknown},
		"compressed and no declared bounds": {func(f *fixture) map[string]any {
			a := f.points([3]float32{})
			acc := f.accessors[a].(map[string]any)
			delete(acc, "bufferView")
			delete(acc, "min")
			return oneMesh(map[string]any{}, pos(a))
		}, WarnBoundsUnknown},
		"bad rotation": {func(f *fixture) map[string]any {
			return oneMesh(map[string]any{"rotation": []any{0, 0, 1}}, pos(f.points([3]float32{})))
		}, WarnBoundsUnknown},
		"not finite": {func(f *fixture) map[string]any {
			a := f.points([3]float32{float32(math.NaN()), 0, 0})
			acc := f.accessors[a].(map[string]any)
			delete(acc, "min") // JSON has no NaN
			delete(acc, "max")
			return oneMesh(map[string]any{}, pos(a))
		}, WarnBoundsUnknown},
	}
	for name, c := range cases {
		var f fixture
		got, warnings := inspectFile(t, "m.glb", f.glb(c.build(&f)))
		if got.Bounds != nil || len(warnings) != 1 || warnings[0].Code != c.warning {
			t.Errorf("%s: bounds %+v warnings %v, want null and %s", name, got.Bounds, warnings, c.warning)
		}
		if _, err := json.Marshal(got); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestInspectGLBInvalidRigClipsAndImages(t *testing.T) {
	// A list that is not one, a skin without nodes for joints and a clip
	// without channels are unknown, not none: their counts are null with a
	// warning, and the rest of the model is measured.
	valid := map[string]any{"joints": []any{0}}
	cases := map[string]struct {
		skins, animations, images any
		check                     func(f *ModelFacts) bool
		warning                   string
	}{
		"skins not a list": {"x", nil, nil, func(f *ModelFacts) bool { return f.Skins == nil && f.Joints == nil }, WarnJointsUnknown},
		"skins without joints": {[]any{valid, map[string]any{}, map[string]any{"joints": []any{}}}, nil, nil, func(f *ModelFacts) bool {
			return len(f.Skins) == 3 && *f.Skins[0].Joints == 1 && f.Skins[1].Joints == nil && f.Skins[2].Joints == nil && f.Joints == nil
		}, WarnJointsUnknown},
		"joint that is no node": {[]any{map[string]any{"joints": []any{0, 7}}}, nil, nil, func(f *ModelFacts) bool {
			return len(f.Skins) == 1 && f.Skins[0].Joints == nil && f.Joints == nil
		}, WarnJointsUnknown},
		// Node 1 is null in this file.
		"joint on a null node": {[]any{map[string]any{"joints": []any{1}}}, nil, nil, func(f *ModelFacts) bool {
			return f.Skins[0].Joints == nil && f.Joints == nil
		}, WarnJointsUnknown},
		"joint listed twice": {[]any{map[string]any{"joints": []any{0, 0}}}, nil, nil, func(f *ModelFacts) bool {
			return f.Skins[0].Joints == nil && f.Joints == nil
		}, WarnJointsUnknown},
		"channel that is no object": {nil, []any{map[string]any{"channels": []any{nil}}}, nil, func(f *ModelFacts) bool {
			return f.Animations[0].Channels == nil && f.Animations[0].DurationS == nil
		}, WarnDurationUnknown},
		"image that is no object": {nil, nil, []any{nil}, func(f *ModelFacts) bool {
			return f.Textures.Count == nil && f.Textures.MaxDimension == nil && len(f.Textures.Images) == 1
		}, WarnImageUnmeasured},
		"animations not a list": {nil, map[string]any{}, nil, func(f *ModelFacts) bool { return f.Animations == nil }, WarnDurationUnknown},
		"clip without channels": {nil, []any{map[string]any{"name": "Idle"}}, nil, func(f *ModelFacts) bool {
			return len(f.Animations) == 1 && *f.Animations[0].Name == "Idle" && f.Animations[0].Channels == nil && f.Animations[0].DurationS == nil
		}, WarnDurationUnknown},
		"images not a list": {nil, nil, 5, func(f *ModelFacts) bool {
			return f.Textures.Count == nil && f.Textures.MaxDimension == nil && len(f.Textures.Images) == 0
		}, WarnImageUnmeasured},
	}
	for name, c := range cases {
		var f fixture
		js := oneMesh(map[string]any{}, pos(f.points([3]float32{0, 0, 0}, [3]float32{0, 1, 0}, [3]float32{1, 0, 0})))
		js["nodes"] = append(js["nodes"].([]any), nil)
		for key, v := range map[string]any{"skins": c.skins, "animations": c.animations, "images": c.images} {
			if v != nil {
				js[key] = v
			}
		}
		got, warnings := inspectFile(t, "m.glb", f.glb(js))
		if !c.check(got) || len(warnings) == 0 || warnings[0].Code != c.warning || got.Bounds == nil || *got.Bounds.Height != 1 {
			t.Errorf("%s: %s, warnings %v; want %s", name, jsonOf(t, got), warnings, c.warning)
		}
	}
}

func TestInspectGLBClipTimes(t *testing.T) {
	// A clip lasts until its last keyframe; a sampler whose times are none
	// or negative gives no duration, and a single keyframe at 0 lasts 0 s.
	for name, c := range map[string]struct {
		times map[string]any
		data  []float32
		want  *float64
	}{
		"declared 0":        {map[string]any{"count": 1, "max": []any{0}}, []float32{0}, ptr(0.0)},
		"no keyframes":      {map[string]any{"count": 0}, nil, nil},
		"declared negative": {map[string]any{"count": 2, "max": []any{-1}}, []float32{-2, -1}, nil},
		"read negative":     {map[string]any{"count": 2}, []float32{-2, -1}, nil},
		// The declared max is the duration only when the declared min
		// starts at 0 or later, and the times are floats.
		"declared from 0":  {map[string]any{"count": 2, "min": []any{0}, "max": []any{0.5}}, []float32{0, 9}, ptr(0.5)},
		"declared from -1": {map[string]any{"count": 2, "min": []any{-1}, "max": []any{2}}, []float32{-1, 2}, nil},
		"max without min":  {map[string]any{"count": 2, "max": []any{0.5}}, []float32{0, 9}, ptr(9.0)},
		"integer times":    {map[string]any{"count": 2, "componentType": 5123, "min": []any{0}, "max": []any{2}}, nil, nil},
		"times not scalar": {map[string]any{"count": 1, "type": "VEC2", "min": []any{0}, "max": []any{1}}, []float32{0, 1}, nil},
		"max below min":    {map[string]any{"count": 2, "min": []any{1}, "max": []any{0.5}}, []float32{1, 2}, nil},
	} {
		var f fixture
		js := oneMesh(map[string]any{}, pos(f.points([3]float32{0, 0, 0}, [3]float32{0, 1, 0}, [3]float32{1, 0, 0})))
		if c.times["componentType"] == nil {
			c.times["componentType"] = 5126
		}
		if c.times["type"] == nil {
			c.times["type"] = "SCALAR"
		}
		data := le(c.data)
		if c.data == nil && c.times["componentType"] == 5123 {
			data = le([]uint16{0, 2})
		}
		input := f.accessor(c.times, data, 0)
		js["animations"] = []any{map[string]any{"channels": []any{map[string]any{"sampler": 0}}, "samplers": []any{map[string]any{"input": input}}}}
		got, warnings := inspectFile(t, "m.glb", f.glb(js))
		d := got.Animations[0].DurationS
		if (d == nil) != (c.want == nil) || d != nil && *d != *c.want || (c.want == nil) != (len(warnings) == 1) {
			t.Errorf("%s: animations %s warnings %v", name, jsonOf(t, got.Animations), warnings)
		}
	}
}

func TestInspectModelRefuses(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]struct {
		name    string
		b       []byte
		message string
	}{
		"fbx":           {"m.fbx", []byte("Kaydara FBX Binary"), "FBX files are not supported; inspect model reads .glb, .gltf, .obj and .stl"},
		"unknown":       {"m.dat", []byte("hello"), "not a model inspect model reads"},
		"malformed glb": {"m.glb", glb(`{"scenes":[{"nodes":[0]}],"nodes":[{"children":[0]}]}`), "m.glb is malformed (node 0 is reached twice)"},
		"not a glb":     {"m.glb", []byte("v 0 0 0\n"), "is not a .glb or .gltf model"},
		"bad stl":       {"m.stl", []byte("not an stl"), "is not an STL model"},
		"bad obj":       {"m.obj", []byte("v 0 x 0\n"), "m.obj is malformed (non-finite or unparseable coordinate 'x' in v line 1)"},
		"stl nan":       {"m.stl", []byte("solid x\nfacet normal 0 0 0\nvertex nan 0 0\n"), "has a coordinate that is not a finite number"},
		// An ASCII STL that stops early is not a smaller model.
		"stl cut in a facet":   {"m.stl", []byte("solid x\nfacet normal 0 0 1\nouter loop\nvertex 0 0 0\nvertex 1 0 0\n"), "m.stl is truncated"},
		"stl without endsolid": {"m.stl", []byte("solid x\nfacet normal 0 0 1\nouter loop\nvertex 0 0 0\nvertex 1 0 0\nvertex 0 1 0\nendloop\nendfacet\n"), "m.stl is truncated"},
		"stl two-vertex facet": {"m.stl", []byte("solid x\nfacet normal 0 0 1\nouter loop\nvertex 0 0 0\nvertex 1 0 0\nendloop\nendfacet\nendsolid x\n"), "ends a facet that does not have 3 vertices"},
		// inspect faces floors a fractional count and judges the rest;
		// inspect model refuses it.
		"fractional count": {"m.glb", glb(`{"meshes":[{"primitives":[{"indices":0}]}],"accessors":[{"count":3.5}]}`), "m.glb is malformed (mesh 0 has a primitive whose accessor count is not a whole number)"},
		"negative count":   {"m.glb", glb(`{"meshes":[{"primitives":[{"attributes":{"POSITION":0}}]}],"accessors":[{"count":-3}]}`), "is not a whole number"},
	}
	for name, c := range cases {
		p := filepath.Join(dir, c.name)
		if err := os.WriteFile(p, c.b, 0o644); err != nil {
			t.Fatal(err)
		}
		_, _, err := InspectModel(t.Context(), p, MaxModelJSON)
		var e *output.Error
		if !errors.As(err, &e) || e.Code != output.CodeUsage || !strings.Contains(e.Message, c.message) || strings.HasPrefix(e.Message, "--model") {
			t.Errorf("%s: got %v, want a usage error containing %q", name, err, c.message)
		}
	}
	for name, p := range map[string]string{"missing": filepath.Join(dir, "none.stl"), "missing, no extension": filepath.Join(dir, "none"), "directory": dir} {
		_, _, err := InspectModel(t.Context(), p, MaxModelJSON)
		var e *output.Error
		if !errors.As(err, &e) || e.Code != output.CodeUsage || !(strings.Contains(e.Message, "ENOENT") || strings.Contains(e.Message, "not a regular file")) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A .glb by its magic, whatever its name says.
	var f fixture
	got, _ := inspectFile(t, "model.bin", f.glb(oneMesh(map[string]any{}, pos(f.points([3]float32{1, 2, 3})))))
	if got.File.Format != "glb" || got.Bounds.Max != vec(1, 2, 3) {
		t.Errorf("glb named .bin: %+v", got)
	}
}

func TestInspectSTL(t *testing.T) {
	binary := func(header string, tris ...[9]float32) []byte {
		b := make([]byte, 80)
		copy(b, header)
		b = append(b, le(uint32(len(tris)))...)
		for _, tri := range tris {
			b = append(b, le([3]float32{}, tri, uint16(0))...)
		}
		return b
	}
	tri := [9]float32{0, 0, 0, 10, 0, 0, 0, 20, 5}
	ascii := "solid cube\n facet normal 0 0 1\n  outer loop\n   vertex 0 0 0\n   vertex 10 0 0\n   vertex 0 20 5\n  endloop\n endfacet\nendsolid cube\n"
	cases := map[string][]byte{
		"binary": binary("meshy", tri),
		// Some exporters start a binary STL with "solid" too.
		"binary starting with solid": binary("solid exported", tri),
		"ascii":                      []byte(ascii),
	}
	for name, b := range cases {
		got, warnings := inspectFile(t, "m.stl", b)
		if got.File.Format != "stl" || got.Units != nil || got.UpAxis != nil || got.Bounds == nil ||
			got.Bounds.Max != vec(10, 20, 5) || got.Bounds.Height != nil || got.Bounds.Bottom != nil ||
			got.Geometry.Triangles != 1 || *got.Geometry.Vertices != 3 || got.Geometry.Meshes != nil || len(warnings) != 0 {
			t.Errorf("%s: %s %v", name, jsonOf(t, got), warnings)
		}
	}
	if _, _, err := InspectModel(t.Context(), write(t, "short.stl", binary("meshy", tri, tri)[:150]), MaxModelJSON); err == nil {
		t.Error("a truncated binary STL was read")
	}
}

func TestInspectOBJ(t *testing.T) {
	dir := t.TempDir()
	for name, b := range map[string][]byte{
		"m.obj":          []byte("mtllib m.mtl\nv 0 0 0\nv 2 0 0\nv 2 3 0\nv 0 3 1\nf 1 2 3 4\nf 1 2 3 # one triangle\n"),
		"two.obj":        []byte("mtllib m.mtl\nmtllib gone.mtl\nv 0 0 0\n"),
		"m.mtl":          []byte("newmtl a\nmap_Kd tex/albedo.png\nmap_Bump missing.png\n"),
		"tex/albedo.png": pngOf(t, 512, 256),
	} {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, warnings, err := InspectModel(t.Context(), filepath.Join(dir, "m.obj"), MaxModelJSON)
	if err != nil {
		t.Fatal(err)
	}
	if got.File.Format != "obj" || got.Units != nil || got.Bounds.Min != vec(0, 0, 0) || got.Bounds.Max != vec(2, 3, 1) ||
		got.Geometry.Triangles != 3 || *got.Geometry.Vertices != 4 {
		t.Errorf("%s", jsonOf(t, got))
	}
	im := got.Textures.Images
	if *got.Textures.Count != 2 || *im[0].URI != "tex/albedo.png" || *im[0].Width != 512 || *im[0].Height != 256 ||
		*im[1].URI != "missing.png" || im[1].Width != nil || got.Textures.MaxDimension != nil {
		t.Errorf("textures %s", jsonOf(t, got.Textures))
	}
	if c := codes(warnings); len(c) != 1 || c[0] != "material_dependency_missing" {
		t.Errorf("warnings %v", warnings)
	}

	// With an MTL file missing, its textures are unknown: neither the count
	// nor the largest side is reported, though the others are listed.
	got, warnings, err = InspectModel(t.Context(), filepath.Join(dir, "two.obj"), MaxModelJSON)
	if err != nil {
		t.Fatal(err)
	}
	if got.Textures.Count != nil || got.Textures.MaxDimension != nil || len(got.Textures.Images) != 2 || *got.Textures.Images[0].Width != 512 ||
		!strings.Contains(jsonOf(t, warnings), "gone.mtl") {
		t.Errorf("textures %s warnings %v", jsonOf(t, got.Textures), warnings)
	}
}

func TestInspectOBJReadsWhatTheFormatAllows(t *testing.T) {
	dir := t.TempDir()
	for name, b := range map[string][]byte{
		// A pentagon written on one line, and continued onto a second; a
		// vertex continued; a comment ending in a backslash continues
		// nothing.
		"one.obj":   []byte("v 0 0 0\nv 1 0 0\nv 1 1 0\nv 0 1 0\nv 0 0 1\nf 1 2 3 4 5\n"),
		"split.obj": []byte("v 0 0 0\nv 1 0 0\nv 1 1 0\nv 0 1 \\\n 7\nv 0 0 1\n# a note \\\nf 1 2 3 \\\n4 5\n"),
		// Texture options as the MTL format defines them, before a name
		// with a space; a name that is only the last word must not win.
		"opts.obj": []byte("mtllib opts.mtl\nv 0 0 0\n"),
		"opts.mtl": []byte("newmtl a\nmap_Kd -s 1 1 1 -bm 0.5 color map.png\nmap_Ks -o 0.5 -clamp on spec.png\nmap_Bump -s 2 color map.png\n"),
		// An option inspect model does not know: that texture is unknown.
		"odd.obj":       []byte("mtllib odd.mtl\nv 0 0 0\n"),
		"odd.mtl":       []byte("newmtl a\nmap_Kd spec.png\nmap_Bump -halo 3 bump.png\nmap_Ka -s 1 -halo 2 spec.png\n"),
		"color map.png": pngOf(t, 4096, 64),
		"map.png":       pngOf(t, 256, 64),
		"spec.png":      pngOf(t, 128, 64),
		"bump.png":      pngOf(t, 64, 64),
		// The whole text of the unknown option is a file too: still unknown.
		"-halo 3 bump.png": pngOf(t, 32, 32),
		// A comment that ends in a backslash continues nothing.
		"comment.obj": []byte("v 0 0 0\nv 1 0 0\nv 1 1 0\nv 0 1 0\nf 1 2 3 # exported from C:\\models\\\nf 1 3 4\n"),
		// Statements whose file cannot be told, and names that only look
		// like options.
		"tricky.obj": []byte("mtllib tricky.mtl\nv 0 0 0\n"),
		"tricky.mtl": []byte("newmtl a\n" +
			"map_Kd -s 1 07 color map.png\n" + // "color map.png" or "07 color map.png": both exist
			"map_Ka -bm -halo color.png\n" + // -bm needs a number
			"map_Ks -o -0.5 0.25 neg.png\n" + // a negative value, then "neg.png" (no "0.25 neg.png")
			"map_Ka -o 0 -0.5 low.png\n" + // "low.png" or "-0.5 low.png": only the first exists
			"map_Ns -color.png\n" + // a file named like an option
			"map_d -gone.png\n" + // the same, missing
			"bump -s 1 1 1\n" + // "-s 1 1" and a file "1" is the one reading with a name: missing
			"disp -s 1 07 -color.png\n"), // "-color.png" or "07 -color.png": both exist
		"07 color map.png": pngOf(t, 256, 64),
		"neg.png":          pngOf(t, 32, 32),
		"low.png":          pngOf(t, 16, 16),
		"-color.png":       pngOf(t, 48, 48),
		"07 -color.png":    pngOf(t, 4096, 64),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	inspect := func(name string) (*ModelFacts, []output.Warning) {
		t.Helper()
		got, warnings, err := InspectModel(t.Context(), filepath.Join(dir, name), MaxModelJSON)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return got, warnings
	}
	for _, name := range []string{"one.obj", "split.obj"} {
		if got, _ := inspect(name); got.Geometry.Triangles != 3 || *got.Geometry.Vertices != 5 {
			t.Errorf("%s: geometry %s", name, jsonOf(t, got.Geometry))
		}
	}
	if got, _ := inspect("split.obj"); got.Bounds.Max != vec(1, 1, 7) {
		t.Errorf("split.obj: bounds %s", jsonOf(t, got.Bounds))
	}
	got, warnings := inspect("opts.obj")
	if im := got.Textures.Images; len(im) != 2 || *im[0].URI != "color map.png" || *im[0].Width != 4096 || *im[1].URI != "spec.png" ||
		*got.Textures.Count != 2 || *got.Textures.MaxDimension != 4096 || len(warnings) != 0 {
		t.Errorf("opts.obj: textures %s warnings %v", jsonOf(t, got.Textures), warnings)
	}
	if got, _ := inspect("comment.obj"); got.Geometry.Triangles != 2 {
		t.Errorf("comment.obj: geometry %s", jsonOf(t, got.Geometry))
	}
	got, warnings = inspect("tricky.obj")
	if im := got.Textures.Images; len(im) != 8 || im[0].Width != nil || im[1].Width != nil || *im[2].URI != "neg.png" || *im[2].Width != 32 ||
		*im[3].URI != "low.png" || *im[3].Width != 16 || *im[4].URI != "-color.png" || *im[4].Width != 48 ||
		*im[5].URI != "-gone.png" || im[5].Width != nil || *im[6].URI != "1" || im[6].Width != nil || im[7].Width != nil ||
		got.Textures.Count != nil || got.Textures.MaxDimension != nil ||
		strings.Join(codes(warnings), ",") != "material_dependency_unreadable,material_dependency_unreadable,material_dependency_missing,material_dependency_missing,material_dependency_unreadable" {
		t.Errorf("tricky.obj: textures %s warnings %v", jsonOf(t, got.Textures), warnings)
	}
	got, warnings = inspect("odd.obj")
	// The second -halo statement perhaps names spec.png again: the count is unknown.
	if got.Textures.Count != nil || len(got.Textures.Images) != 3 || got.Textures.MaxDimension != nil || len(warnings) != 2 ||
		!strings.Contains(warnings[0].Message, "-halo 3") || !strings.Contains(warnings[1].Message, "-halo 2") ||
		strings.Count(jsonOf(t, warnings), "does not know") != 2 {
		t.Errorf("odd.obj: textures %s warnings %v", jsonOf(t, got.Textures), warnings)
	}
}

// laterCancel reports a cancellation from its n-th Err call on, as a
// Ctrl-C arriving while the file is read.
type laterCancel struct {
	context.Context
	calls, n int
}

func (c *laterCancel) Err() error {
	c.calls++
	if c.calls >= c.n {
		return context.Canceled
	}
	return nil
}

func TestInspectModelStopsWhereTheCancellationArrives(t *testing.T) {
	// A model with every part: vertices, an image and a clip.
	var f fixture
	a := f.points([3]float32{0, 0, 0}, [3]float32{0, 1, 0}, [3]float32{1, 0, 0})
	input := f.accessor(map[string]any{"componentType": 5126, "type": "SCALAR", "count": 2}, le([]float32{0, 1}), 0)
	js := oneMesh(map[string]any{}, pos(a))
	js["images"] = []any{map[string]any{"bufferView": f.view(pngOf(t, 4, 4), 0)}}
	js["animations"] = []any{map[string]any{"channels": []any{map[string]any{"sampler": 0}}, "samplers": []any{map[string]any{"input": input}}}}
	path := write(t, "m.glb", f.glb(js))

	whole := &laterCancel{Context: t.Context(), n: 1 << 30}
	if _, _, err := InspectModel(whole, path, MaxModelJSON); err != nil {
		t.Fatal(err)
	}
	// Wherever it arrives, the run ends interrupted, at the next check.
	for n := 1; n <= whole.calls; n++ {
		ctx := &laterCancel{Context: t.Context(), n: n}
		got, _, err := InspectModel(ctx, path, MaxModelJSON)
		if !errors.Is(err, context.Canceled) || got != nil || ctx.calls > n+2 {
			t.Errorf("cancelled at check %d of %d: %v, %v after %d checks", n, whole.calls, got, err, ctx.calls)
		}
		// Cancelled before it starts, it reads nothing: one check, no part.
		if n == 1 && ctx.calls != 1 {
			t.Errorf("cancelled before the start: %d checks", ctx.calls)
		}
	}
	// A cancellation wins over the error of a file read in part (here its
	// JSON chunk ends early).
	bad := write(t, "bad.glb", glb(`{"meshes":[]}`)[:24])
	if _, _, err := InspectModel(&laterCancel{Context: t.Context(), n: 2}, bad, MaxModelJSON); !errors.Is(err, context.Canceled) {
		t.Errorf("malformed file, cancelled while read: %v", err)
	}
}

func TestInspectModelStopsWhenCancelled(t *testing.T) {
	var f fixture
	files := map[string][]byte{
		"m.glb": f.glb(oneMesh(map[string]any{}, pos(f.points([3]float32{1, 2, 3})))),
		"m.stl": []byte("solid x\nendsolid x\n"),
		"m.obj": []byte("v 0 0 0\n"),
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for name, b := range files {
		got, _, err := InspectModel(ctx, write(t, name, b), MaxModelJSON)
		if !errors.Is(err, context.Canceled) || got != nil {
			t.Errorf("%s: got %v, %v; want the cancellation", name, got, err)
		}
	}
}
