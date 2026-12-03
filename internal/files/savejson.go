package files

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// SaveJSON writes a JSON body the API returned to a new file at target, as
// sent but indented by two spaces, and returns the file's real path and
// size. It never overwrites, and the file must land inside workspace (when
// set) or else inside the directory target names; missing directories on
// the way are created. The file is created with mode 0600, less the umask,
// as 0.8.8 created it: the body can hold signed download links.
func SaveJSON(target, workspace string, body []byte, label string) (string, int, error) {
	abs, err := Abs(target)
	if err != nil {
		return "", 0, pathError("resolve", target, err)
	}
	root := filepath.Dir(abs)
	if workspace != "" {
		if root, err = Abs(workspace); err != nil {
			return "", 0, pathError("resolve", workspace, err)
		}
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
	if err := os.MkdirAll(filepath.Dir(real), 0o777); err != nil {
		return "", 0, pathError("create directory", filepath.Dir(real), err)
	}
	if _, err := writeFileMode(real, buf.Bytes(), 0o600, false); err != nil {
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
