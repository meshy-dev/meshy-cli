package files

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
)

// Asset kinds. Image-like kinds (image, thumbnail, texture, depth_map) take
// their extension from what the server sends; the others keep the format
// the task declares.
const (
	KindModel     = "model"
	KindTexture   = "texture"
	KindThumbnail = "thumbnail"
	KindImage     = "image"
	KindDepthMap  = "depth_map"
	KindRig       = "rig"
	KindAnimation = "animation"
	KindMotion    = "motion"
	KindFile      = "file"
)

// Asset is one file a task produced: one URL in its output.
type Asset struct {
	// Key is where the URL is in the task's output, dotted:
	// model_urls.glb, texture_urls.0.base_color, thumbnail_url,
	// basic_animations.walking_glb_url. meshy download --asset takes it.
	Key  string `json:"key"`
	Kind string `json:"kind"`
	// Format is the file's format as the task declares it ("glb"), or ""
	// when only the content tells.
	Format string `json:"format"`
	// Name is the file name in an output directory.
	Name string `json:"name"`
	// Needs are the keys of the files it needs beside it: an OBJ's MTL and
	// the textures the MTL names.
	Needs []string `json:"needs"`
	URL   string   `json:"-"`
	// gated marks a file whose link the task object came without and the
	// API's download operation hands out (Request.Link); its URL is empty
	// until that link is asked for.
	gated bool
}

// Skip is an asset a download left on the server, and why.
type Skip struct {
	Key    string `json:"key"`
	Reason string `json:"reason"`
}

// Why a download left an asset on the server.
const (
	SkipEmbeddedTextures = "embedded_textures"  // every model saved carries its textures
	SkipBundledAnimation = "bundled_animation"  // a walking or running clip rigging adds
	SkipAlternateFormat  = "alternate_format"   // the FBX of a result that also came as GLB
	SkipPreRemesh        = "pre_remesh_variant" // the model before remeshing
	SkipExtraThumbnail   = "extra_thumbnail"    // a preview besides the primary one
	SkipNotSelected      = "not_selected"       // not asked for
)

// formatSuffixes are the formats a field named like animation_glb_url
// declares by its name.
var formatSuffixes = []string{"glb", "gltf", "fbx", "obj", "usdz", "stl", "3mf", "blend", "vox", "bvh", "png", "jpg", "jpeg", "webp"}

