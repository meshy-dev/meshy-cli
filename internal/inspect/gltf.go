package inspect

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// inspectGLTF measures a .glb or .gltf. The scene and its face count are
// read as inspect faces reads them (the same refusals); the rest of the
// file is read leniently: what cannot be measured is null with a warning.
func inspectGLTF(ctx context.Context, path string, maxJSON int64) (*ModelFacts, []output.Warning, error) {
	doc, err := openGLTF(path, maxJSON, "")
	if err != nil {
		return nil, nil, err
	}
	defer doc.close()
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	c := counter{path: path, root: doc.root}
	triangles, instanceCount, err := c.count()
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return nil, nil, err
	}
	g := &gltf{ctx: ctx, doc: doc, root: doc.root.(map[string]any), buffers: map[int]bufferData{}}
	defer g.closeFiles()
	instances := g.instances()
	// counter.count floors a fractional count (inspect faces judges what is
	// left), so every count it read is checked here, before it is summed.
	if err := g.wholeCounts(c, instances); err != nil {
		return nil, nil, err
	}
	if triangles < 0 || triangles > MaxSafeInteger {
		return nil, nil, c.malformed("the triangle count is out of range")
	}

	f := &ModelFacts{
		File:       FileFacts{Path: doc.abs, Format: doc.format, Bytes: doc.size},
		Units:      ptr("m"),
		UpAxis:     ptr("+y"),
		Skins:      []Skin{},
		Animations: []Animation{},
	}
	meshes := len(g.list("meshes"))
	primitives := 0
	for _, in := range instances {
		primitives += len(g.primitives(in.mesh))
	}
	f.Geometry = Geometry{Triangles: int64(triangles), Meshes: &meshes, MeshInstances: &instanceCount, Primitives: &primitives}
	// A cancelled run starts no further part. Inside one, only the block
	// reads of vertices, indices and keyframes check: the image loop runs
	// to its end, and the clips loop goes on to the clips left, each
	// stopping at its first input it cannot use.
	for _, part := range []func(){
		func() { f.Geometry.Vertices = g.vertices(instances) },
		func() { f.Bounds = g.bounds(instances) },
		func() { f.Textures = g.images() },
		func() { f.Skins, f.Joints = g.skins() },
		func() { f.Animations = g.animations() },
	} {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		part()
	}
	return f, g.warnings, nil
}

// wholeCounts refuses a drawn primitive whose counted accessor (its
// indices, else its POSITION) or POSITION accessor has a count that is not
// a whole number from 0 to 2^53 - 1.
func (g *gltf) wholeCounts(c counter, instances []instance) error {
	for _, in := range instances {
		for _, prim := range g.primitives(in.mesh) {
			counted, ok := prim["indices"]
			if !ok || counted == nil {
				counted = nil
			}
			attrs, _ := prim["attributes"].(map[string]any)
			for _, index := range []any{counted, attrs["POSITION"]} {
				acc, _ := at(g.list("accessors"), index)
				accObj, _ := acc.(map[string]any)
				n, isNum := accObj["count"].(json.Number)
				if !isNum {
					continue // counter.count has refused what it counts without one
				}
				if v := numberValue(n); v != math.Trunc(v) || v < 0 || v > MaxSafeInteger {
					return c.malformed("mesh %d has a primitive whose accessor count is not a whole number", in.mesh)
				}
			}
		}
	}
	return nil
}

// interrupted is why a read stopped when the run was cancelled; the
// command then reports the interruption, not the facts.
const interrupted = "interrupted"

// gltf reads a parsed glTF document's binary data and structure.
type gltf struct {
	ctx      context.Context
	doc      *gltfDoc
	root     map[string]any
	buffers  map[int]bufferData
	opened   []*os.File
	warnings []output.Warning
	// worlds memoizes nodeWorld; parents maps a node to its parent.
	worlds  map[int]*mat4
	parents map[int]int
}

func (g *gltf) warn(code, format string, args ...any) {
	g.warnings = append(g.warnings, output.Warning{Code: code, Message: fmt.Sprintf(format, args...)})
}

func (g *gltf) closeFiles() {
	for _, f := range g.opened {
		f.Close()
	}
}

// list is root[key] as an array (nil when absent or not one).
func (g *gltf) list(key string) []any {
	a, _ := g.root[key].([]any)
	return a
}

// listOrAbsent is root[key] as a list; ok is false when it is there but
// not a list, which is not the same as no entries.
func (g *gltf) listOrAbsent(key string) ([]any, bool) {
	v, present := g.root[key]
	a, isList := v.([]any)
	return a, isList || !present
}

// object is the element index of root[key] as an object.
func (g *gltf) object(key string, index int) map[string]any {
	a := g.list(key)
	if index < 0 || index >= len(a) {
		return nil
	}
	o, _ := a[index].(map[string]any)
	return o
}

