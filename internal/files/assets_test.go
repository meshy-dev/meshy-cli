package files

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// v2 task objects of the shapes GET /v2/tasks/{id} returns, by type.
const (
	imageTo3DTextured = `{"id":"t1","type":"image-to-3d","status":"SUCCEEDED","output":{
		"model_urls":{"glb":"https://f.test/o/model.glb?sig=1","obj":"https://f.test/o/model.obj","mtl":"https://f.test/o/model.mtl","3mf":"https://f.test/o/model.3mf","pre_remeshed_glb":"https://f.test/o/pre.glb"},
		"thumbnail_url":"https://f.test/o/preview.png",
		"thumbnail_urls":{"front":"https://f.test/o/front.png","back":"https://f.test/o/back.png"},
		"texture_urls":[{"base_color":"https://f.test/o/texture_0.png","metallic":null,"normal":"https://f.test/o/texture_0_normal.png"}]}}`
	glbOnly = `{"id":"t2","type":"text-to-3d","status":"SUCCEEDED","output":{
		"model_urls":{"glb":"https://f.test/o/model.glb"},"thumbnail_url":"https://f.test/o/preview.png","alpha_thumbnail_url":"https://f.test/o/alpha.png",
		"texture_urls":[{"base_color":"https://f.test/o/texture_0.png"}]}}`
	rig = `{"id":"t3","type":"rig","status":"SUCCEEDED","output":{
		"rigged_character_glb_url":"https://f.test/o/rigged.glb","rigged_character_fbx_url":"https://f.test/o/rigged.fbx",
		"basic_animations":{"walking_glb_url":"https://f.test/o/walk.glb","walking_armature_glb_url":"https://f.test/o/walk_a.glb","running_fbx_url":"https://f.test/o/run.fbx"}}}`
	animate = `{"id":"t4","type":"animate","status":"SUCCEEDED","output":{
		"animation_glb_url":"https://f.test/o/a.glb","animation_fbx_url":"https://f.test/o/a.fbx","processed_usdz_url":"https://f.test/o/a.usdz",
		"processed_armature_fbx_url":null,"processed_animation_fps_fbx_url":"https://f.test/o/a30.fbx"}}`
	reliefDepthOnly = `{"id":"t5","type":"relief","status":"SUCCEEDED","output":{"model_urls":{},"depth_map_url":"https://f.test/o/depth.png","thumbnail_url":null}}`
	motion          = `{"id":"t6","type":"text-to-motion","status":"SUCCEEDED","output":{"motion_url":"https://f.test/o/clip","motion_format":"bvh","duration_ms":4000,"mode":"swift"}}`
	images          = `{"id":"t7","type":"image-to-image","status":"SUCCEEDED","output":{"image_urls":["https://f.test/u/image_0","https://f.test/u/image_1"]}}`
	analyze         = `{"id":"t8","type":"print-analyze","status":"SUCCEEDED","output":{"printability":{"status":"ok","issue_count":0}}}`
	running         = `{"id":"t9","type":"rig","status":"IN_PROGRESS","output":null}`
	withLowPoly     = `{"id":"t10","type":"text-to-3d","status":"SUCCEEDED","output":{
		"model_urls":{"glb":"https://f.test/o/model.glb"},"thumbnail_url":"https://f.test/o/preview.png",
		"texture_urls":[{"base_color":"https://f.test/o/texture_0.png"}],
		"low_poly":{"id":"lp","status":"SUCCEEDED","model_urls":{"glb":"https://f.test/o/low.glb","fbx":"https://f.test/o/low.fbx"},
			"thumbnail_url":"https://f.test/o/low.png","task_error":null}}}`
	lowPolyFailed = `{"id":"t11","type":"image-to-3d","status":"SUCCEEDED","output":{
		"model_urls":{"glb":"https://f.test/o/model.glb"},
		"low_poly":{"id":null,"status":"FAILED","model_urls":null,"thumbnail_url":null,
			"task_error":{"message":"m","doc_url":"https://docs.meshy.ai/errors/x"}}}}`
)

