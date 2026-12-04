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
// the SUCCEEDED task came without a link (linksWithheld): Download's error
// wraps it, so a caller that knows the credential the task was read with
// can say why.
var ErrLinksWithheld = errors.New("the API sent no link to the task's files")

// linksWithheld reports whether a SUCCEEDED task's output has file fields
// (a model_urls, an animation_glb_url) but links nothing besides previews:
// the API leaves the links out like that for a credential without the
// permission to download files, and for a task whose files only the
// website hands out.
func linksWithheld(task json.RawMessage, assets []Asset) bool {
	if slices.ContainsFunc(assets, func(a Asset) bool { return a.Kind != KindThumbnail }) {
		return false
	}
	var t struct {
		Output map[string]json.RawMessage `json:"output"`
	}
	// A task the caller already read; an output that does not decode is
	// one this check has nothing to say about.
	_ = json.Unmarshal(task, &t)
	return hasFileField(t.Output)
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

// WithheldCauses says why the API leaves out a task's file links, when the
// CLI cannot tell which applies.
const WithheldCauses = "The API leaves out the links to a task's files for a credential without the permission to download them (asset:file:download), " +
	"such as an API key created without it, and for some tasks whose files only the Meshy website hands out"

// withheldError is the error of a download of a task whose links were left
// out (linksWithheld), raised before any file is fetched. previews says
// whether its previews came with links; rerun saves the same task's files,
// never creating another.
func withheldError(taskID string, previews bool, rerun string) *output.Error {
	msg := fmt.Sprintf("the API sent no link to the files of task %s", taskID)
	if previews {
		msg += ", only to its previews"
	}
	hint := WithheldCauses + "."
	if rerun != "" {
		// rerun keeps this run's credential flags, so it is the credential
		// this run used that needs the permission.
		hint = WithheldCauses + ". Once the credential this command used can download them, save the files of task " + taskID + " with: " + rerun
	}
	return &output.Error{
		Code:    output.CodeServer,
		Message: msg + " (nothing was downloaded)",
		Hint:    hint,
		Err:     ErrLinksWithheld,
	}
}