// intOf reads a JSON value as a non-negative integer index or count.
func intOf(v any) (int, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	f := numberValue(n)
	if f != math.Trunc(f) || f < 0 || f > math.MaxInt32 {
		return 0, false
	}
	return int(f), true
}

// numbers reads a JSON array of exactly n numbers.
func numbers(v any, n int) ([]float64, bool) {
	a, ok := v.([]any)
	if !ok || len(a) != n {
		return nil, false
	}
	out := make([]float64, n)
	for i, e := range a {
		num, ok := e.(json.Number)
		if !ok {
			return nil, false
		}
		out[i] = numberValue(num)
		if math.IsNaN(out[i]) || math.IsInf(out[i], 0) {
			return nil, false
		}
	}
	return out, true
}

func stringOf(v any) *string {
	if s, ok := v.(string); ok {
		return &s
	}
	return nil
}

// instance is one mesh drawn by the scene: the mesh, where, and the skin
// that deforms it (-1 for none).
type instance struct {
	node, mesh, skin int
	world            mat4
	// worldErr says why the node's placement is unknown.
	worldErr string
}

// instances lists what the scene draws, as counter.count walks it: the
// default scene's node trees, or every mesh once at the origin when there
// is no default scene. counter.count has already refused a malformed walk.
func (g *gltf) instances() []instance {
	scenes := g.list("scenes")
	sceneIndex := any(json.Number("0"))
	if v, ok := g.root["scene"]; ok && v != nil {
		sceneIndex = v
	}
	scene, _ := at(scenes, sceneIndex)
	sceneObj, _ := scene.(map[string]any)
	if sceneObj == nil {
		var out []instance
		for i := range g.list("meshes") {
			out = append(out, instance{node: -1, mesh: i, skin: -1, world: identity()})
		}
		return out
	}
	type entry struct {
		index    int
		parent   mat4
		parentOK string
	}
	var out []instance
	var stack []entry
	roots, _ := sceneObj["nodes"].([]any)
	for i := len(roots) - 1; i >= 0; i-- {
		if n, ok := intOf(roots[i]); ok {
			stack = append(stack, entry{n, identity(), ""})
		}
	}
	seen := map[int]bool{}
	for len(stack) > 0 {
		e := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		node := g.object("nodes", e.index)
		if node == nil || seen[e.index] {
			continue
		}
		seen[e.index] = true
		local, err := localMatrix(node)
		world, worldErr := e.parent.mul(local), e.parentOK
		if worldErr == "" && err != "" {
			worldErr = fmt.Sprintf("node %d's %s", e.index, err)
		}
		if m, ok := intOf(node["mesh"]); ok {
			skin := -1
			if s, has := node["skin"]; has {
				if skin, ok = intOf(s); !ok || g.object("skins", skin) == nil {
					skin = -2 // a skin that does not exist
				}
			}
			out = append(out, instance{node: e.index, mesh: m, skin: skin, world: world, worldErr: worldErr})
		}
		children, _ := node["children"].([]any)
		for i := len(children) - 1; i >= 0; i-- {
			if n, ok := intOf(children[i]); ok {
				stack = append(stack, entry{n, world, worldErr})
			}
		}
	}
	return out
}

func (g *gltf) primitives(mesh int) []map[string]any {
	m := g.object("meshes", mesh)
	if m == nil {
		return nil
	}
	prims, _ := m["primitives"].([]any)
	out := make([]map[string]any, 0, len(prims))
	for _, p := range prims {
		if o, ok := p.(map[string]any); ok {
			out = append(out, o)
		}
	}
	return out
}

// attribute is the accessor index of a primitive's attribute, or -1.
func attribute(prim map[string]any, name string) int {
	attrs, _ := prim["attributes"].(map[string]any)
	if i, ok := intOf(attrs[name]); ok {
		return i
	}
	return -1
}

// vertices is the POSITION count of every primitive drawn, or nil (with a
// warning) when one has no counted POSITION accessor.
func (g *gltf) vertices(instances []instance) *int64 {
	var total int64
	for _, in := range instances {
		for _, prim := range g.primitives(in.mesh) {
			acc := g.object("accessors", attribute(prim, "POSITION"))
			n, ok := intOf(acc["count"])
			if acc == nil || !ok {
				g.warn(WarnVerticesUnknown, "mesh %d has a primitive without a counted POSITION accessor, so the vertex count is unknown", in.mesh)
				return nil
			}
			total += int64(n)
		}
	}
	return &total
}