type assetRow struct{ key, kind, format, name string }

func rows(t *testing.T, task string) []assetRow {
	t.Helper()
	assets, err := Assets(json.RawMessage(task))
	if err != nil {
		t.Fatal(err)
	}
	var out []assetRow
	for _, a := range assets {
		out = append(out, assetRow{a.Key, a.Kind, a.Format, a.Name})
	}
	return out
}

func TestAssets(t *testing.T) {
	cases := map[string]struct {
		task string
		want []assetRow
	}{
		"models, textures under their served names, previews": {imageTo3DTextured, []assetRow{
			{"model_urls.3mf", "model", "3mf", "model.3mf"},
			{"model_urls.glb", "model", "glb", "model.glb"},
			{"model_urls.mtl", "model", "mtl", "model.mtl"},
			{"model_urls.obj", "model", "obj", "model.obj"},
			{"model_urls.pre_remeshed_glb", "model", "glb", "model.pre_remeshed.glb"},
			{"texture_urls.0.base_color", "texture", "png", "texture_0.png"},
			{"texture_urls.0.normal", "texture", "png", "texture_0_normal.png"},
			{"thumbnail_url", "thumbnail", "png", "thumbnail.png"},
			{"thumbnail_urls.back", "thumbnail", "png", "thumbnail_back.png"},
			{"thumbnail_urls.front", "thumbnail", "png", "thumbnail_front.png"},
		}},
		"rig and its bundled clips": {rig, []assetRow{
			{"basic_animations.running_fbx_url", "animation", "fbx", "running.fbx"},
			{"basic_animations.walking_armature_glb_url", "animation", "glb", "walking_armature.glb"},
			{"basic_animations.walking_glb_url", "animation", "glb", "walking.glb"},
			{"rigged_character_fbx_url", "rig", "fbx", "rigged_character.fbx"},
			{"rigged_character_glb_url", "rig", "glb", "rigged_character.glb"},
		}},
		"animation and its post-processed files": {animate, []assetRow{
			{"animation_fbx_url", "animation", "fbx", "animation.fbx"},
			{"animation_glb_url", "animation", "glb", "animation.glb"},
			{"processed_animation_fps_fbx_url", "animation", "fbx", "processed_animation_fps.fbx"},
			{"processed_usdz_url", "animation", "usdz", "processed.usdz"},
		}},
		"depth map only":                    {reliefDepthOnly, []assetRow{{"depth_map_url", "depth_map", "png", "depth_map.png"}}},
		"motion in its declared format":     {motion, []assetRow{{"motion_url", "motion", "bvh", "motion.bvh"}}},
		"images whose format the host says": {images, []assetRow{{"image_urls.0", "image", "", "image_0"}, {"image_urls.1", "image", "", "image_1"}}},
		"a verdict, no files":               {analyze, nil},
		"a low-poly model beside the result": {withLowPoly, []assetRow{
			{"low_poly.model_urls.fbx", "model", "fbx", "model.low_poly.fbx"},
			{"low_poly.model_urls.glb", "model", "glb", "model.low_poly.glb"},
			{"low_poly.thumbnail_url", "thumbnail", "png", "thumbnail.low_poly.png"},
			{"model_urls.glb", "model", "glb", "model.glb"},
			{"texture_urls.0.base_color", "texture", "png", "texture_0.png"},
			{"thumbnail_url", "thumbnail", "png", "thumbnail.png"},
		}},
		"a low-poly model that failed: its error's link is not a file": {lowPolyFailed, []assetRow{
			{"model_urls.glb", "model", "glb", "model.glb"},
		}},
		"a task still running": {running, nil},
		"an output field the CLI does not know": {`{"id":"t","output":{"preview_gif_url":"https://f.test/p.gif","frames":["https://f.test/0.png"]}}`, []assetRow{
			{"frames.0", "file", "", "frames_0"},
			{"preview_gif_url", "file", "", "preview_gif"},
		}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if got := rows(t, c.task); !slices.Equal(got, c.want) {
				t.Errorf("assets =\n%v\nwant\n%v", got, c.want)
			}
		})
	}
}

