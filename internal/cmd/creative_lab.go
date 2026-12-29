package cmd

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/meshy-dev/meshy-cli/internal/catalog"
	"github.com/meshy-dev/meshy-cli/internal/files"
)

// Creative Lab makes physical products from a photo, in two stages
// (prototype, then build) or, for fidget-collapsible, one. Its API is at
// /openapi/creative-lab/<product>/v1: it has no v2 and is not in the v2
// reference the catalog is generated from, so its commands are described
// here, after its API reference, and run through the same code as the
// generated ones.

// clProduct is a two-stage Creative Lab product.
type clProduct struct {
	name  string // its path segment and command name
	label string
	// What each stage makes.
	prototype, build string
	// noRemoveBackground: the prototype takes no remove_background.
	noRemoveBackground bool
	// Prototype and build parameters besides image_url, name,
	// remove_background, input_task_id and options.
	protoParams, buildParams []catalog.Param
	// options is the schema of the build's options; nil when it takes none.
	options map[string]any
	// formats are the build's output formats, the default first.
	formats []string
	// objZip: model_urls.obj is a ZIP bundle, not an OBJ file.
	objZip bool
}

func figureLike(name, label, style string) clProduct {
	return clProduct{name: name, label: label, prototype: style + " concept image",
		build: "textured " + label + ": GLB, OBJ with its MTL, and a base-color texture"}
}

var reliefOptions = clObject(map[string]any{
	"badge_shape":       clEnum("circle", "rounded-rect", "hexagon", "shield", "star"),
	"size_mm":           clType("number"),
	"relief_height_mm":  clType("number"),
	"relief_offset_mm":  clType("number"),
	"base_thickness_mm": clType("number"),
	"has_closed_back":   clType("boolean"),
	"relief_curve":      clEnum("linear", "gamma", "s-curve"),
	"curve_param":       clType("number"),
	"invert_depth":      clType("boolean"),
	"smoothing":         clType("number"),
	"relief_scale":      clType("number"),
	"depth_threshold":   clType("number"),
	"remove_background": clType("boolean"),
	"export_resolution": clType("integer"),
})

// clProducts are the two-stage products the API reference documents.
var clProducts = []clProduct{
	figureLike("figure", "figure", "styled"),
	figureLike("vinyl-figure", "vinyl figure", "big-head vinyl figure"),
	figureLike("brick-figure", "brick figure", "brick minifigure"),
	{
		name: "keycap", label: "keycap",
		prototype:   "keycap design render, with candidate ids for the build",
		build:       "keycap: GLB and an OBJ bundle (zip), in real-world millimeters",
		buildParams: []catalog.Param{clParam("candidate-id", "candidate_id", clType("string"), true, "The candidate to build, one of the prototype's candidate_ids.")},
		options: clObject(map[string]any{
			"base_model":         clEnum("cherry-mx-1x1-r1"),
			"head_size_mm":       clType("number"),
			"vertical_offset_mm": clType("number"),
		}),
	},
	{
		name: "fidget-pixel", label: "fidget pixel",
		prototype:          "pixel-art image of the subject",
		build:              "pixel board: one 3MF with one object per piece",
		noRemoveBackground: true,
		protoParams:        []catalog.Param{clParam("type", "type", clEnum("person", "other"), true, "What the photo shows: person (a chibi sprite) or other (a bead-art icon).")},
		options: clObject(map[string]any{
			"shape":           clEnum("square", "hex"),
			"grid_size":       clType("integer"),
			"piece_size_mm":   clType("integer"),
			"color_count":     clType("integer"),
			"piece_height_mm": clType("integer"),
		}),
		formats: []string{"3mf"},
	},
	{
		name: "lamp", label: "lamp",
		prototype:   "concept image plus a hollow matte-white lampshade GLB",
		build:       "printable lamp: lamp_stl (and base_stl with a light-source preset) or bundle_zip",
		protoParams: []catalog.Param{clParam("image-subject", "image_subject", clDefault(clEnum("character", "landscape"), "character"), false, "What the photo shows.")},
		buildParams: []catalog.Param{clParam("include-result-json", "options.include_result_json", clDefault(clType("boolean"), false), false, "Add result.json to the bundle, which needs --model-format zip.")},
		options: clObject(map[string]any{
			"diameter_mm":         clType("number"),
			"thickness_mm":        clType("number"),
			"cut_amount_percent":  clType("number"),
			"light_source_preset": clEnum("bambu_mh001_60mm", "none"),
			"fixture_offset_x_mm": clType("number"),
			"fixture_offset_z_mm": clType("number"),
			"rotate_x_deg":        clType("number"),
			"rotate_y_deg":        clType("number"),
			"rotate_z_deg":        clType("number"),
			"include_result_json": clType("boolean"),
		}),
		formats: []string{"stl", "zip"},
	},
	{
		name: "keychain", label: "keychain",
		prototype:   "styled concept image of the keychain",
		build:       "relief keychain: glb, obj (a ZIP bundle with model.obj, model.mtl and texture.png) or bundle_zip",
		protoParams: []catalog.Param{clParam("name-text", "name_text", clType("string"), false, "A name of at most 10 characters printed on the face as a flat colored detail, which the build keeps (--name only labels the task).")},
		options:     reliefOptions,
		formats:     []string{"glb", "obj", "zip"},
		objZip:      true,
	},
	{
		name: "fridge-magnet", label: "fridge magnet",
		prototype: "styled concept image of the magnet",
		build:     "relief fridge magnet: glb, obj (a ZIP bundle with model.obj, model.mtl and texture.png) or bundle_zip",
		options:   reliefOptions,
		formats:   []string{"glb", "obj", "zip"},
		objZip:    true,
	},
}