// Assets lists the files of a task: every http(s) URL in its output, in
// the order of their keys, except those under a task_error, which link to
// the documentation of an error. Where a URL is decides its key, kind and
// file name, so a field the CLI does not know yet is still listed, as a
// file.
func Assets(task json.RawMessage) ([]Asset, error) {
	var t struct {
		Output json.RawMessage `json:"output"`
	}
	if err := json.Unmarshal(task, &t); err != nil {
		return nil, fmt.Errorf("the task is not a JSON object: %v", err)
	}
	var out any
	if len(t.Output) > 0 {
		dec := json.NewDecoder(bytes.NewReader(t.Output))
		dec.UseNumber()
		if err := dec.Decode(&out); err != nil {
			return nil, fmt.Errorf("the task's output is not JSON: %v", err)
		}
	}
	o, _ := out.(map[string]any)
	motionFormat, _ := o["motion_format"].(string)

	var assets []Asset
	var walk func(v any, at []string)
	walk = func(v any, at []string) {
		switch v := v.(type) {
		case string:
			if isURL(v) {
				assets = append(assets, classify(at, v, motionFormat))
			}
		case map[string]any:
			keys := make([]string, 0, len(v))
			for k := range v {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			for _, k := range keys {
				if k == "task_error" {
					continue
				}
				walk(v[k], append(slices.Clone(at), k))
			}
		case []any:
			for i, item := range v {
				walk(item, append(slices.Clone(at), strconv.Itoa(i)))
			}
		}
	}
	walk(o, nil)
	nameTextures(assets)
	uniqueNames(assets)
	linkOBJ(assets)
	return assets, nil
}

func isURL(s string) bool {
	l := strings.ToLower(s)
	return strings.HasPrefix(l, "https://") || strings.HasPrefix(l, "http://")
}

// classify names the asset at a path of the output.
func classify(at []string, u, motionFormat string) Asset {
	a := Asset{Key: strings.Join(at, "."), URL: u, Kind: KindFile}
	last := at[len(at)-1]
	switch {
	case at[0] == "model_urls" && len(at) == 2 && last == "pre_remeshed_glb":
		a.Kind, a.Format, a.Name = KindModel, "glb", "model.pre_remeshed.glb"
	case at[0] == "model_urls" && len(at) == 2:
		a.Kind, a.Name = KindModel, "model."+safeName(last, "file")
		if extOf(a.Name) == strings.ToLower(last) {
			a.Format = strings.ToLower(last)
		}
	case at[0] == "texture_urls" && len(at) == 3:
		// Named for real by nameTextures.
		a.Kind, a.Format = KindTexture, "png"
		a.Name = "texture_" + at[1] + "_" + safeName(last, "map") + ".png"
	case at[0] == "low_poly" && len(at) == 3 && at[1] == "model_urls":
		a.Kind, a.Name = KindModel, "model.low_poly."+safeName(last, "file")
		if extOf(a.Name) == strings.ToLower(last) {
			a.Format = strings.ToLower(last)
		}
	case a.Key == "low_poly.thumbnail_url":
		a.Kind, a.Format, a.Name = KindThumbnail, "png", "thumbnail.low_poly.png"
	case a.Key == "thumbnail_url":
		a.Kind, a.Format, a.Name = KindThumbnail, "png", "thumbnail.png"
	case a.Key == "alpha_thumbnail_url":
		a.Kind, a.Format, a.Name = KindThumbnail, "png", "thumbnail_alpha.png"
	case at[0] == "thumbnail_urls" && len(at) == 2:
		a.Kind, a.Format, a.Name = KindThumbnail, "png", "thumbnail_"+safeName(last, "view")+".png"
	case at[0] == "image_urls" && len(at) == 2:
		a.Kind, a.Name = KindImage, "image_"+last
	case a.Key == "depth_map_url":
		a.Kind, a.Format, a.Name = KindDepthMap, "png", "depth_map.png"
	case a.Key == "motion_url":
		a.Kind, a.Name = KindMotion, "motion"
		if f := strings.ToLower(motionFormat); f != "" && extOf("x."+f) == f {
			a.Format, a.Name = f, "motion."+f
		}
	case strings.HasSuffix(last, "_url"):
		field := strings.TrimSuffix(last, "_url")
		stem := field
		for _, f := range formatSuffixes {
			if s, ok := strings.CutSuffix(stem, "_"+f); ok {
				stem, a.Format = s, f
				break
			}
		}
		a.Name = safeName(stem, "file")
		if a.Format != "" {
			a.Name += "." + a.Format
		}
		switch {
		case strings.HasPrefix(field, "rigged_character_"):
			a.Kind = KindRig
		case at[0] == "basic_animations", strings.HasPrefix(field, "animation_"), strings.HasPrefix(field, "processed_"):
			a.Kind = KindAnimation
		}
	default:
		a.Name = safeName(strings.Join(at, "_"), "file")
	}
	return a
}

// nameTextures saves each texture under the name the server serves it by,
// when that name is a plain image file name no other texture has: an MTL
// (or an FBX) names its textures that way, so the model loads with the
// files beside it. A texture whose served name does not qualify keeps the
// name classify gave it.
func nameTextures(assets []Asset) {
	served := map[string]int{}
	names := map[int]string{}
	for i, a := range assets {
		if a.Kind != KindTexture {
			continue
		}
		u, err := url.Parse(a.URL)
		if err != nil {
			continue
		}
		base := path.Base(u.Path)
		switch extOf(base) {
		case "png", "jpg", "jpeg", "webp":
			if safeName(base, "") == base {
				names[i] = base
				served[base]++
			}
		}
	}
	for i, name := range names {
		if served[name] == 1 {
			assets[i].Name, assets[i].Format = name, extOf(name)
		}
	}
}

// uniqueNames renames an asset whose name another asset already took: it
// gets its key as its name.
func uniqueNames(assets []Asset) {
	seen := map[string]bool{"meta.json": true}
	for i := range assets {
		name := strings.ToLower(assets[i].Name)
		if seen[name] {
			ext := ""
			if assets[i].Format != "" {
				ext = "." + assets[i].Format
			}
			assets[i].Name = safeName(strings.ReplaceAll(assets[i].Key, ".", "_"), "file") + ext
			name = strings.ToLower(assets[i].Name)
		}
		seen[name] = true
	}
}

// linkOBJ makes a text OBJ need its MTL, and, through the MTL, every
// texture of the task.
func linkOBJ(assets []Asset) {
	obj := slices.IndexFunc(assets, func(a Asset) bool { return a.Key == "model_urls.obj" })
	if obj < 0 || !slices.ContainsFunc(assets, func(a Asset) bool { return a.Key == "model_urls.mtl" }) {
		return
	}
	needs := []string{"model_urls.mtl"}
	for _, a := range assets {
		if a.Kind == KindTexture {
			needs = append(needs, a.Key)
		}
	}
	assets[obj].Needs = needs
}

// lowPoly says whether a is a file of the low-poly model a 3D task made
// besides its result (output.low_poly).
func lowPoly(a Asset) bool { return strings.HasPrefix(a.Key, "low_poly.") }

// selfContained are the model formats whose file carries its textures, or
// has none to carry.
var selfContained = map[string]bool{"glb": true, "usdz": true, "stl": true, "3mf": true, "vox": true}

// DefaultSelection is what -o saves: every model format the task produced,
// the low-poly model's included, the primary preview, images, the depth
// map, motion and other results, and the GLB of a rig or animation. It
// leaves on the server the walking and running clips rigging adds, the FBX
// of a result that also came as GLB, textures every saved model already
// carries, the model before remeshing and the previews besides the primary
// one. A task with nothing else keeps everything.
func DefaultSelection(assets []Asset) (selected []Asset, skipped []Skip) {
	has := map[string]bool{}
	for _, a := range assets {
		has[a.Key] = true
	}
	var models []Asset
	for _, a := range assets {
		// The textures are the detailed model's: whether they are saved
		// goes by its files alone.
		if a.Kind == KindModel && a.Key != "model_urls.pre_remeshed_glb" && !lowPoly(a) {
			models = append(models, a)
		}
	}
	texturesCarried := len(models) > 0 && !slices.ContainsFunc(models, func(a Asset) bool { return !selfContained[a.Format] })
	reason := func(a Asset) string {
		switch {
		case strings.HasPrefix(a.Key, "basic_animations."):
			return SkipBundledAnimation
		case a.Kind == KindTexture && texturesCarried:
			return SkipEmbeddedTextures
		case a.Key == "model_urls.pre_remeshed_glb" && len(models) > 0:
			return SkipPreRemesh
		case a.Kind == KindThumbnail && a.Key != "thumbnail_url" && has["thumbnail_url"]:
			return SkipExtraThumbnail
		case strings.HasSuffix(a.Key, "_fbx_url") && has[strings.TrimSuffix(a.Key, "_fbx_url")+"_glb_url"]:
			return SkipAlternateFormat
		}
		return ""
	}
	for _, a := range assets {
		if r := reason(a); r != "" {
			skipped = append(skipped, Skip{Key: a.Key, Reason: r})
		} else {
			selected = append(selected, a)
		}
	}
	if len(selected) == 0 {
		return slices.Clone(assets), nil
	}
	return selected, skipped
}