// bounds is the box of every vertex drawn, placed by its node or skin.
func (g *gltf) bounds(instances []instance) *Bounds {
	b := newBox()
	method := BoundsVertices
	var approximate, morphed []string
	for _, in := range instances {
		if node := g.object("nodes", in.node); node != nil {
			if ext, _ := node["extensions"].(map[string]any); ext["EXT_mesh_gpu_instancing"] != nil {
				g.warn(WarnBoundsUnknown, "node %d draws its mesh with EXT_mesh_gpu_instancing, which inspect model does not place; the bounds are unknown", in.node)
				return nil
			}
		}
		var place placement
		switch {
		case in.skin == -2:
			g.warn(WarnBoundsUnknown, "node %d references a skin that does not exist; the bounds are unknown", in.node)
			return nil
		case in.skin >= 0:
			p, why := g.skinPlacement(in.skin)
			if why != "" {
				g.warn(WarnBoundsUnknown, "skin %d cannot be posed (%s); the bounds are unknown", in.skin, why)
				return nil
			}
			place = p
		case in.worldErr != "":
			g.warn(WarnBoundsUnknown, "%s; the bounds are unknown", in.worldErr)
			return nil
		default:
			place = placement{matrices: []mat4{in.world}}
		}
		if g.morphed(in) {
			morphed = append(morphed, fmt.Sprintf("mesh %d", in.mesh))
		}
		for _, prim := range g.primitives(in.mesh) {
			pb, approx, why := g.primitiveBox(prim, place)
			if why == interrupted {
				return nil
			}
			if why != "" {
				g.warn(WarnBoundsUnknown, "mesh %d has a primitive whose positions cannot be read and that declares no bounds (%s); the bounds are unknown", in.mesh, why)
				return nil
			}
			if approx != "" {
				method = BoundsAccessor
				approximate = append(approximate, fmt.Sprintf("mesh %d: %s", in.mesh, approx))
			}
			b.union(pb)
		}
	}
	if b.empty {
		g.warn(WarnNoGeometry, "the scene draws no vertex, so there are no bounds")
		return nil
	}
	if !b.finite() {
		g.warn(WarnBoundsUnknown, "a placed vertex is not a finite number; the bounds are unknown")
		return nil
	}
	if len(approximate) > 0 {
		g.warn(WarnBoundsApproximate, "the bounds may be larger than the model: %s", dedupe(approximate))
	}
	if len(morphed) > 0 {
		g.warn(WarnBoundsApproximate, "morph target weights are not applied, so the bounds are of the base shape of %s", dedupe(morphed))
	}
	return b.bounds(1, method)
}