const clNameUsage = "A label for the task in task lists, at most 100 characters; it does not appear on the product."

func clType(t string) map[string]any { return map[string]any{"type": t} }

func clEnum(values ...string) map[string]any {
	enum := make([]any, len(values))
	for i, v := range values {
		enum[i] = v
	}
	return map[string]any{"type": "string", "enum": enum}
}

// clDefault adds to schema the value the API uses when the flag is left out;
// help shows it.
func clDefault(schema map[string]any, v any) map[string]any {
	schema["default"] = v
	return schema
}

func clObject(props map[string]any) map[string]any {
	return map[string]any{"type": "object", "properties": props}
}

func clParam(name, field string, schema map[string]any, required bool, usage string) catalog.Param {
	return catalog.Param{Name: name, Field: field, In: catalog.InBody, Required: required, Description: usage, Schema: schema}
}

// clStage is one stage of a product: its tasks, read and listed under
// their own path.
type clStage struct {
	product, label string
	stage          string // "prototype" or "build"; "" for a one-stage product
}

func (s clStage) words() []string {
	w := []string{"creative-lab", s.product}
	if s.stage != "" {
		w = append(w, s.stage)
	}
	return w
}

func (s clStage) httpPath() string {
	p := "/creative-lab/" + s.product + "/v1"
	if s.stage != "" {
		p += "/" + s.stage
	}
	return p
}

func (s clStage) what() string { return strings.TrimSpace(s.label + " " + s.stage) }

func (s clStage) source(objZip bool) *taskSource {
	base, group := s.httpPath(), rootName+" "+strings.Join(s.words(), " ")
	return &taskSource{
		path:     func(id string) string { return base + "/" + url.PathEscape(id) },
		group:    group,
		download: group + " download",
		assets:   clAssets(objZip),
		cancels:  true,
	}
}

