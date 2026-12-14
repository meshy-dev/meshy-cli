package build

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/meshy-dev/meshy-cli/apiv2/spec"
)

// lockFile is spec/lock.json: the spec's version and digest, and the address
// it was copied from.
type lockFile struct {
	Version string          `json:"version"`
	SHA256  string          `json:"sha256"`
	Sources json.RawMessage `json:"sources"`
}

func sha256Hex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// checkSpec runs the checks that need no knowledge of what is internal: the
// lock matches the file, and the spec passes spec.Lint (only allowed
// extensions, no text naming an issue-tracker key, every operation a /v2/
// operation with an operationId of its own).
func checkSpec(specBytes, lockBytes []byte) (*spec.Document, *lockFile, []string) {
	var problems []string
	var lock lockFile
	if err := json.Unmarshal(lockBytes, &lock); err != nil {
		return nil, nil, []string{"spec/lock.json: " + err.Error()}
	}
	if got := sha256Hex(specBytes); got != lock.SHA256 {
		problems = append(problems, fmt.Sprintf("spec/lock.json: sha256 %s, but spec/openapi.v2.json hashes to %s", lock.SHA256, got))
	}
	doc, err := spec.Decode(specBytes)
	if err != nil {
		return nil, nil, append(problems, "spec/openapi.v2.json: "+err.Error())
	}
	if ver := doc.Version(); ver != lock.Version {
		problems = append(problems, fmt.Sprintf("spec/lock.json: version %q, but the spec's info.version is %q", lock.Version, ver))
	}
	return doc, &lock, append(problems, doc.Lint()...)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
