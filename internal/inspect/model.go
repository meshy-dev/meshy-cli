package inspect

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"syscall"

	"github.com/meshy-dev/meshy-cli/internal/files"
	"github.com/meshy-dev/meshy-cli/internal/js"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

// MaxModelJSON is the engineering limit for the glTF JSON read from a local
// model: a .gltf file, or a .glb's JSON chunk.
const MaxModelJSON = 64 << 20

// ModelCount is the face count of a local model.
type ModelCount struct {
	// Path is the model's absolute path.
	Path string
	// Format is "glb" (binary glTF) or "gltf" (anything else, read as JSON).
	Format string
	// Triangles is the triangle count of every mesh instance of the default
	// scene. It is a float64 because 0.8.8 sums JSON numbers: a count that
	// is not an integer (an accessor count of 3.5) stays one and is judged
	// unknown.
	Triangles float64
	// MeshInstances is how many nodes of the scene draw a mesh.
	MeshInstances int
}

// CountModelFaces counts the triangles of a local .glb or .gltf from its
// JSON alone: accessor counts, no geometry decoded, so Draco- and
// meshopt-compressed files count too. Every mesh instance of the default
// scene counts (a mesh used by two nodes is drawn twice); triangle strips
// and fans count n - 2; points and lines have no faces. Without a default
// scene every mesh counts once. Every problem with the file is a usage
// error naming it, path as the caller typed it.
//
// A field of the wrong JSON type (a string where glTF wants a number, an
// object where it wants an array) is refused as malformed. 0.8.8 sometimes
// counted such a file as 0 faces, or crashed; a refusal is the answer that
// cannot become a false pass.
func CountModelFaces(path string, maxJSON int64) (*ModelCount, error) {
	doc, err := openGLTF(path, maxJSON, "--model: ")
	if err != nil {
		return nil, err
	}
	doc.close()
	c := counter{path: path, prefix: doc.prefix, root: doc.root}
	triangles, instances, err := c.count()
	if err != nil {
		return nil, err
	}
	return &ModelCount{Path: doc.abs, Format: doc.format, Triangles: triangles, MeshInstances: instances}, nil
}

// gltfDoc is a glTF model read from disk: its JSON, and for a .glb where
// its BIN chunk lies. The file stays open until close, for the buffers.
type gltfDoc struct {
	// path is the model as the caller typed it, abs its absolute path.
	path, abs string
	// prefix starts every error message ("--model: " for inspect faces).
	prefix string
	// format is "glb" or "gltf".
	format string
	size   int64
	root   any
	f      *os.File
	// binOffset and binLength locate the .glb's BIN chunk; binLength is -1
	// when there is none.
	binOffset, binLength int64
}

func (d *gltfDoc) close() {
	if d.f != nil {
		d.f.Close()
		d.f = nil
	}
}

// openGLTF reads a .glb (by its magic) or a .gltf (anything else, read as
// JSON) and parses its JSON. Every problem with the file is a usage error
// naming it, path as the caller typed it, after prefix.
func openGLTF(path string, maxJSON int64, prefix string) (*gltfDoc, error) {
	abs, err := files.Abs(path)
	if err != nil {
		return nil, usage("%scannot open %s (%s)", prefix, path, errnoName(err))
	}
	f, err := os.Open(abs)
	if err != nil {
		return nil, usage("%scannot open %s (%s)", prefix, path, errnoName(err))
	}
	doc := &gltfDoc{path: path, abs: abs, prefix: prefix, format: "gltf", f: f, binLength: -1}
	ok := false
	defer func() {
		if !ok {
			doc.close()
		}
	}()
	fi, err := f.Stat()
	if err != nil {
		return nil, usage("%scannot open %s (%s)", prefix, path, errnoName(err))
	}
	if !fi.Mode().IsRegular() {
		return nil, usage("%snot a regular file: %s", prefix, path)
	}
	doc.size = fi.Size()
	var header [20]byte
	got, _ := io.ReadFull(f, header[:])
	var text []byte
	if got >= 4 && string(header[:4]) == "glTF" {
		doc.format = "glb"
		if got < 20 || binary.LittleEndian.Uint32(header[4:]) != 2 || string(header[16:20]) != "JSON" {
			return nil, usage("%s%s is not a glTF 2.0 binary (bad header or first chunk)", prefix, path)
		}
		n := int64(binary.LittleEndian.Uint32(header[12:]))
		if n > maxJSON {
			return nil, usage("%s%s has a %d-byte JSON chunk, above the %d-byte limit", prefix, path, n, maxJSON)
		}
		text = make([]byte, n)
		if _, err := io.ReadFull(io.NewSectionReader(f, 20, n), text); err != nil {
			return nil, usage("%s%s is truncated (JSON chunk)", prefix, path)
		}
		// The BIN chunk, when there is one, follows the JSON chunk.
		var chunk [8]byte
		if _, err := f.ReadAt(chunk[:], 20+n); err == nil && string(chunk[4:]) == "BIN\x00" {
			doc.binOffset = 28 + n
			doc.binLength = int64(binary.LittleEndian.Uint32(chunk[:4]))
		}
	} else {
		if fi.Size() > maxJSON {
			return nil, usage("%s%s is %d bytes, above the %d-byte limit for a .gltf (use the .glb)", prefix, path, fi.Size(), maxJSON)
		}
		text = make([]byte, fi.Size())
		n, _ := io.ReadFull(io.NewSectionReader(f, 0, fi.Size()), text)
		text = text[:n]
	}
	root, parsed := ParseJSON(text)
	if !parsed {
		return nil, usage("%s%s is not a .glb or .gltf model", prefix, path)
	}
	doc.root = root
	ok = true
	return doc, nil
}