func TestTexturesKeepStableNamesWhenServedNamesClash(t *testing.T) {
	task := `{"id":"t","output":{"model_urls":{"obj":"https://f.test/model.obj","mtl":"https://f.test/model.mtl"},"texture_urls":[
		{"base_color":"https://f.test/a/texture.png"},{"base_color":"https://f.test/b/texture.png"},{"base_color":"https://f.test/c/tex%20ture.png"}]}}`
	var names []string
	for _, r := range rows(t, task) {
		if r.kind == "texture" {
			names = append(names, r.name)
		}
	}
	want := []string{"texture_0_base_color.png", "texture_1_base_color.png", "texture_2_base_color.png"}
	if !slices.Equal(names, want) {
		t.Errorf("texture names = %q, want %q", names, want)
	}
}

func TestOBJNeedsItsMTLAndTextures(t *testing.T) {
	assets, err := Assets(json.RawMessage(imageTo3DTextured))
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range assets {
		var want []string
		if a.Key == "model_urls.obj" {
			want = []string{"model_urls.mtl", "texture_urls.0.base_color", "texture_urls.0.normal"}
		}
		if !slices.Equal(a.Needs, want) {
			t.Errorf("%s needs %q, want %q", a.Key, a.Needs, want)
		}
	}
	// Without an MTL, an OBJ has no materials to need.
	assets, _ = Assets(json.RawMessage(`{"id":"t","output":{"model_urls":{"obj":"https://f.test/m.obj"},"texture_urls":[{"base_color":"https://f.test/t.png"}]}}`))
	if len(assets[0].Needs) != 0 {
		t.Errorf("an OBJ without an MTL needs %q", assets[0].Needs)
	}
}

func TestDefaultSelection(t *testing.T) {
	cases := map[string]struct {
		task    string
		want    []string
		skipped []Skip
	}{
		"an OBJ keeps the textures": {imageTo3DTextured,
			[]string{"model_urls.3mf", "model_urls.glb", "model_urls.mtl", "model_urls.obj", "texture_urls.0.base_color", "texture_urls.0.normal", "thumbnail_url"},
			[]Skip{{"model_urls.pre_remeshed_glb", SkipPreRemesh}, {"thumbnail_urls.back", SkipExtraThumbnail}, {"thumbnail_urls.front", SkipExtraThumbnail}}},
		"a GLB carries its textures": {glbOnly,
			[]string{"model_urls.glb", "thumbnail_url"},
			[]Skip{{"alpha_thumbnail_url", SkipExtraThumbnail}, {"texture_urls.0.base_color", SkipEmbeddedTextures}}},
		"a rig in GLB, without the bundled clips": {rig,
			[]string{"rigged_character_glb_url"},
			[]Skip{{"basic_animations.running_fbx_url", SkipBundledAnimation}, {"basic_animations.walking_armature_glb_url", SkipBundledAnimation}, {"basic_animations.walking_glb_url", SkipBundledAnimation}, {"rigged_character_fbx_url", SkipAlternateFormat}}},
		"an animation in GLB, with its post-processed files": {animate,
			[]string{"animation_glb_url", "processed_animation_fps_fbx_url", "processed_usdz_url"},
			[]Skip{{"animation_fbx_url", SkipAlternateFormat}}},
		"the low-poly model, without the textures the GLB carries": {withLowPoly,
			[]string{"low_poly.model_urls.fbx", "low_poly.model_urls.glb", "model_urls.glb", "thumbnail_url"},
			[]Skip{{"low_poly.thumbnail_url", SkipExtraThumbnail}, {"texture_urls.0.base_color", SkipEmbeddedTextures}}},
		"textures alone are kept": {`{"id":"t","output":{"texture_urls":[{"base_color":"https://f.test/t.png"}]}}`,
			[]string{"texture_urls.0.base_color"}, nil},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			assets, err := Assets(json.RawMessage(c.task))
			if err != nil {
				t.Fatal(err)
			}
			selected, skipped := DefaultSelection(assets)
			if got := keys(selected); !slices.Equal(got, c.want) {
				t.Errorf("selected = %q, want %q", got, c.want)
			}
			if !slices.Equal(skipped, c.skipped) {
				t.Errorf("skipped = %v, want %v", skipped, c.skipped)
			}
		})
	}
}

