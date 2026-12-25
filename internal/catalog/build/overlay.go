package build

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/meshy-dev/meshy-cli/internal/catalog"
)

// overlay is overlay/cli.yaml: what the CLI adds to the spec by hand. It may
// name operations and fields, never restate a type, an enum, a required flag
// or a limit; those come only from the spec.
type overlay struct {
	// CLIFlags are flags the CLI itself defines. No generated parameter may
	// take one of their names.
	CLIFlags []cliFlag `yaml:"cli_flags"`
	// Commands are the paths of hand-written commands ("schema",
	// "tasks wait") and groups ("creative-lab"). A generated command may not
	// take one or sit under one.
	Commands []string `yaml:"commands"`
	// Operations add to generated commands, keyed by operationId.
	Operations map[string]operationOverlay `yaml:"operations"`
	// ResponseScopes are scopes a login asks for although no operation
	// declares them, because each changes only what a response holds.
	ResponseScopes []responseScope `yaml:"response_scopes"`
}

type cliFlag struct {
	Name string `yaml:"name"`
}

type responseScope struct {
	Name string `yaml:"name"`
	// Why says what a credential without it does not get back, so a person
	// can check the reason it is asked for.
	Why string `yaml:"why"`
}

type operationOverlay struct {
	// Exclusive lists groups of wire names of which a request may send at
	// most one.
	Exclusive [][]string `yaml:"exclusive"`
	// OneOf lists groups of wire names of which a request must send at
	// least one.
	OneOf [][]string `yaml:"one_of"`
	// Billing is catalog.BillingMayCharge or catalog.BillingNone. Every
	// create (POST) must have one, so a new create cannot ship without a
	// person deciding whether it spends credits.
	Billing string `yaml:"billing"`
	// Hint is advice for an agent on when and how to use the command. Like
	// the rest of the overlay, it names no type, value list or limit.
	Hint string `yaml:"hint"`
	// Media maps body fields that refer to a media file to what the file
	// holds: catalog.MediaImage, catalog.MediaModel or catalog.MediaVideo.
	Media map[string]string `yaml:"media"`
}

func parseOverlay(b []byte) (*overlay, error) {
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	var o overlay
	if err := dec.Decode(&o); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("overlay/cli.yaml: %w", err)
	}
	return &o, nil
}

// applyOverlay checks the overlay against the generated commands and adds
// what it carries to them.
func applyOverlay(o *overlay, cmds []catalog.Command) []string {
	var problems []string
	byID := map[string]*catalog.Command{}
	byName := map[string]bool{}
	for i := range cmds {
		byID[cmds[i].OperationID] = &cmds[i]
		byName[cmds[i].Name()] = true
	}

	seenFlag := map[string]bool{}
	for _, f := range o.CLIFlags {
		if !flagName.MatchString(f.Name) {
			problems = append(problems, fmt.Sprintf("overlay cli_flags: %q is not a kebab-case flag name", f.Name))
		}
		if seenFlag[f.Name] {
			problems = append(problems, fmt.Sprintf("overlay cli_flags: %s is listed twice", f.Name))
		}
		seenFlag[f.Name] = true
		for i := range cmds {
			c := &cmds[i]
			for _, p := range c.Params {
				if p.Name == f.Name {
					problems = append(problems, fmt.Sprintf("%s: generated flag --%s (%s %s) has the name of the CLI's own --%s", c.Name(), p.Name, p.In, p.Field, f.Name))
				}
			}
		}
	}

	seenCmd := map[string]bool{}
	for _, hw := range o.Commands {
		words := strings.Fields(hw)
		name := strings.Join(words, ".")
		if len(words) == 0 {
			problems = append(problems, "overlay commands: empty command path")
			continue
		}
		if seenCmd[name] {
			problems = append(problems, fmt.Sprintf("overlay commands: %q is listed twice", hw))
		}
		seenCmd[name] = true
		if byName[name] {
			problems = append(problems, fmt.Sprintf("hand-written command %q has the path of a generated command", hw))
		}
		// A hand-written group ("creative-lab") holds all of its subtree.
		for i := range cmds {
			if p := cmds[i].Path; len(p) > len(words) && slices.Equal(p[:len(words)], words) {
				problems = append(problems, fmt.Sprintf("generated command %q is under the hand-written command %q", strings.Join(p, " "), hw))
			}
		}
	}

	for _, id := range sortedKeys(o.Operations) {
		c := byID[id]
		if c == nil {
			problems = append(problems, fmt.Sprintf("overlay operations: %s is not an operation of the spec", id))
			continue
		}
		op := o.Operations[id]
		problems = append(problems, applyGroups(c, id, "exclusive", op.Exclusive, &c.Exclusive)...)
		problems = append(problems, applyGroups(c, id, "one_of", op.OneOf, &c.OneOf)...)
		problems = append(problems, applyBilling(c, op.Billing)...)
		if op.Hint != "" {
			c.Hint = strings.TrimSpace(op.Hint)
		}
		problems = append(problems, applyMedia(c, op.Media)...)
	}
	for i := range cmds {
		c := &cmds[i]
		if c.Method == "POST" && c.Billing == "" {
			problems = append(problems, fmt.Sprintf("overlay operations: %s (%s) creates, so it needs billing: %s or %s",
				c.OperationID, c.Name(), catalog.BillingMayCharge, catalog.BillingNone))
		}
	}
	return problems
}

