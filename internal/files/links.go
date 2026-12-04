package files

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// ErrLinksWithheld is the cause of a download refused because every file of
// the SUCCEEDED task came without a link (missingLinks): Download's error
// wraps it, so a caller that knows its credential can say why.
var ErrLinksWithheld = errors.New("the API sent no link to the task's files")

// missingLinks says what a SUCCEEDED task should have that came without a
// link. withheld is true when its output has file fields (a model_urls, an
// animation_glb_url) but links nothing besides previews: the API leaves the
// links out like that for a credential without the permission to download
// files, and for a task whose files only the website hands out. Otherwise
// formats are the formats the task was asked to produce (input.target_formats)
// with no link in model_urls, where every format it produced has one.
func missingLinks(task json.RawMessage, assets []Asset) (withheld bool, formats []string) {
	var t struct {
		Input struct {
			TargetFormats []string `json:"target_formats"`
		} `json:"input"`
		Output map[string]json.RawMessage `json:"output"`
	}
	// A task the caller already read; a field that does not decode is one
	// this check has nothing to say about.
	_ = json.Unmarshal(task, &t)
	if !slices.ContainsFunc(assets, func(a Asset) bool { return a.Kind != KindThumbnail }) {
		return hasFileField(t.Output), nil
	}
	for _, f := range t.Input.TargetFormats {
		f = strings.ToLower(f)
		if !slices.ContainsFunc(assets, func(a Asset) bool { return a.Key == "model_urls."+f }) && !slices.Contains(formats, f) {
			formats = append(formats, f)
		}
	}
	return false, formats
}

// hasFileField reports whether output names a file other than a preview:
// a field such as model_urls or rigged_character_glb_url, whatever it holds.
func hasFileField(output map[string]json.RawMessage) bool {
	var walk func(fields map[string]json.RawMessage) bool
	walk = func(fields map[string]json.RawMessage) bool {
		for k, v := range fields {
			if strings.Contains(k, "thumbnail") {
				continue
			}
			if strings.HasSuffix(k, "_url") || strings.HasSuffix(k, "_urls") {
				return true
			}
			var nested map[string]json.RawMessage
			if json.Unmarshal(v, &nested) == nil && walk(nested) {
				return true
			}
		}
		return false
	}
	return walk(output)
}

// WithheldHint is the hint of a download refused because a task's files
// all came without a link, when the CLI cannot tell why.
const WithheldHint = "The API leaves out the links to a task's files for a credential without the permission to download them (asset:file:download), " +
	"and for some tasks whose files only the Meshy website hands out. Sign in again with meshy auth login and keep that permission, or use an API key that has it."

// missingLinksError is the error of a download of a task missing links
// (missingLinks), raised before any file is fetched.
func missingLinksError(taskID string, withheld bool, formats []string) *output.Error {
	if withheld {
		return &output.Error{
			Code:    output.CodeServer,
			Message: fmt.Sprintf("the API sent no link to the files of task %s, only previews (nothing was downloaded)", taskID),
			Hint:    WithheldHint,
			Err:     ErrLinksWithheld,
		}
	}
	return &output.Error{
		Code: output.CodeServer,
		Message: fmt.Sprintf("the API sent no link to the %s that task %s was asked to produce (nothing was downloaded)",
			strings.Join(formats, ", "), taskID),
		Hint: "To save the files it has, run meshy download with --all, or with --asset and the keys its --list shows.",
	}
}
