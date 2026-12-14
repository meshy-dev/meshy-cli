package spec

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// AllowedExtensions are the extensions a published document may carry.
// Anything else under x- fails Lint: the document is public, and only these
// are meant for clients.
var AllowedExtensions = []string{ExtScopes, ExtPagination, ExtStream, ExtUnion}

// issueKey matches an issue-tracker key such as ABC-123. Text in the
// document is written for users and agents and never names one.
var issueKey = regexp.MustCompile(`\b[A-Z]{2,5}-[0-9]+\b`)

// notIssueKeys are the words of the API reference that have the shape of an
// issue key and are not one, each named outright: a video format. A key
// elsewhere in the same text still fails Lint.
var notIssueKeys = []string{"MPEG-4"}

// Lint runs the checks a document must pass to be published, and returns
// every problem found: it is OpenAPI 3.1.x, carries no extension outside
// AllowedExtensions, no text in it names an issue-tracker key, and every
// operation is under /v2/ and has an operationId no other operation has.
func (d *Document) Lint() []string {
	var problems []string
	if oa := d.OpenAPI(); !strings.HasPrefix(oa, "3.1.") {
		problems = append(problems, fmt.Sprintf("spec: openapi %q, want 3.1.x", oa))
	}
	walk(d.root, "", func(at string, key string, val any) {
		if key != "" && strings.HasPrefix(key, "x-") && !slices.Contains(AllowedExtensions, key) {
			problems = append(problems, fmt.Sprintf("spec %s: extension %s is not allowed", at, key))
		}
		if s, ok := val.(string); ok {
			for _, m := range issueKey.FindAllString(s, -1) {
				if !slices.Contains(notIssueKeys, m) {
					problems = append(problems, fmt.Sprintf("spec %s: text names %q, which looks like an issue key", at, m))
					break
				}
			}
		}
	})

	ids := map[string]string{}
	paths, _ := d.root["paths"].(map[string]any)
	for _, p := range sortedKeys(paths) {
		if !strings.HasPrefix(p, "/v2/") {
			problems = append(problems, fmt.Sprintf("spec: path %s is not under /v2/", p))
		}
		item, _ := paths[p].(map[string]any)
		for _, m := range Methods {
			op, ok := item[m].(map[string]any)
			if !ok {
				continue
			}
			id, _ := op["operationId"].(string)
			where := strings.ToUpper(m) + " " + p
			switch {
			case id == "":
				problems = append(problems, where+": no operationId")
			case ids[id] != "":
				problems = append(problems, fmt.Sprintf("%s: operationId %s also names %s", where, id, ids[id]))
			default:
				ids[id] = where
			}
		}
	}
	return problems
}
