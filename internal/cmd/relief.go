package cmd

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/meshy-dev/meshy-cli/internal/catalog"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

// requestWarnings are warnings about a request the API accepts and bills,
// whose result is not what the request reads as. They never stop it, and
// --dry-run shows them too.
func requestWarnings(c *catalog.Command, body map[string]any) []output.Warning {
	if c.Name() == "relief.create" {
		return reliefWarnings(body)
	}
	return nil
}

// colorFormats are the relief formats that carry the photo's colors, as the
// color_mapping description in the API reference lists them.
var colorFormats = []string{"glb", "obj", "fbx", "usdz"}

func reliefWarnings(body map[string]any) []output.Warning {
	var warnings []output.Warning
	// should_generate_model false asks for the depth map alone: no model,
	// no texture. An empty target_formats gets the default GLB.
	model := body["should_generate_model"] != false
	if model && body["color_mapping"] == true {
		if formats, ok := body["target_formats"].([]any); ok && len(formats) > 0 && !slices.ContainsFunc(formats, func(f any) bool {
			s, _ := f.(string)
			return slices.Contains(colorFormats, s)
		}) {
			names := make([]string, len(formats))
			for i, f := range formats {
				names[i] = fmt.Sprint(f)
			}
			warnings = append(warnings, output.Warning{
				Code: "color_not_in_formats",
				Message: fmt.Sprintf("--color-mapping: none of the formats asked for (%s) carries color, so the model stays white; the texture comes back in texture_urls (add glb, obj, fbx or usdz for a colored model)",
					strings.Join(names, ", ")),
			})
		}
	}
	if model && body["remove_base"] == true && isZero(body["carving_depth_mm"]) {
		warnings = append(warnings, output.Warning{
			Code:    "empty_model",
			Message: "--carving-depth-mm 0 with --remove-base builds a model with no geometry, and the task is still charged",
		})
	}
	return warnings
}

// isZero says whether a number from a flag is 0.
func isZero(v any) bool {
	switch n := v.(type) {
	case json.Number:
		f, err := n.Float64()
		return err == nil && f == 0
	case float64:
		return n == 0
	}
	return false
}
