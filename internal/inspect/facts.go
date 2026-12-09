package inspect

import (
	"context"
	"math"
	"strings"

	"github.com/meshy-dev/meshy-cli/internal/js"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

// ModelFacts is what inspect model reports about a local model file: the
// facts a delivery is checked against (size, grounding, face count,
// texture sizes, rig and clips). It reports, never judges: the limits
// belong to the caller. Nothing is estimated silently: a value that cannot
// be measured is null, and a warning says why.
type ModelFacts struct {
	File FileFacts `json:"file"`
	// Units is the length unit of the coordinates: "m" for glTF, whose
	// specification fixes it; null for OBJ and STL, which define none.
	Units *string `json:"units"`
	// UpAxis is "+y" for glTF; null for OBJ and STL, which define none.
	UpAxis *string `json:"up_axis"`
	// Bounds is the box of the model's vertices (see Bounds), in the units
	// and axes of the file; null when it has no geometry or cannot be
	// measured.
	Bounds   *Bounds  `json:"bounds"`
	Geometry Geometry `json:"geometry"`
	Textures Textures `json:"textures"`
	// Skins and Animations are null when the file's list is not a list;
	// Joints, the distinct joint nodes, is null when a skin's joints are
	// not a list of the file's nodes.
	Skins      []Skin      `json:"skins"`
	Joints     *int        `json:"joints"`
	Animations []Animation `json:"animations"`
}

// FileFacts names the file.
type FileFacts struct {
	Path string `json:"path"`
	// Format is glb, gltf, obj or stl, read from the file's content (the
	// glTF binary magic, STL's layout) and its extension.
	Format string `json:"format"`
	Bytes  int64  `json:"bytes"`
}

// Vec3 is a point or an extent.
type Vec3 struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	Z float64 `json:"z"`
}

// The ways Bounds can be measured.
const (
	// BoundsVertices: every vertex was read and placed.
	BoundsVertices = "vertices"
	// BoundsAccessor: the positions or indices of at least one primitive
	// could not be read (compressed, sparse), so its box is the one the file
	// declares (accessor min and max) placed as a box. It contains the exact
	// box and is larger when the placement rotates it.
	BoundsAccessor = "accessor_bounds"
)

// Bounds is an axis-aligned box of the vertices drawn (in glTF with
// indices, the ones they reference; in an OBJ, every vertex it lists).
// glTF boxes are in the scene's space: node
// transforms applied, skinned meshes in the pose the file stores (no
// animation), as a viewer shows the model before it plays a clip.
type Bounds struct {
	Min  Vec3 `json:"min"`
	Max  Vec3 `json:"max"`
	Size Vec3 `json:"size"`
	// Center is the box's centre, which is also its offset from the
	// origin.
	Center Vec3 `json:"center"`
	// Height is the size along the up axis, Bottom the lowest point along
	// it (0 when the model stands on the ground at the origin); both null
	// when the format defines no up axis.
	Height *float64 `json:"height"`
	Bottom *float64 `json:"bottom"`
	Method string   `json:"method"`
}

// Geometry counts what is drawn. Triangles, vertices and primitives count
// every mesh instance (a mesh two nodes draw counts twice), as the face
// count of inspect faces does. The glTF structure counts are null for OBJ
// and STL.
type Geometry struct {
	Triangles int64 `json:"triangles"`
	// Vertices is null when a primitive has no counted POSITION accessor.
	Vertices      *int64 `json:"vertices"`
	Meshes        *int   `json:"meshes"`
	MeshInstances *int   `json:"mesh_instances"`
	Primitives    *int   `json:"primitives"`
}

// Textures lists the image files (glTF images, OBJ map_* files).
type Textures struct {
	// Count is how many there are; null when an OBJ's MTL file could not
	// be read, so its textures are unknown.
	Count *int `json:"count"`
	// MaxDimension is the largest width or height in pixels; null when
	// there is no image, any image's size is unknown, or Count is.
	MaxDimension *int    `json:"max_dimension"`
	Images       []Image `json:"images"`
}

// The places an image can be stored.
const (
	ImageEmbedded = "embedded" // a glTF buffer view (inside a .glb)
	ImageDataURI  = "data_uri"
	ImageFile     = "file"
)

// Image is one image. Its size comes from the header of its bytes (PNG,
// JPEG, WebP, KTX2), not from its name or declared type.
type Image struct {
	Name *string `json:"name"`
	// URI is the file reference as written, for an image in a file.
	URI      *string `json:"uri"`
	Location string  `json:"location"`
	// MimeType is the type the glTF declares; Format the one the bytes
	// are: png, jpeg, webp or ktx2.
	MimeType *string `json:"mime_type"`
	Format   *string `json:"format"`
	Width    *int    `json:"width"`
	Height   *int    `json:"height"`
	Bytes    *int64  `json:"bytes"`
}

// Skin is one glTF skin.
type Skin struct {
	Name *string `json:"name"`
	// Joints is null when the skin's joints are not a list of the file's
	// nodes.
	Joints *int `json:"joints"`
}

// Animation is one glTF animation (a clip).
type Animation struct {
	Name *string `json:"name"`
	// DurationS is the time in seconds of the last keyframe its channels
	// play; null when one of their samplers or inputs cannot be read.
	DurationS *float64 `json:"duration_s"`
	// Channels is null, as DurationS is, when the clip has no channels.
	Channels *int `json:"channels"`
}