func dedupe(list []string) string {
	seen := map[string]bool{}
	var out []string
	for _, s := range list {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return strings.Join(out, "; ")
}

// morphed reports whether an instance's default morph target weights move
// its vertices (the node's weights, else the mesh's).
func (g *gltf) morphed(in instance) bool {
	weights, _ := g.object("nodes", in.node)["weights"].([]any)
	if weights == nil {
		weights, _ = g.object("meshes", in.mesh)["weights"].([]any)
	}
	for _, w := range weights {
		if n, ok := w.(json.Number); ok && numberValue(n) != 0 {
			return true
		}
	}
	return false
}

// placement places a primitive's vertices: by one matrix, or, for a skin,
// by its joints' matrices blended by each vertex's weights.
type placement struct {
	matrices []mat4
	skinned  bool
}

// skinPlacement is a skin's joint matrices in the stored pose: each
// joint's world matrix times its inverse bind matrix. (A skinned mesh's
// own node transform is ignored, as glTF requires.)
func (g *gltf) skinPlacement(skin int) (placement, string) {
	s := g.object("skins", skin)
	joints, _ := s["joints"].([]any)
	if len(joints) == 0 {
		return placement{}, "it has no joints"
	}
	var ibm []float64
	if v, ok := s["inverseBindMatrices"]; ok {
		index, ok := intOf(v)
		if !ok {
			return placement{}, "its inverseBindMatrices is not an accessor index"
		}
		acc, why := g.accessor(index, "MAT4")
		if why != "" {
			return placement{}, "inverse bind matrices: " + why
		}
		if acc.count < len(joints) {
			return placement{}, "fewer inverse bind matrices than joints"
		}
		if ibm, why = acc.read(0, len(joints)); why != "" {
			return placement{}, "inverse bind matrices: " + why
		}
	}
	p := placement{skinned: true}
	for i, j := range joints {
		node, ok := intOf(j)
		if !ok || g.object("nodes", node) == nil {
			return placement{}, fmt.Sprintf("joint %d is not a node", i)
		}
		world, why := g.nodeWorld(node)
		if why != "" {
			return placement{}, why
		}
		m := world
		if ibm != nil {
			var inv mat4
			copy(inv[:], ibm[i*16:(i+1)*16])
			m = world.mul(inv)
		}
		p.matrices = append(p.matrices, m)
	}
	return p, ""
}

// nodeWorld is a node's world matrix through its parents, whatever scene
// it is in.
func (g *gltf) nodeWorld(index int) (mat4, string) {
	if g.worlds == nil {
		g.worlds = map[int]*mat4{}
		parents := map[int]int{}
		for p, n := range g.list("nodes") {
			obj, _ := n.(map[string]any)
			children, _ := obj["children"].([]any)
			for _, c := range children {
				if ci, ok := intOf(c); ok {
					if _, has := parents[ci]; !has {
						parents[ci] = p
					}
				}
			}
		}
		g.parents = parents
	}
	var chain []int
	seen := map[int]bool{}
	m := identity()
	for i := index; ; {
		if w := g.worlds[i]; w != nil {
			m = *w
			break
		}
		if seen[i] {
			return mat4{}, fmt.Sprintf("node %d is its own ancestor", i)
		}
		seen[i] = true
		chain = append(chain, i)
		p, ok := g.parents[i]
		if !ok {
			break
		}
		i = p
	}
	for k := len(chain) - 1; k >= 0; k-- {
		local, why := localMatrix(g.object("nodes", chain[k]))
		if why != "" {
			return mat4{}, fmt.Sprintf("node %d's %s", chain[k], why)
		}
		m = m.mul(local)
		w := m
		g.worlds[chain[k]] = &w
	}
	return m, ""
}

// primitiveBox is the box of a primitive's vertices as place puts them.
// When the positions cannot be read it is the declared min/max box placed
// as a box, and approx says why; when neither is possible, why does.
func (g *gltf) primitiveBox(prim map[string]any, place placement) (b box, approx, why string) {
	b = newBox()
	index := attribute(prim, "POSITION")
	if index < 0 {
		return b, "", "no POSITION accessor"
	}
	pos, readErr := g.accessor(index, "VEC3")
	if pos != nil && pos.count == 0 {
		return b, "", ""
	}
	if ext, _ := prim["extensions"].(map[string]any); readErr != "" && ext["KHR_draco_mesh_compression"] != nil {
		// Without uncompressed fallback data the positions are only in the
		// Draco stream, which is not decoded.
		readErr = "compressed with KHR_draco_mesh_compression"
	}
	if readErr == "" {
		var why string
		if why = g.placeVertices(prim, pos, place, &b); why == "" {
			return b, "", ""
		}
		readErr = why
		b = newBox()
	}
	if readErr == interrupted {
		return b, "", interrupted
	}
	declared, ok := g.declaredBox(index)
	if !ok {
		return b, "", readErr
	}
	corners := declared.corners()
	for _, m := range place.matrices {
		for _, c := range corners {
			b.add(m.apply(c))
		}
	}
	return b, "vertices not read (" + readErr + "), its declared bounds were used", ""
}

// placeVertices folds every vertex the primitive draws, placed, into b: the
// ones its indices reference, or all of them when it has none.
func (g *gltf) placeVertices(prim map[string]any, pos *accessorData, place placement, b *box) string {
	drawn, why := g.drawn(prim, pos.count)
	if why != "" {
		return why
	}
	type influence struct{ joints, weights *accessorData }
	var sets []influence
	if place.skinned {
		for n := 0; ; n++ {
			ji, wi := attribute(prim, fmt.Sprintf("JOINTS_%d", n)), attribute(prim, fmt.Sprintf("WEIGHTS_%d", n))
			if ji < 0 || wi < 0 {
				break
			}
			j, why := g.accessor(ji, "VEC4")
			if why != "" {
				return "joints: " + why
			}
			w, why := g.accessor(wi, "VEC4")
			if why != "" {
				return "weights: " + why
			}
			if j.count < pos.count || w.count < pos.count {
				return "fewer joints or weights than positions"
			}
			sets = append(sets, influence{j, w})
		}
		if len(sets) == 0 {
			return "a skinned primitive without JOINTS_0 and WEIGHTS_0"
		}
	}
	for start := 0; start < pos.count; start += readBlock {
		if g.ctx.Err() != nil {
			return interrupted
		}
		n := min(readBlock, pos.count-start)
		p, why := pos.read(start, n)
		if why != "" {
			return why
		}
		if !place.skinned {
			m := place.matrices[0]
			for i := 0; i < n; i++ {
				if drawn == nil || drawn[start+i] {
					b.add(m.apply([3]float64{p[3*i], p[3*i+1], p[3*i+2]}))
				}
			}
			continue
		}
		blend := make([]mat4, n)
		for _, set := range sets {
			js, why := set.joints.read(start, n)
			if why != "" {
				return "joints: " + why
			}
			ws, why := set.weights.read(start, n)
			if why != "" {
				return "weights: " + why
			}
			for i := 0; i < n; i++ {
				for k := 0; k < 4; k++ {
					w := ws[4*i+k]
					if w == 0 {
						continue
					}
					j := int(js[4*i+k])
					if j < 0 || j >= len(place.matrices) {
						return fmt.Sprintf("joint index %d is out of the skin's range", j)
					}
					blend[i].addScaled(place.matrices[j], w)
				}
			}
		}
		for i := 0; i < n; i++ {
			if drawn == nil || drawn[start+i] {
				b.add(blend[i].apply([3]float64{p[3*i], p[3*i+1], p[3*i+2]}))
			}
		}
	}
	return ""
}

// drawn marks the vertices a primitive's indices reference, or is nil when
// it has no indices and draws every vertex.
func (g *gltf) drawn(prim map[string]any, count int) ([]bool, string) {
	v, ok := prim["indices"]
	if !ok || v == nil {
		return nil, ""
	}
	index, ok := intOf(v)
	if !ok {
		return nil, "its indices are not an accessor index"
	}
	acc, why := g.accessor(index, "SCALAR")
	if why != "" {
		return nil, "indices: " + why
	}
	mask := make([]bool, count)
	for start := 0; start < acc.count; start += readBlock {
		if g.ctx.Err() != nil {
			return nil, interrupted
		}
		values, why := acc.read(start, min(readBlock, acc.count-start))
		if why != "" {
			return nil, "indices: " + why
		}
		for _, f := range values {
			if f != math.Trunc(f) || f < 0 || f >= float64(count) {
				return nil, "an index is out of the POSITION accessor's range"
			}
			mask[int(f)] = true
		}
	}
	return mask, ""
}

// declaredBox is a VEC3 accessor's min/max, normalized as its values are.
func (g *gltf) declaredBox(index int) (box, bool) {
	acc := g.object("accessors", index)
	lo, ok1 := numbers(acc["min"], 3)
	hi, ok2 := numbers(acc["max"], 3)
	if acc == nil || !ok1 || !ok2 {
		return box{}, false
	}
	ct, _ := intOf(acc["componentType"])
	normalized, _ := acc["normalized"].(bool)
	b := newBox()
	for i := range 3 {
		// min and max are stored unnormalized, whatever normalized says.
		b.min[i], b.max[i] = normalize(lo[i], ct, normalized), normalize(hi[i], ct, normalized)
	}
	b.empty = false
	return b, true
}

func (b box) corners() [][3]float64 {
	var out [][3]float64
	for i := range 8 {
		var c [3]float64
		for axis := range 3 {
			if i&(1<<axis) == 0 {
				c[axis] = b.min[axis]
			} else {
				c[axis] = b.max[axis]
			}
		}
		out = append(out, c)
	}
	return out
}

// readBlock is how many elements are read at a time.
const readBlock = 8192

// accessorData is an accessor whose elements can be read.
type accessorData struct {
	count, comps, componentType int
	normalized                  bool
	view                        io.ReaderAt
	offset, stride, elemSize    int64
}

var componentSizes = map[int]int64{5120: 1, 5121: 1, 5122: 2, 5123: 2, 5125: 4, 5126: 4}

var typeComponents = map[string]int{"SCALAR": 1, "VEC2": 2, "VEC3": 3, "VEC4": 4, "MAT4": 16}

// accessor opens an accessor of the given type for reading, or says why
// it cannot be read.
func (g *gltf) accessor(index int, wantType string) (*accessorData, string) {
	acc := g.object("accessors", index)
	if acc == nil {
		return nil, fmt.Sprintf("accessor %d does not exist", index)
	}
	count, ok := intOf(acc["count"])
	if !ok {
		return nil, fmt.Sprintf("accessor %d has no count", index)
	}
	if t, _ := acc["type"].(string); t != wantType {
		return nil, fmt.Sprintf("accessor %d is not %s", index, wantType)
	}
	ct, _ := intOf(acc["componentType"])
	size, ok := componentSizes[ct]
	if !ok {
		return nil, fmt.Sprintf("accessor %d has an unknown componentType", index)
	}
	if wantType == "MAT4" && ct != 5126 {
		return nil, fmt.Sprintf("accessor %d is a matrix of integers", index)
	}
	normalized, _ := acc["normalized"].(bool)
	a := &accessorData{count: count, comps: typeComponents[wantType], componentType: ct, normalized: normalized}
	a.elemSize = size * int64(a.comps)
	if count == 0 {
		return a, ""
	}
	if acc["sparse"] != nil {
		return a, "sparse accessor"
	}
	viewIndex, ok := intOf(acc["bufferView"])
	if !ok {
		return a, "no buffer view"
	}
	offset, ok := byteField(acc, "byteOffset")
	if !ok {
		return a, fmt.Sprintf("accessor %d has an invalid byteOffset", index)
	}
	view, length, stride, why := g.bufferView(viewIndex)
	if why != "" {
		return a, why
	}
	a.view, a.offset, a.stride = view, offset, stride
	if a.stride == 0 {
		a.stride = a.elemSize
	}
	if a.stride < a.elemSize || a.offset+a.stride*int64(count-1)+a.elemSize > length {
		return a, fmt.Sprintf("accessor %d does not fit its buffer view", index)
	}
	return a, ""
}

// read returns elements [start, start+n) as float64s, normalized when the
// accessor says so.
func (a *accessorData) read(start, n int) ([]float64, string) {
	if n == 0 {
		return nil, ""
	}
	span := a.stride*int64(n-1) + a.elemSize
	buf := make([]byte, span)
	if _, err := a.view.ReadAt(buf, a.offset+a.stride*int64(start)); err != nil {
		return nil, "the buffer is truncated"
	}
	size := componentSizes[a.componentType]
	out := make([]float64, 0, n*a.comps)
	for i := 0; i < n; i++ {
		e := buf[a.stride*int64(i):]
		for c := 0; c < a.comps; c++ {
			v := component(e[int64(c)*size:], a.componentType)
			out = append(out, normalize(v, a.componentType, a.normalized))
		}
	}
	return out, ""
}

func component(b []byte, componentType int) float64 {
	switch componentType {
	case 5120:
		return float64(int8(b[0]))
	case 5121:
		return float64(b[0])
	case 5122:
		return float64(int16(binary.LittleEndian.Uint16(b)))
	case 5123:
		return float64(binary.LittleEndian.Uint16(b))
	case 5125:
		return float64(binary.LittleEndian.Uint32(b))
	default:
		return float64(math.Float32frombits(binary.LittleEndian.Uint32(b)))
	}
}

// normalize maps a normalized integer to [-1, 1] or [0, 1], as glTF does.
func normalize(v float64, componentType int, normalized bool) float64 {
	if !normalized {
		return v
	}
	switch componentType {
	case 5120:
		return math.Max(v/127, -1)
	case 5121:
		return v / 255
	case 5122:
		return math.Max(v/32767, -1)
	case 5123:
		return v / 65535
	}
	return v
}

// bufferView is a buffer view's bytes, length and stride (0 when packed).
func (g *gltf) bufferView(index int) (io.ReaderAt, int64, int64, string) {
	bv := g.object("bufferViews", index)
	if bv == nil {
		return nil, 0, 0, fmt.Sprintf("buffer view %d does not exist", index)
	}
	// A meshopt-compressed view's own buffer, byteOffset and byteLength
	// name its uncompressed data, which is read when the buffer holds it,
	// whether or not the buffer is marked fallback; a placeholder without
	// data is not read (loadBuffer). The compressed stream is not decoded.
	bufIndex, ok := intOf(bv["buffer"])
	length, okLength := byteField(bv, "byteLength")
	offset, okOffset := byteField(bv, "byteOffset")
	stride, okStride := byteField(bv, "byteStride")
	// A stride, when given, is 4 to 252 and a multiple of 4, as the
	// specification says: 0 does not mean packed, and a larger one could
	// overflow the reads' arithmetic.
	_, hasStride := bv["byteStride"]
	if !ok || !okLength || !okOffset || !okStride || hasStride && (stride < 4 || stride > 252 || stride%4 != 0) {
		return nil, 0, 0, fmt.Sprintf("buffer view %d is malformed", index)
	}
	buf := g.buffer(bufIndex)
	if buf.why != "" {
		return nil, 0, 0, buf.why
	}
	if offset+length > buf.length {
		return nil, 0, 0, fmt.Sprintf("buffer view %d does not fit buffer %d", index, bufIndex)
	}
	return io.NewSectionReader(buf.r, offset, length), length, stride, ""
}

// byteField is a byte offset, length or stride of obj: 0 when it is
// absent, and not ok when it is there but not a whole number from 0 to
// 2^53 − 1 (a file's offsets can pass 2 GiB).
func byteField(obj map[string]any, key string) (int64, bool) {
	v, present := obj[key]
	if !present {
		return 0, true
	}
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	f := numberValue(n)
	if f != math.Trunc(f) || f < 0 || f > MaxSafeInteger {
		return 0, false
	}
	return int64(f), true
}

type bufferData struct {
	r      io.ReaderAt
	length int64
	why    string
}

// buffer is a buffer's bytes: the .glb's BIN chunk, a data: URI, or a file
// beside the model.
func (g *gltf) buffer(index int) bufferData {
	if b, ok := g.buffers[index]; ok {
		return b
	}
	b := g.loadBuffer(index)
	g.buffers[index] = b
	return b
}

// loadBuffer opens a buffer's bytes. Its length is the smaller of what
// it declares (byteLength) and what there is: a view past either is not
// read, and a GLB's BIN chunk may carry up to 3 bytes of padding beyond
// the declared length.
func (g *gltf) loadBuffer(index int) bufferData {
	buf := g.object("buffers", index)
	if buf == nil {
		return bufferData{why: fmt.Sprintf("buffer %d does not exist", index)}
	}
	declared, ok := byteField(buf, "byteLength")
	if _, has := buf["byteLength"]; !has || !ok {
		return bufferData{why: fmt.Sprintf("buffer %d has no valid byteLength", index)}
	}
	uri, hasURI := buf["uri"].(string)
	if !hasURI {
		if g.doc.format == "glb" && index == 0 && g.doc.binLength >= 0 {
			if g.doc.binOffset+g.doc.binLength > g.doc.size {
				return bufferData{why: "the BIN chunk is truncated"}
			}
			return bufferData{r: io.NewSectionReader(g.doc.f, g.doc.binOffset, g.doc.binLength), length: min(g.doc.binLength, declared)}
		}
		// A meshopt fallback buffer may be a placeholder without data.
		return bufferData{why: fmt.Sprintf("buffer %d has no data (a meshopt placeholder holds none)", index)}
	}
	r, n, _, why := g.openURI(uri)
	if why != "" {
		return bufferData{why: fmt.Sprintf("buffer %d: %s", index, why)}
	}
	return bufferData{r: r, length: min(n, declared)}
}

// openURI opens what a glTF URI names: a base64 data: URI, or a file
// relative to the model's directory. location is ImageDataURI or ImageFile.
func (g *gltf) openURI(uri string) (r io.ReaderAt, n int64, location, why string) {
	if strings.HasPrefix(strings.ToLower(uri), "data:") {
		comma := strings.IndexByte(uri, ',')
		if comma < 0 || !strings.HasSuffix(strings.ToLower(uri[:comma]), ";base64") {
			return nil, 0, ImageDataURI, "a data: URI that is not base64"
		}
		data, err := base64.StdEncoding.DecodeString(uri[comma+1:])
		if err != nil {
			return nil, 0, ImageDataURI, "a data: URI that is not valid base64"
		}
		return bytes.NewReader(data), int64(len(data)), ImageDataURI, ""
	}
	if u, err := url.Parse(uri); err != nil || u.Scheme != "" || u.Host != "" || strings.HasPrefix(uri, "/") {
		return nil, 0, ImageFile, fmt.Sprintf("'%s' is not a relative file reference", uri)
	}
	rel, err := url.PathUnescape(uri)
	if err != nil {
		return nil, 0, ImageFile, fmt.Sprintf("'%s' is not a valid URI", uri)
	}
	p := filepath.Join(filepath.Dir(g.doc.abs), filepath.FromSlash(rel))
	f, err := os.Open(p)
	if err != nil {
		return nil, 0, ImageFile, fmt.Sprintf("cannot open %s (%s)", uri, errnoName(err))
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		f.Close()
		return nil, 0, ImageFile, fmt.Sprintf("%s is not a regular file", uri)
	}
	g.opened = append(g.opened, f)
	return f, fi.Size(), ImageFile, ""
}

// images measures every image of the file.
func (g *gltf) images() Textures {
	list, ok := g.listOrAbsent("images")
	if !ok {
		g.warn(WarnImageUnmeasured, "the file's images are not a list; its textures are unknown")
		return Textures{Images: []Image{}}
	}
	t := Textures{Count: ptr(len(list)), Images: []Image{}}
	for i, v := range list {
		obj, isObj := v.(map[string]any)
		if !isObj {
			// Not an image: it is not counted as one, nor as none.
			t.Count = nil
		}
		im := Image{Name: stringOf(obj["name"]), MimeType: stringOf(obj["mimeType"]), Location: ImageEmbedded}
		var (
			r   io.ReaderAt
			n   int64
			why string
		)
		if uri, ok := obj["uri"].(string); ok {
			r, n, im.Location, why = g.openURI(uri)
			if im.Location == ImageFile {
				im.URI = &uri
			}
		} else if view, ok := intOf(obj["bufferView"]); ok {
			r, n, _, why = g.bufferView(view)
		} else {
			why = "it has neither a uri nor a buffer view"
		}
		if why == "" {
			im.Bytes = &n
			if format, w, h, ok := imageSize(r, n); ok {
				im.Format, im.Width, im.Height = &format, &w, &h
			} else {
				why = "its bytes are not a PNG, JPEG, WebP or KTX2 image"
			}
		}
		if why != "" {
			g.warn(WarnImageUnmeasured, "image %d: %s; its size is unknown", i, why)
		}
		t.Images = append(t.Images, im)
	}
	t.MaxDimension = maxDimension(t.Images)
	return t
}

// skins lists the skins and counts the distinct joint nodes. A list that
// is not one, or a skin whose joints are not a list of distinct node
// objects of the file, is not counted: its count is null, with a warning.
func (g *gltf) skins() ([]Skin, *int) {
	list, ok := g.listOrAbsent("skins")
	if !ok {
		g.warn(WarnJointsUnknown, "the file's skins are not a list; its skins and joints are unknown")
		return nil, nil
	}
	nodes := g.list("nodes")
	out := []Skin{}
	joints := map[int]bool{}
	known := true
	for i, v := range list {
		obj, _ := v.(map[string]any)
		js, valid := obj["joints"].([]any)
		valid = valid && len(js) > 0
		var ns []int
		for _, j := range js {
			n, ok := intOf(j)
			if ok && n < len(nodes) && !slices.Contains(ns, n) {
				_, ok = nodes[n].(map[string]any)
			} else {
				ok = false
			}
			if !ok {
				valid = false
				break
			}
			ns = append(ns, n)
		}
		s := Skin{Name: stringOf(obj["name"])}
		if valid {
			s.Joints = ptr(len(js))
			for _, n := range ns {
				joints[n] = true
			}
		} else {
			known = false
			g.warn(WarnJointsUnknown, "skin %d's joints are not a list of distinct nodes of the file; its joints are unknown", i)
		}
		out = append(out, s)
	}
	if !known {
		return out, nil
	}
	return out, ptr(len(joints))
}

// animations lists the clips. A list that is not one is null, and a clip
// without a list of channels has neither a channel count nor a duration.
func (g *gltf) animations() []Animation {
	list, ok := g.listOrAbsent("animations")
	if !ok {
		g.warn(WarnDurationUnknown, "the file's animations are not a list; its clips are unknown")
		return nil
	}
	out := []Animation{}
	for i, v := range list {
		obj, _ := v.(map[string]any)
		channels, _ := obj["channels"].([]any)
		samplers, _ := obj["samplers"].([]any)
		a := Animation{Name: stringOf(obj["name"])}
		if len(channels) == 0 {
			g.warn(WarnDurationUnknown, "animation %d has no channels; its channels and duration are unknown", i)
			out = append(out, a)
			continue
		}
		// Only the samplers a channel uses play.
		end, known, used := 0.0, true, map[int]bool{}
		for _, ch := range channels {
			chObj, _ := ch.(map[string]any)
			s, ok := intOf(chObj["sampler"])
			if !ok || s >= len(samplers) {
				known = false
				break
			}
			if used[s] {
				continue
			}
			used[s] = true
			sampler, _ := samplers[s].(map[string]any)
			t, ok := g.lastTime(sampler["input"])
			if !ok {
				known = false
				break
			}
			end = math.Max(end, t)
		}
		if known {
			a.Channels = ptr(len(channels))
			a.DurationS = ptr(round6(end))
		} else if slices.ContainsFunc(channels, func(ch any) bool { _, isObj := ch.(map[string]any); return !isObj }) {
			g.warn(WarnDurationUnknown, "animation %d has a channel that is not an object; its channels and duration are unknown", i)
		} else {
			a.Channels = ptr(len(channels))
			g.warn(WarnDurationUnknown, "animation %d has a channel whose sampler's keyframe times are invalid or cannot be read; its duration is unknown", i)
		}
		out = append(out, a)
	}
	return out
}

// lastTime is an animation input's last time, and whether it is known: its
// declared max when it declares both min and max, else the largest value
// read.
func (g *gltf) lastTime(input any) (float64, bool) {
	index, ok := intOf(input)
	if !ok {
		return 0, false
	}
	// Keyframe times are float scalars, at least one, none negative. A
	// declared range is taken as written: a min below 0, or a max below
	// the min, is unusable without reading, and with both the max is the
	// last time. Only an input without both has its times read.
	declared := g.object("accessors", index)
	ct, _ := intOf(declared["componentType"])
	if count, ok := intOf(declared["count"]); !ok || count == 0 || ct != 5126 || declared["type"] != "SCALAR" {
		return 0, false
	}
	lo, hasMin := numbers(declared["min"], 1)
	if hasMin && lo[0] < 0 {
		return 0, false
	}
	if hi, ok := numbers(declared["max"], 1); ok && hasMin {
		return hi[0], hi[0] >= lo[0]
	}
	acc, why := g.accessor(index, "SCALAR")
	if why != "" {
		return 0, false
	}
	end := 0.0
	for start := 0; start < acc.count; start += readBlock {
		if g.ctx.Err() != nil {
			return 0, false
		}
		values, why := acc.read(start, min(readBlock, acc.count-start))
		if why != "" {
			return 0, false
		}
		for _, v := range values {
			if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
				return 0, false
			}
			end = math.Max(end, v)
		}
	}
	return end, true
}
