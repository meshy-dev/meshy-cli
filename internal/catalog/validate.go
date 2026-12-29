package catalog

import (
	"strings"

	"github.com/meshy-dev/meshy-cli/apiv2/request"
	"github.com/meshy-dev/meshy-cli/apiv2/spec"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

// WarnUnknownValue is the warning code for a value outside a parameter's
// known values. The value is sent anyway: the server decides, so a model or
// format added after this release still works.
const WarnUnknownValue = "unknown_value"

// Request is one call of a command, keyed by wire name: apiv2/request's
// Values. Values are what JSON decoding yields (string, bool, a number,
// []any, map[string]any, nil); Go integer and float types are accepted for
// numbers too. SetBody sets a dotted body field inside its object.
type Request = request.Values

// Problem is one reason a request was refused before it was sent.
type Problem struct {
	// Param is the flag or argument the problem is about, as the user types
	// it ("--model-url", "<id>").
	Param   string `json:"param"`
	Message string `json:"message"`
}

// Validate checks req against the command before anything is sent, with
// apiv2/request's checks. It refuses a request with a missing or empty
// required parameter, a value of the wrong JSON type, two parameters of an
// exclusive group, or none of a one-of group; the error is an *output.Error
// with code usage whose details list every problem, named by flag or
// argument. A value outside the known values of an enum is not refused: it
// comes back as a warning and is sent as is.
func (c *Command) Validate(req Request) ([]output.Warning, error) {
	found, unknown := request.Check(c.SpecParams(), c.Exclusive, c.OneOf, req)
	labels := map[string]string{}
	for _, a := range c.Args {
		labels[a.In+" "+a.Field] = "<" + a.Name + ">"
	}
	for _, p := range c.Params {
		if _, dup := labels[p.In+" "+p.Field]; !dup {
			labels[p.In+" "+p.Field] = "--" + p.Name
		}
	}
	label := func(p spec.Param) string { return labels[p.In+" "+p.Name] }

	var problems []Problem
	for _, f := range found {
		if f.Kind == request.Exclusive || f.Kind == request.OneOf {
			names := make([]string, len(f.Params))
			for i, p := range f.Params {
				names[i] = label(p)
			}
			flags, count := strings.Join(names, ", "), "at most one of "
			if f.Kind == request.OneOf {
				count = "one of "
			}
			problems = append(problems, Problem{Param: flags, Message: "send " + count + flags})
			continue
		}
		problems = append(problems, Problem{Param: label(f.Params[0]), Message: f.Message})
	}
	var warnings []output.Warning
	for _, w := range unknown {
		warnings = append(warnings, output.Warning{Code: WarnUnknownValue, Message: label(w.Param) + ": " + w.Message})
	}

	if len(problems) == 0 {
		return warnings, nil
	}
	msgs := make([]string, len(problems))
	for i, p := range problems {
		msgs[i] = p.Param + ": " + p.Message
	}
	return warnings, &output.Error{
		Code:     output.CodeUsage,
		Message:  c.Name() + ": " + strings.Join(msgs, "; "),
		Details:  map[string]any{"problems": problems},
		Warnings: warnings,
	}
}

// SpecParams are the command's arguments and then its parameters, as
// apiv2/spec names them: by wire name.
func (c *Command) SpecParams() []spec.Param {
	out := make([]spec.Param, 0, len(c.Args)+len(c.Params))
	for _, ps := range [][]Param{c.Args, c.Params} {
		for _, p := range ps {
			out = append(out, spec.Param{Name: p.Field, In: p.In, Required: p.Required, Description: p.Description, Schema: p.Schema})
		}
	}
	return out
}