// applyGroups adds the overlay's groups of one kind (exclusive or one_of) to
// the command's list of them, and says what is wrong with those it leaves
// out.
func applyGroups(c *catalog.Command, id, kind string, groups [][]string, to *[][]string) []string {
	var problems []string
	for _, group := range groups {
		if len(group) < 2 {
			problems = append(problems, fmt.Sprintf("overlay %s: %s group %v needs two or more fields", id, kind, group))
			continue
		}
		ok := true
		for i, field := range group {
			if c.Param(field) == nil {
				problems = append(problems, fmt.Sprintf("overlay %s: %s field %s is not a parameter of %s", id, kind, field, c.Name()))
				ok = false
			}
			if slices.Contains(group[:i], field) {
				problems = append(problems, fmt.Sprintf("overlay %s: %s group %v names %s twice", id, kind, group, field))
				ok = false
			}
		}
		if ok {
			*to = append(*to, slices.Clone(group))
		}
	}
	return problems
}

func applyBilling(c *catalog.Command, billing string) []string {
	switch {
	case billing == "":
		return nil
	case c.Method != "POST":
		return []string{fmt.Sprintf("overlay %s: billing is for creates (POST), not %s", c.OperationID, c.Method)}
	case billing != catalog.BillingMayCharge && billing != catalog.BillingNone:
		return []string{fmt.Sprintf("overlay %s: billing %q is not %s or %s", c.OperationID, billing, catalog.BillingMayCharge, catalog.BillingNone)}
	}
	c.Billing = billing
	return nil
}

// applyMedia checks each media field: a body field whose value is a string,
// or a list of strings, and a kind the CLI knows how to read.
func applyMedia(c *catalog.Command, media map[string]string) []string {
	var problems []string
	for _, field := range sortedKeys(media) {
		kind := media[field]
		p := c.Param(field)
		switch {
		case p == nil || p.In != catalog.InBody:
			problems = append(problems, fmt.Sprintf("overlay %s: media field %s is not a body field of %s", c.OperationID, field, c.Name()))
		case !stringOrStrings(p.Schema):
			problems = append(problems, fmt.Sprintf("overlay %s: media field %s is neither a string nor a list of strings", c.OperationID, field))
		case kind != catalog.MediaImage && kind != catalog.MediaModel && kind != catalog.MediaVideo:
			problems = append(problems, fmt.Sprintf("overlay %s: media field %s has kind %q, not %s, %s or %s", c.OperationID, field, kind, catalog.MediaImage, catalog.MediaModel, catalog.MediaVideo))
		default:
			c.Media = append(c.Media, catalog.Media{Field: field, Kind: kind})
		}
	}
	return problems
}

func stringOrStrings(schema map[string]any) bool {
	switch schema["type"] {
	case "string":
		return true
	case "array":
		items, _ := schema["items"].(map[string]any)
		return items != nil && items["type"] == "string"
	}
	return false
}

// Reserved returns what an overlay reserves for the CLI's own use: its flag
// names and the paths of its hand-written commands (words joined by spaces).
// Tests use it to keep the overlay in step with the command tree.
func Reserved(b []byte) (flags, commands []string, err error) {
	o, err := parseOverlay(b)
	if err != nil {
		return nil, nil, err
	}
	for _, f := range o.CLIFlags {
		flags = append(flags, f.Name)
	}
	for _, c := range o.Commands {
		commands = append(commands, strings.Join(strings.Fields(c), " "))
	}
	return flags, commands, nil
}