// ParseJSON decodes one JSON document as JSON.parse does, numbers kept as
// json.Number so that one past float64's range is Infinity, not an error.
func ParseJSON(b []byte) (any, bool) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	return v, true
}

type counter struct {
	path, prefix string
	root         any
}

func (c counter) malformed(format string, args ...any) error {
	return usage("%s%s is malformed (%s)", c.prefix, c.path, fmt.Sprintf(format, args...))
}

func (c counter) count() (triangles float64, instances int, err error) {
	root, ok := c.root.(map[string]any)
	if !ok {
		return 0, 0, c.malformed("the glTF JSON is not an object")
	}
	scenes, err := c.array(root, "scenes", "the glTF JSON")
	if err != nil {
		return 0, 0, err
	}
	sceneIndex := any(json.Number("0"))
	if v, ok := root["scene"]; ok && v != nil {
		sceneIndex = v
	}
	if _, ok := sceneIndex.(json.Number); !ok {
		return 0, 0, c.malformed("scene is not a number")
	}
	scene, _ := at(scenes, sceneIndex)
	if scene == nil {
		// No default scene: every mesh once.
		meshes, err := c.array(root, "meshes", "the glTF JSON")
		if err != nil {
			return 0, 0, err
		}
		for i := range meshes {
			n, err := c.meshTriangles(root, json.Number(fmt.Sprint(i)))
			if err != nil {
				return 0, 0, err
			}
			triangles += n
		}
		return triangles, len(meshes), nil
	}
	sceneObj, ok := scene.(map[string]any)
	if !ok {
		return 0, 0, c.malformed("scene %s is not an object", js.FormatNumber(numberValue(sceneIndex.(json.Number))))
	}
	stack, err := c.array(sceneObj, "nodes", "the scene")
	if err != nil {
		return 0, 0, err
	}
	stack = append([]any(nil), stack...)
	visited := map[float64]bool{}
	for len(stack) > 0 {
		v := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		num, ok := v.(json.Number)
		if !ok {
			return 0, 0, c.malformed("a node reference is not a number")
		}
		index := numberValue(num)
		if index == 0 {
			index = 0 // -0 is node 0
		}
		if visited[index] {
			return 0, 0, c.malformed("node %s is reached twice", js.FormatNumber(index))
		}
		visited[index] = true
		nodes, err := c.array(root, "nodes", "the glTF JSON")
		if err != nil {
			return 0, 0, err
		}
		node, _ := at(nodes, num)
		if node == nil {
			return 0, 0, c.malformed("scene references node %s, which does not exist", js.FormatNumber(index))
		}
		nodeObj, ok := node.(map[string]any)
		if !ok {
			return 0, 0, c.malformed("node %s is not an object", js.FormatNumber(index))
		}
		if mesh, ok := nodeObj["mesh"]; ok {
			n, err := c.meshTriangles(root, mesh)
			if err != nil {
				return 0, 0, err
			}
			triangles += n
			instances++
		}
		children, err := c.array(nodeObj, "children", "a node")
		if err != nil {
			return 0, 0, err
		}
		stack = append(stack, children...)
	}
	return triangles, instances, nil
}

