// Package build turns the public v2 spec and the CLI overlay into the
// command catalog. cmd/catalog-gen runs it; its output is
// internal/catalog/catalog.json.
//
// Every operation in the spec becomes one command. The command path comes
// from internal/cmdpath; each query parameter, header parameter and
// top-level body field becomes a flag named after it in kebab case (a
// header's leading "X-Meshy-" is dropped); each path parameter becomes a
// positional argument. Anything the rules cannot place (a body that is not
// a JSON object, two parameters that would share a flag name, a flag or
// command the overlay also claims) fails the build, so a person decides
// rather than the generator guessing.
package build

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/meshy-dev/meshy-cli/apiv2/spec"
	"github.com/meshy-dev/meshy-cli/internal/catalog"
	"github.com/meshy-dev/meshy-cli/internal/cmdpath"
)

// Inputs are the generator's three source files.
type Inputs struct {
	Spec    []byte // spec/openapi.v2.json
	Lock    []byte // spec/lock.json
	Overlay []byte // overlay/cli.yaml
}

var flagName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// Build returns catalog.json for the inputs. The same inputs always give the
// same bytes. The error lists every problem found, one per line.
func Build(in Inputs) ([]byte, error) {
	doc, lock, problems := checkSpec(in.Spec, in.Lock)
	if doc == nil {
		return nil, joinProblems(problems)
	}
	o, err := parseOverlay(in.Overlay)
	if err != nil {
		return nil, joinProblems(append(problems, err.Error()))
	}

	var cmds []catalog.Command
	for _, r := range doc.Refs() {
		c, errs := command(doc, r)
		problems = append(problems, errs...)
		if c != nil {
			cmds = append(cmds, *c)
		}
	}
	slices.SortFunc(cmds, func(a, b catalog.Command) int { return strings.Compare(a.Name(), b.Name()) })
	for i := 1; i < len(cmds); i++ {
		if cmds[i].Name() == cmds[i-1].Name() {
			problems = append(problems, fmt.Sprintf("%s %s and %s %s both make the command %q",
				cmds[i-1].Method, cmds[i-1].HTTPPath, cmds[i].Method, cmds[i].HTTPPath, strings.Join(cmds[i].Path, " ")))
		}
	}
	problems = append(problems, applyOverlay(o, cmds)...)
	if len(problems) > 0 {
		return nil, joinProblems(problems)
	}

	cat := catalog.Catalog{
		Spec:     catalog.SpecInfo{Version: lock.Version, SHA256: lock.SHA256},
		Scopes:   []string{},
		Commands: cmds,
	}
	for _, c := range cmds {
		for _, sc := range c.Scopes {
			if !slices.Contains(cat.Scopes, sc) {
				cat.Scopes = append(cat.Scopes, sc)
			}
		}
	}
	slices.Sort(cat.Scopes)
	registry, problems := doc.Scopes()
	var more []string
	cat.ResponseScopes, more = responseScopes(o, registry, cat.Scopes)
	if problems = append(problems, more...); len(problems) > 0 {
		return nil, joinProblems(problems)
	}

	return encode(cat)
}

// encode is v as catalog.json writes it.
func encode(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func joinProblems(ps []string) error {
	return errors.New(strings.Join(ps, "\n"))
}

// command builds the command for one operation: spec.Document.Head reads
// what the operation is, internal/cmdpath names it from that, and only then
// are its parameters read, so a name that cannot be derived is reported
// without them. Each parameter then gets its flag name.
func command(doc *spec.Document, r spec.Ref) (*catalog.Command, []string) {
	op, problems := doc.Head(r.Path, r.Method)
	if op == nil {
		return nil, problems
	}
	where := op.Method + " " + op.Path
	fail := func(format string, args ...any) {
		problems = append(problems, where+": "+fmt.Sprintf(format, args...))
	}

	// cmdpath's own messages name the method as the spec's key does: in
	// lower case.
	path, err := cmdpath.For(cmdpath.Operation{Method: strings.ToLower(op.Method), Path: op.Path, Singleton: op.Response.Kind == catalog.ResponseObject})
	if err != nil {
		fail("%v", err)
		return nil, problems
	}
	problems = append(problems, doc.Params(op)...)

	c := &catalog.Command{
		Path:            path,
		OperationID:     op.ID,
		Method:          op.Method,
		HTTPPath:        op.Path,
		Summary:         op.Summary,
		Description:     op.Description,
		Scopes:          op.Scopes,
		Pagination:      op.Pagination,
		Stream:          op.Stream,
		BodyDescription: op.BodyDescription,
		Response:        op.Response,
	}
	for _, p := range op.Params {
		param := catalog.Param{Name: flagFor(p), Field: p.Name, In: p.In, Required: p.Required, Description: p.Description, Schema: p.Schema}
		if p.In == catalog.InPath {
			c.Args = append(c.Args, param)
		} else {
			c.Params = append(c.Params, param)
		}
	}

	slices.SortFunc(c.Params, func(a, b catalog.Param) int { return strings.Compare(a.Name, b.Name) })
	for i, prm := range c.Params {
		if !flagName.MatchString(prm.Name) {
			fail("%s %s gives the flag name %q, which is not kebab-case", prm.In, prm.Field, prm.Name)
		}
		if i > 0 && c.Params[i-1].Name == prm.Name {
			fail("%s %s and %s %s would both be --%s", c.Params[i-1].In, c.Params[i-1].Field, prm.In, prm.Field, prm.Name)
		}
		if prm.Name == "help" {
			fail("%s %s would be --help", prm.In, prm.Field)
		}
	}
	if len(problems) > 0 {
		return nil, problems
	}
	return c, nil
}

// flagFor is the flag name of a parameter, or the argument name of a path
// parameter: its wire name in kebab case, a header's without its leading
// "X-Meshy-".
func flagFor(p spec.Param) string {
	switch p.In {
	case catalog.InPath:
		return p.Name
	case catalog.InHeader:
		return kebab(strings.TrimPrefix(strings.ToLower(p.Name), "x-meshy-"))
	}
	return kebab(p.Name)
}

func kebab(s string) string { return strings.ReplaceAll(s, "_", "-") }