// commands are the stage's commands: create, get, list, delete (which
// cancels), wait and download.
func (s clStage) commands(create catalog.Command, objZip bool) []*cobra.Command {
	src := s.source(objZip)
	id := []catalog.Param{{Name: "id", Field: "id", In: catalog.InPath, Required: true, Description: "The task id from the create's result.", Schema: clType("string")}}
	verb := func(v, method, path, summary string) catalog.Command {
		return catalog.Command{Path: append(s.words(), v), Method: method, HTTPPath: path, Summary: summary}
	}
	get := verb("get", "GET", s.httpPath()+"/{id}", "Get a "+s.what()+" task")
	get.Args, get.Response = id, catalog.Response{Status: 200, Kind: catalog.ResponseObject}
	list := verb("list", "GET", s.httpPath(), "List your "+s.what()+" tasks, newest first by default")
	list.Response = catalog.Response{Status: 200, Kind: catalog.ResponseList}
	list.Params = []catalog.Param{
		{Name: "page-num", Field: "page_num", In: catalog.InQuery, Description: "The page to return, from 1.", Schema: clDefault(clType("integer"), 1)},
		{Name: "page-size", Field: "page_size", In: catalog.InQuery, Description: "Tasks per page.", Schema: clDefault(clType("integer"), 10)},
		{Name: "sort-by", Field: "sort_by", In: catalog.InQuery, Description: "-created_at (newest first) or +created_at.", Schema: clDefault(clEnum("-created_at", "+created_at"), "-created_at")},
	}
	del := verb("delete", "DELETE", s.httpPath()+"/{id}",
		"Cancel a "+s.what()+" task: a PENDING one is refunded, an IN_PROGRESS one is not, and a finished one cannot be canceled")
	del.Args, del.Response = id, catalog.Response{Status: 204, Kind: catalog.ResponseEmpty}

	cmds := []*cobra.Command{apiCommand(&create, src)}
	for _, c := range []catalog.Command{get, list, del} {
		cmds = append(cmds, apiCommand(&c, src))
	}
	cmds = append(cmds, newWaitCommand(src), downloadCommand(src,
		"Read the task and save its files. Without --asset or --all it saves what -o on get saves; --list shows\n"+
			"every file with its key and what -o does with it. A meta.json beside the files holds the task.",
		"  "+src.download+" 0193… -o ./out\n  "+src.download+" 0193… --list"))
	return cmds
}

func clCreate(s clStage, summary, hint string, params []catalog.Param) catalog.Command {
	slices.SortFunc(params, func(a, b catalog.Param) int { return strings.Compare(a.Name, b.Name) })
	c := catalog.Command{
		Path: append(s.words(), "create"), Method: "POST", HTTPPath: s.httpPath(),
		Summary: summary, Hint: hint, Billing: catalog.BillingMayCharge, Params: params,
		Response: catalog.Response{Status: 202, Kind: catalog.ResponseObject},
	}
	if slices.ContainsFunc(params, func(p catalog.Param) bool { return p.Field == "image_url" }) {
		c.Media = []catalog.Media{{Field: "image_url", Kind: catalog.MediaImage}}
	}
	return c
}

func clPhoto() []catalog.Param {
	return []catalog.Param{
		clParam("image-url", "image_url", clType("string"), true, "The photo, as an http(s) URL or a data URI of a jpg, jpeg, png or webp image."),
		clParam("name", "name", clType("string"), false, clNameUsage),
	}
}

func (p clProduct) prototypeCreate() catalog.Command {
	params := append(clPhoto(), p.protoParams...)
	if !p.noRemoveBackground {
		params = append(params, clParam("remove-background", "remove_background", clDefault(clType("boolean"), false), false, "Return the concept image as a transparent PNG."))
	}
	return clCreate(clStage{p.name, p.label, "prototype"}, "Create a "+p.label+" prototype from a photo",
		"Makes a "+p.prototype+" from a photo; the build takes this task's id as --input-task-id.", params)
}

func (p clProduct) buildCreate() catalog.Command {
	params := append([]catalog.Param{
		clParam("input-task-id", "input_task_id", clType("string"), true, "The SUCCEEDED prototype task of this product, created with the same API key."),
		clParam("name", "name", clType("string"), false, clNameUsage),
	}, p.buildParams...)
	if p.options != nil {
		names := slices.Sorted(maps.Keys(p.options["properties"].(map[string]any)))
		params = append(params, clParam("options", "options", p.options, false,
			"Build options as a JSON object with any of "+strings.Join(names, ", ")+" (the API reference gives their ranges)."))
	}
	if len(p.formats) > 0 {
		params = append(params, clParam("model-format", "output.format", clDefault(clEnum(p.formats...), p.formats[0]), false, "The result's format."))
	}
	return clCreate(clStage{p.name, p.label, "build"}, "Create a "+p.label+" build from a prototype",
		"Turns a SUCCEEDED prototype, created through the API with the same key, into a "+p.build+
			". It never runs the prototype again; --wait -o <dir> saves the files.", params)
}

