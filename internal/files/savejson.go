package files

import (
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// SaveJSON writes a JSON body the API returned to a new file at target, as
// sent but indented by two spaces, and returns the file's real path and
// size. It never overwrites, and the file must land inside workspace (when
// set) or else inside the directory target names.
func SaveJSON(target, workspace string, body []byte, label string) (string, int, error) {
	abs, err := filepath.Abs(target)
	if err != nil {
		return "", 0, pathError("resolve", target, err)
	}
	root := workspace
	if root == "" {
		root = filepath.Dir(abs)
	}
	real, err := within(abs, root, label)
	if err != nil {
		return "", 0, err
	}
	var buf bytes.Buffer
	if err := json.Indent(&buf, body, "", "  "); err != nil {
		return "", 0, output.Errorf(output.CodeProtocol, "the response is not JSON: %v", err)
	}
	buf.WriteByte('\n')
	if _, err := writeFile(real, buf.Bytes(), false); err != nil {
		if errors.Is(err, errExists) {
			return "", 0, &output.Error{
				Code:     output.CodeLocalIO,
				Message:  "refusing to overwrite existing file: " + real + " (choose another path)",
				Recovery: &output.Recovery{Action: "choose_path"},
				Err:      err,
			}
		}
		return "", 0, err
	}
	return real, buf.Len(), nil
}