// Warning codes of inspect model.
const (
	WarnNoGeometry        = "no_geometry"
	WarnBoundsApproximate = "bounds_approximate"
	WarnBoundsUnknown     = "bounds_unknown"
	WarnVerticesUnknown   = "vertices_unknown"
	WarnImageUnmeasured   = "image_size_unknown"
	WarnDurationUnknown   = "animation_duration_unknown"
	WarnJointsUnknown     = "joints_unknown"
)

// InspectModel measures the model at path: a .glb (by its magic, whatever
// its name), .gltf, .obj or .stl. Every problem with the file itself is a
// usage error naming it, path as the caller typed it; a part that cannot be
// measured is null with a warning.
//
// A cancelled ctx ends the call with ctx's error, never the facts. The
// reading does not stop at once: a long read stops at its next block, and
// what is left of the step under way may still run and open files (D-108
// says which).
func InspectModel(ctx context.Context, path string, maxJSON int64) (*ModelFacts, []output.Warning, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	f, w, err := inspectModel(ctx, path, maxJSON)
	// A cancellation wins over whatever the reading made of it: a read
	// stopped part way can look like a malformed file.
	if cancelled := ctx.Err(); cancelled != nil {
		return nil, nil, cancelled
	}
	if err != nil {
		return nil, nil, err
	}
	return f, w, nil
}

func inspectModel(ctx context.Context, path string, maxJSON int64) (*ModelFacts, []output.Warning, error) {
	ext := strings.ToLower(js.Extname(path))
	glb := false
	if ext != ".gltf" && ext != ".obj" && ext != ".stl" {
		var err error
		if glb, err = isGLB(path); err != nil {
			return nil, nil, err
		}
	}
	if ext != ".gltf" && ext != ".obj" && ext != ".stl" && !glb {
		switch ext {
		case ".glb":
			// Read as a .glb so the error names what is wrong with it.
		case ".fbx", ".usdz", ".usd", ".3mf", ".blend", ".dae", ".ply":
			return nil, nil, usage("%s: %s files are not supported; inspect model reads .glb, .gltf, .obj and .stl (export or download the model as GLB)", path, strings.ToUpper(ext[1:]))
		default:
			return nil, nil, usage("%s: not a model inspect model reads (.glb, .gltf, .obj, .stl)", path)
		}
	}
	switch {
	case glb || ext == ".glb" || ext == ".gltf":
		return inspectGLTF(ctx, path, maxJSON)
	case ext == ".obj":
		return inspectOBJ(ctx, path)
	}
	return inspectSTL(ctx, path)
}

// round6 rounds to six decimals (a micrometre for metres), which keeps the
// float32 noise of a file out of its numbers; -0 becomes 0.
func round6(v float64) float64 {
	if math.Abs(v) < 1e15 {
		v = math.Round(v*1e6) / 1e6
	}
	if v == 0 {
		return 0
	}
	return v
}

// box is an axis-aligned box as points are folded into it.
type box struct {
	min, max [3]float64
	empty    bool
}

func newBox() box {
	inf := math.Inf(1)
	return box{min: [3]float64{inf, inf, inf}, max: [3]float64{-inf, -inf, -inf}, empty: true}
}

func (b *box) add(p [3]float64) {
	b.empty = false
	for i, c := range p {
		b.min[i] = math.Min(b.min[i], c)
		b.max[i] = math.Max(b.max[i], c)
	}
}

func (b box) finite() bool {
	for i := range 3 {
		if math.IsInf(b.min[i], 0) || math.IsInf(b.max[i], 0) || math.IsNaN(b.min[i]) || math.IsNaN(b.max[i]) ||
			math.IsInf(b.max[i]-b.min[i], 0) {
			return false
		}
	}
	return true
}

func (b *box) union(o box) {
	if !o.empty {
		b.add(o.min)
		b.add(o.max)
	}
}

// bounds reports b; upAxis is 1 (Y) or -1 for none.
func (b box) bounds(upAxis int, method string) *Bounds {
	vec := func(f func(i int) float64) Vec3 { return Vec3{round6(f(0)), round6(f(1)), round6(f(2))} }
	r := &Bounds{
		Min:    vec(func(i int) float64 { return b.min[i] }),
		Max:    vec(func(i int) float64 { return b.max[i] }),
		Size:   vec(func(i int) float64 { return b.max[i] - b.min[i] }),
		Center: vec(func(i int) float64 { return b.min[i]/2 + b.max[i]/2 }),
		Method: method,
	}
	if upAxis >= 0 {
		h, bottom := round6(b.max[upAxis]-b.min[upAxis]), round6(b.min[upAxis])
		r.Height, r.Bottom = &h, &bottom
	}
	return r
}

func ptr[T any](v T) *T { return &v }

// maxDimension is the largest side of the images, or nil when there is
// none or one is unmeasured.
func maxDimension(images []Image) *int {
	if len(images) == 0 {
		return nil
	}
	m := 0
	for _, im := range images {
		if im.Width == nil || im.Height == nil {
			return nil
		}
		m = max(m, *im.Width, *im.Height)
	}
	return &m
}