// meshTriangles counts the triangles of the mesh at meshIndex, as the glTF
// JSON gives the index.
func (c counter) meshTriangles(root map[string]any, meshIndex any) (float64, error) {
	meshes, err := c.array(root, "meshes", "the glTF JSON")
	if err != nil {
		return 0, err
	}
	mesh, _ := at(meshes, meshIndex)
	if mesh == nil {
		return 0, c.malformed("node references mesh %s, which does not exist", jsString(meshIndex))
	}
	meshObj, ok := mesh.(map[string]any)
	if !ok {
		return 0, c.malformed("mesh %s is not an object", jsString(meshIndex))
	}
	prims, err := c.array(meshObj, "primitives", "a mesh")
	if err != nil {
		return 0, err
	}
	total := 0.0
	for _, p := range prims {
		prim, ok := p.(map[string]any)
		if !ok {
			return 0, c.malformed("mesh %s has a primitive that is not an object", jsString(meshIndex))
		}
		accessorIndex, ok := prim["indices"]
		if !ok || accessorIndex == nil {
			accessorIndex, ok = nil, false
			if attrs, has := prim["attributes"]; has && attrs != nil {
				attrObj, isObj := attrs.(map[string]any)
				if !isObj {
					return 0, c.malformed("mesh %s has a primitive whose attributes are not an object", jsString(meshIndex))
				}
				accessorIndex, ok = attrObj["POSITION"]
			}
		}
		count, counted := 0.0, false
		if ok && accessorIndex != nil {
			accessors, err := c.array(root, "accessors", "the glTF JSON")
			if err != nil {
				return 0, err
			}
			if acc, _ := at(accessors, accessorIndex); acc != nil {
				if accObj, isObj := acc.(map[string]any); isObj {
					if n, isNum := accObj["count"].(json.Number); isNum {
						count, counted = numberValue(n), true
					}
				}
			}
		}
		if !counted {
			return 0, c.malformed("mesh %s has a primitive without a counted accessor", jsString(meshIndex))
		}
		mode := 4.0
		if m, has := prim["mode"]; has && m != nil {
			n, isNum := m.(json.Number)
			if !isNum {
				return 0, c.malformed("mesh %s has a primitive whose mode is not a number", jsString(meshIndex))
			}
			mode = numberValue(n)
		}
		switch mode {
		case 4: // triangles
			total += math.Floor(count / 3)
		case 5, 6: // triangle strip, triangle fan
			total += math.Max(0, count-2)
		}
	}
	return total, nil
}

// array is obj[key] when it is a JSON array; absent is empty, and anything
// else, null included, is malformed: 0.8.8 read a null as empty, so a
// structure it never measured could pass the check with 0 faces.
func (c counter) array(obj map[string]any, key, owner string) ([]any, error) {
	v, ok := obj[key]
	if !ok {
		return nil, nil
	}
	a, ok := v.([]any)
	if !ok {
		return nil, c.malformed("%s's %s is not an array", owner, key)
	}
	return a, nil
}

// at is JavaScript's a?.[i] for a JSON array a and a JSON value i: the
// element at a non-negative integer index within the array, else nil (an
// element that is JSON null is nil too, which 0.8.8 also treated as
// missing).
func at(a []any, i any) (any, bool) {
	n, ok := i.(json.Number)
	if !ok {
		return nil, false
	}
	f := numberValue(n)
	if f != math.Trunc(f) || f < 0 || f >= float64(len(a)) {
		return nil, false
	}
	return a[int(f)], true
}

// jsString is JavaScript's String(v) for a JSON value used as an index.
func jsString(v any) string {
	switch t := v.(type) {
	case nil:
		return "null"
	case json.Number:
		return js.FormatNumber(numberValue(t))
	case string:
		return t
	case bool:
		if t {
			return "true"
		}
		return "false"
	case []any:
		return "array"
	default:
		return "[object Object]"
	}
}

func usage(format string, args ...any) *output.Error {
	return output.Errorf(output.CodeUsage, format, args...)
}

// errnoName names a file error as Node does (ENOENT, EACCES, …) when it is
// one of the usual ones, and by its text otherwise.
func errnoName(err error) string {
	var errno syscall.Errno
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "ENOENT"
	case errors.Is(err, fs.ErrPermission):
		return "EACCES"
	case errors.As(err, &errno):
		return errno.Error()
	}
	return err.Error()
}