// Every file link the spec gives a task type is read under a known rule:
// none falls back to a plain file. A field added to the spec that no rule
// knows fails here, so a person decides its name and whether -o saves it.
func TestEverySpecFileHasARule(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "spec", "openapi.v2.json"))
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Components struct {
			Schemas map[string]any `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(b, &spec); err != nil {
		t.Fatal(err)
	}
	schemas := spec.Components.Schemas
	resolve := func(s map[string]any) map[string]any {
		for s["$ref"] != nil {
			s = schemas[strings.TrimPrefix(s["$ref"].(string), "#/components/schemas/")].(map[string]any)
		}
		return s
	}
	// example fills a schema with a link in every uri string, and records
	// where under output each one went: the keys Assets must find.
	var want map[string]bool
	var example func(s map[string]any, at []string) any
	example = func(s map[string]any, at []string) any {
		s = resolve(s)
		for _, k := range []string{"allOf", "oneOf", "anyOf"} {
			if list, ok := s[k].([]any); ok {
				merged := map[string]any{}
				for _, sub := range list {
					v := example(sub.(map[string]any), at)
					if m, ok := v.(map[string]any); ok {
						for k, v := range m {
							merged[k] = v
						}
					} else if v != nil && len(merged) == 0 {
						return v
					}
				}
				return merged
			}
		}
		if props, ok := s["properties"].(map[string]any); ok {
			m := map[string]any{}
			for k, p := range props {
				if v := example(p.(map[string]any), append(slices.Clone(at), k)); v != nil {
					m[k] = v
				}
			}
			return m
		}
		if items, ok := s["items"].(map[string]any); ok {
			if v := example(items, append(slices.Clone(at), "0")); v != nil {
				return []any{v}
			}
		}
		// A map of links keyed by format, such as the low-poly model's
		// model_urls.
		if more, ok := s["additionalProperties"].(map[string]any); ok {
			if v := example(more, append(slices.Clone(at), "glb")); v != nil {
				return map[string]any{"glb": v}
			}
		}
		if s["format"] == "uri" {
			// A link under a task_error is the error's documentation, not
			// a file.
			if len(at) > 1 && at[0] == "output" && !slices.Contains(at, "task_error") {
				want[strings.Join(at[1:], ".")] = true
			}
			return "https://f.test/" + strings.Join(at, "/")
		}
		return nil
	}

	mapping := resolve(map[string]any{"$ref": "#/components/schemas/Task"})["discriminator"].(map[string]any)["mapping"].(map[string]any)
	if len(mapping) < 21 {
		t.Fatalf("the spec's Task maps %d types; want the 21 of v2", len(mapping))
	}
	files := 0
	for typ, ref := range mapping {
		want = map[string]bool{}
		task := example(map[string]any{"$ref": ref}, nil).(map[string]any)
		task["id"], task["type"] = "t", typ
		if task["output"] != nil {
			out := task["output"].(map[string]any)
			if _, ok := out["motion_format"]; ok {
				out["motion_format"] = "fbx"
			}
		}
		raw, _ := json.Marshal(task)
		assets, err := Assets(raw)
		if err != nil {
			t.Fatalf("%s: %v", typ, err)
		}
		got := map[string]bool{}
		for _, a := range assets {
			files++
			got[a.Key] = true
			if a.Kind == KindFile {
				t.Errorf("%s: output.%s has no rule (saved as %s)", typ, a.Key, a.Name)
			}
		}
		for k := range want {
			if !got[k] {
				t.Errorf("%s: output.%s is a link in the spec, and Assets left it out", typ, k)
			}
		}
		for k := range got {
			if !want[k] {
				t.Errorf("%s: Assets listed %s, which the spec has no link at", typ, k)
			}
		}
	}
	if files == 0 {
		t.Fatal("the spec gave no file links")
	}
}