func newCreativeLabCommand() *cobra.Command {
	names := make([]string, len(clProducts))
	for i, p := range clProducts {
		names[i] = p.name
	}
	root := &cobra.Command{
		Use:   "creative-lab",
		Short: "Make physical products from a photo: " + strings.Join(names, ", ") + " and fidget-collapsible",
		Long: "Creative Lab products are made in two stages. The prototype turns a photo into a concept image\n" +
			"(lamp also gives a lampshade GLB). The build takes a SUCCEEDED prototype, created through the API\n" +
			"with the same key, and makes the printable or textured model; a prototype made in the web app is\n" +
			"refused (404). fidget-collapsible has one stage. Each stage has create, get, list, delete (which\n" +
			"cancels), wait and download, like the tasks commands.\n\n" +
			"The Creative Lab API takes an API key: meshy auth login --with-key <msy_...>, or MESHY_API_KEY.",
		Example: "  meshy creative-lab figure prototype create --image-url ./photo.png --wait\n" +
			"  meshy creative-lab figure build create --input-task-id <prototype-id> --wait -o ./figure\n" +
			"  meshy creative-lab lamp build create --input-task-id <id> --model-format zip --options '{\"diameter_mm\":180}'\n" +
			"  meshy creative-lab keycap build create --input-task-id <prototype-id> --candidate-id <candidate-id>\n" +
			"  meshy creative-lab fidget-pixel prototype create --image-url ./pet.jpg --type other\n" +
			"  meshy creative-lab fidget-collapsible create --image-url ./photo.png",
	}
	for _, p := range clProducts {
		product := &cobra.Command{
			Use:   p.name,
			Short: fmt.Sprintf("Creative Lab %s: prototype (%s), then build (%s)", p.label, p.prototype, p.build),
		}
		for _, stage := range []struct {
			name, short string
			create      catalog.Command
		}{
			{"prototype", "Prototype stage: photo to " + p.prototype, p.prototypeCreate()},
			{"build", "Build stage: SUCCEEDED prototype to " + p.build, p.buildCreate()},
		} {
			group := &cobra.Command{Use: stage.name, Short: stage.short}
			group.AddCommand(clStage{p.name, p.label, stage.name}.commands(stage.create, p.objZip)...)
			product.AddCommand(group)
		}
		root.AddCommand(product)
	}

	collapsible := &cobra.Command{
		Use:   "fidget-collapsible",
		Short: "Creative Lab collapsible fidget, one stage: photo to a printable STL (and a preview GLB when there is one)",
	}
	s := clStage{"fidget-collapsible", "collapsible fidget", ""}
	collapsible.AddCommand(s.commands(clCreate(s, "Create a collapsible fidget from a photo",
		"Makes a printable STL from a photo in one stage; --wait -o <dir> saves it.", clPhoto()), false)...)
	root.AddCommand(collapsible)
	return root
}

// clAssetFields are the fields of a Creative Lab task that hold its files.
// The task object also carries what was sent (name, among others), so only
// these are read.
var clAssetFields = []string{"model_urls", "texture_urls", "thumbnail_url", "alpha_thumbnail_url", "thumbnail_urls", "image_urls", "process_image_urls"}

// clModelFiles name the model_urls keys that are not a format.
var clModelFiles = map[string]struct{ name, format string }{
	"model_urls.lamp_stl":   {"lamp.stl", "stl"},
	"model_urls.base_stl":   {"base.stl", "stl"},
	"model_urls.bundle_zip": {"bundle.zip", "zip"},
	"model_urls.obj_zip":    {"model.obj.zip", "zip"},
}

// clAssets lists the files of a Creative Lab task, which has them at the
// top of the task object rather than under output. With objZip,
// model_urls.obj is a ZIP bundle.
func clAssets(objZip bool) func(json.RawMessage) ([]files.Asset, error) {
	return func(task json.RawMessage) ([]files.Asset, error) {
		var t map[string]json.RawMessage
		if err := json.Unmarshal(task, &t); err != nil {
			return nil, fmt.Errorf("the task is not a JSON object: %v", err)
		}
		out := map[string]json.RawMessage{}
		for _, f := range clAssetFields {
			if v, ok := t[f]; ok {
				out[f] = v
			}
		}
		wrapped, err := json.Marshal(map[string]any{"output": out})
		if err != nil {
			return nil, err
		}
		assets, err := files.Assets(wrapped)
		if err != nil {
			return nil, err
		}
		for i := range assets {
			a := &assets[i]
			f, ok := clModelFiles[a.Key]
			if !ok && objZip && a.Key == "model_urls.obj" {
				f, ok = struct{ name, format string }{"model.obj.zip", "zip"}, true
			}
			if ok {
				a.Name, a.Format = f.name, f.format
			}
		}
		return assets, nil
	}
}
