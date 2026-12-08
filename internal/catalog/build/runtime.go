package build

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/meshy-dev/meshy-cli/internal/catalog"
)

// RuntimeInputs are what a run builds its command catalog from when it uses
// a spec fetched at run time rather than the catalog the binary embeds.
type RuntimeInputs struct {
	// Spec is the fetched OpenAPI document.
	Spec []byte
	// Overlay is the overlay the binary embeds (overlay/cli.yaml).
	Overlay []byte
	// Base is the catalog the binary embeds. An operation of Spec that does
	// not build keeps its definition from Base, and a spec without the
	// x-meshy-* extensions takes them from Base.
	Base *catalog.Catalog
	// Require names commands (dotted, "tasks.get") a spec must yield to be
	// used. A spec that does not yield every one is refused.
	Require []string
	// Streams names the commands (dotted) whose Server-Sent Events the CLI
	// can follow. Any other operation that answers with a stream is left
	// out, so meshy schema lists only commands that run. Nil keeps them all.
	Streams []string
}

// Report says what a runtime build left out, kept from the built-in
// catalog, or assumed, so a person can see why a command differs from the
// spec.
type Report struct {
	// Extensions says whether the spec carries the x-meshy-* extensions.
	// Without them, every operation the built-in catalog also has takes its
	// scopes, paging and streaming from it, and a new one has none.
	Extensions bool `json:"extensions"`
	// Notes are in the order of the commands, then of the overlay.
	Notes []Note `json:"notes"`
}

// Note is one thing a runtime build did differently from the spec or the
// overlay.
type Note struct {
	Kind      string `json:"kind"`
	Command   string `json:"command,omitempty"`
	Operation string `json:"operation,omitempty"`
	Message   string `json:"message"`
}

// Note kinds.
const (
	// NoteSkipped: an operation the built-in catalog does not have could not
	// become a command; it is left out.
	NoteSkipped = "operation_skipped"
	// NoteKeptBuiltin: an operation the built-in catalog has could not be
	// built from the spec; the built-in command is used.
	NoteKeptBuiltin = "builtin_kept"
	// NoteOverlayDropped: an overlay entry names an operation or field the
	// spec does not have; it is not applied.
	NoteOverlayDropped = "overlay_dropped"
	// NoteFlagDropped: a parameter would take a flag name the CLI uses; the
	// command is built without it.
	NoteFlagDropped = "flag_dropped"
	// NoteBillingAssumed: a create the overlay says nothing about is taken
	// to spend credits.
	NoteBillingAssumed = "billing_assumed"
	// NoteNoScopes: a new operation in a spec without extensions names no
	// OAuth scope, so a login does not ask for what it needs.
	NoteNoScopes = "scopes_unknown"
	// NoteScopeDropped: a scope the build does not ask a login for.
	NoteScopeDropped = "scope_dropped"
)

// runtimeBudget bounds how many schema nodes a runtime build may write out
// as it resolves $ref: a spec whose references fan out could otherwise grow
// without bound. The committed spec needs about 1,300.
const runtimeBudget = 500_000

// scopeName is what a scope a login asks for may look like: one word of
// printable ASCII, as OAuth requires.
var scopeName = regexp.MustCompile(`^[\x21\x23-\x5b\x5d-\x7e]{1,100}$`)

// Runtime builds the command catalog of a spec fetched at run time. Unlike
// Build, it fails only when the document as a whole is unusable (not an
// OpenAPI 3.1 JSON object, no info.version, a required command missing):
// an operation it cannot build is left out, or keeps its built-in
// definition, and an overlay entry that names something the spec lacks is
// dropped; the report lists each. It reads no servers, so the API base
// stays the CLI's, and makes commands only of /v2/ operations.
func Runtime(in RuntimeInputs) (*catalog.Catalog, *Report, error) {
	v, err := decodeJSON(in.Spec)
	if err != nil {
		return nil, nil, fmt.Errorf("spec: %w", err)
	}
	root, ok := v.(map[string]any)
	if !ok {
		return nil, nil, fmt.Errorf("spec: not a JSON object")
	}
	s := &spec{root: root, limited: true, budget: runtimeBudget}
	if oa, _ := root["openapi"].(string); !strings.HasPrefix(oa, "3.1.") {
		return nil, nil, fmt.Errorf("spec: openapi %q, want 3.1.x", oa)
	}
	version, _ := s.get("info", "version").(string)
	if version == "" || len(version) > 200 || strings.ContainsFunc(version, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return nil, nil, fmt.Errorf("spec: info.version %q is not a version", version)
	}
	paths, _ := root["paths"].(map[string]any)
	if len(paths) == 0 {
		return nil, nil, fmt.Errorf("spec: no paths")
	}
	o, err := parseOverlay(in.Overlay)
	if err != nil {
		return nil, nil, err
	}
	base := in.Base
	if base == nil {
		base = &catalog.Catalog{}
	}
	baseByID := map[string]*catalog.Command{}
	for i := range base.Commands {
		baseByID[base.Commands[i].OperationID] = &base.Commands[i]
	}

	r := &Report{Extensions: hasExtensions(root)}
	if !r.Extensions {
		lendExtensions(paths, baseByID)
	}

	var cmds []catalog.Command
	builtin := map[string]bool{} // operationIds whose command is the built-in one
	keep := func(id, name, why string) {
		b := baseByID[id]
		if b == nil || builtin[id] {
			r.Notes = append(r.Notes, Note{Kind: NoteSkipped, Command: name, Operation: id, Message: why})
			return
		}
		builtin[id] = true
		cmds = append(cmds, *b)
		r.Notes = append(r.Notes, Note{Kind: NoteKeptBuiltin, Command: b.Name(), Operation: id, Message: why + "; the built-in definition is used"})
	}
	seenID := map[string]bool{}
	for _, p := range sortedKeys(paths) {
		item, _ := paths[p].(map[string]any)
		for _, m := range httpMethods {
			op, ok := item[m].(map[string]any)
			if !ok {
				continue
			}
			where := strings.ToUpper(m) + " " + p
			id, _ := op["operationId"].(string)
			switch {
			case !strings.HasPrefix(p, "/v2/"):
				r.Notes = append(r.Notes, Note{Kind: NoteSkipped, Operation: id, Message: where + " is not a /v2/ operation"})
				continue
			case id == "":
				r.Notes = append(r.Notes, Note{Kind: NoteSkipped, Message: where + " has no operationId"})
				continue
			case seenID[id]:
				r.Notes = append(r.Notes, Note{Kind: NoteSkipped, Operation: id, Message: where + ": another operation has the operationId " + id})
				continue
			}
			seenID[id] = true
			c, problems := s.command(p, m, item, op)
			if c != nil {
				problems = append(problems, badScopes(c)...)
			}
			if s.budget < 0 {
				return nil, nil, fmt.Errorf("spec: its schemas expand past %d nodes", runtimeBudget)
			}
			if len(problems) > 0 {
				keep(id, "", strings.Join(problems, "; "))
				continue
			}
			cmds = append(cmds, *c)
		}
	}

	cmds = dropDuplicates(cmds, base, builtin, r)
	cmds = runtimeOverlay(o, cmds, baseByID, builtin, r)
	if in.Streams != nil {
		cmds = slices.DeleteFunc(cmds, func(c catalog.Command) bool {
			if c.Response.Kind != catalog.ResponseStream || slices.Contains(in.Streams, c.Name()) {
				return false
			}
			r.Notes = append(r.Notes, Note{Kind: NoteSkipped, Command: c.Name(), Operation: c.OperationID,
				Message: "it answers with a stream of events, which the CLI follows only for " + strings.Join(in.Streams, ", ")})
			return true
		})
	}
	slices.SortFunc(cmds, func(a, b catalog.Command) int { return strings.Compare(a.Name(), b.Name()) })

	if !r.Extensions {
		for i := range cmds {
			if c := &cmds[i]; !builtin[c.OperationID] && baseByID[c.OperationID] == nil && len(c.Scopes) == 0 {
				r.Notes = append(r.Notes, Note{Kind: NoteNoScopes, Command: c.Name(), Operation: c.OperationID,
					Message: "the spec names no OAuth scope for it, so meshy auth login does not ask for one; an OAuth login may be refused, an API key works"})
			}
		}
	}

	cat := catalog.Catalog{
		Spec:     catalog.SpecInfo{Version: version, SHA256: sha256Hex(in.Spec)},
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
	cat.ResponseScopes = runtimeResponseScopes(s, o, cat.Scopes, r)

	var missing []string
	for _, name := range in.Require {
		if cat.Find(strings.Split(name, ".")) == nil {
			missing = append(missing, strings.ReplaceAll(name, ".", " "))
		}
	}
	if len(missing) > 0 {
		return nil, nil, fmt.Errorf("spec: no %s command, which the CLI's own commands use", strings.Join(missing, ", "))
	}

	b, err := encode(cat)
	if err != nil {
		return nil, nil, err
	}
	out, err := catalog.Parse(b)
	if err != nil {
		return nil, nil, err
	}
	return out, r, nil
}

// hasExtensions reports whether a spec carries any of the extensions the
// catalog reads: then it is taken as it is, and an operation without one
// does not have it.
func hasExtensions(root map[string]any) bool {
	found := false
	walk(root, "", func(_, key string, _ any) {
		if key == "x-meshy-scopes" || key == "x-meshy-pagination" || key == "x-meshy-stream" {
			found = true
		}
	})
	return found
}

// lendExtensions gives each operation of a spec without extensions the
// scopes, paging and streaming of the built-in command with its
// operationId. Paging decides whether a GET is a list or a get, so without
// it GET /v2/tasks would become a second "tasks get".
func lendExtensions(paths map[string]any, baseByID map[string]*catalog.Command) {
	for _, p := range sortedKeys(paths) {
		item, _ := paths[p].(map[string]any)
		for _, m := range httpMethods {
			op, ok := item[m].(map[string]any)
			if !ok {
				continue
			}
			id, _ := op["operationId"].(string)
			b := baseByID[id]
			if b == nil {
				continue
			}
			if len(b.Scopes) > 0 {
				scopes := make([]any, len(b.Scopes))
				for i, sc := range b.Scopes {
					scopes[i] = sc
				}
				op["x-meshy-scopes"] = scopes
			}
			if b.Pagination != nil {
				op["x-meshy-pagination"] = asJSON(b.Pagination)
			}
			if b.Stream != nil {
				op["x-meshy-stream"] = asJSON(b.Stream)
			}
		}
	}
}

// asJSON is v as decodeJSON would have read it from a spec.
func asJSON(v any) any {
	b, err := encode(v)
	if err != nil {
		return nil
	}
	out, _ := decodeJSON(b)
	return out
}

func badScopes(c *catalog.Command) []string {
	var problems []string
	for _, sc := range c.Scopes {
		if !scopeName.MatchString(sc) {
			problems = append(problems, fmt.Sprintf("x-meshy-scopes holds %q, not a scope name", sc))
		}
	}
	return problems
}

// dropDuplicates keeps one command per name: the one whose operation the
// built-in catalog makes that command, when there is one, and otherwise
// none of them.
func dropDuplicates(cmds []catalog.Command, base *catalog.Catalog, builtin map[string]bool, r *Report) []catalog.Command {
	byName := map[string][]int{}
	var order []string
	for i := range cmds {
		n := cmds[i].Name()
		if _, ok := byName[n]; !ok {
			order = append(order, n)
		}
		byName[n] = append(byName[n], i)
	}
	var out []catalog.Command
	for _, n := range order {
		idx := byName[n]
		if len(idx) == 1 {
			out = append(out, cmds[idx[0]])
			continue
		}
		var wantID string
		if b := base.Find(strings.Split(n, ".")); b != nil {
			wantID = b.OperationID
		}
		var ops []string
		for _, i := range idx {
			ops = append(ops, cmds[i].Method+" "+cmds[i].HTTPPath)
		}
		for _, i := range idx {
			c := cmds[i]
			if c.OperationID == wantID {
				out = append(out, c)
				continue
			}
			delete(builtin, c.OperationID)
			r.Notes = append(r.Notes, Note{Kind: NoteSkipped, Command: n, Operation: c.OperationID,
				Message: fmt.Sprintf("%s all make the command %q", strings.Join(ops, ", "), strings.ReplaceAll(n, ".", " "))})
		}
	}
	return out
}

// runtimeOverlay applies the overlay as applyOverlay does, but drops what
// does not fit rather than failing: a command a hand-written one claims, or
// that would open a second group of a hand-written group's name, a
// parameter that would take a CLI flag's name, an entry for an operation or
// field the spec lacks. A create the overlay gives no billing is taken to
// spend credits. Built-in commands kept whole have the overlay already.
func runtimeOverlay(o *overlay, cmds []catalog.Command, baseByID map[string]*catalog.Command, builtin map[string]bool, r *Report) []catalog.Command {
	var handWritten [][]string
	for _, hw := range o.Commands {
		if words := strings.Fields(hw); len(words) > 0 {
			handWritten = append(handWritten, words)
		}
	}
	// A hand-written command's group (auth of auth login) is built apart
	// from the generated commands, unless the built-in catalog has generated
	// commands in it (tasks of tasks wait). A generated command there would
	// make a second group of that name, and one of the two would hide the
	// other.
	generated := map[string]bool{}
	for _, b := range baseByID {
		generated[b.Path[0]] = true
	}
	handGroups := map[string]bool{}
	for _, words := range handWritten {
		if len(words) > 1 && !generated[words[0]] {
			handGroups[words[0]] = true
		}
	}
	var cliFlags []string
	for _, f := range o.CLIFlags {
		cliFlags = append(cliFlags, f.Name)
	}

	var out []catalog.Command
	for _, c := range cmds {
		if builtin[c.OperationID] {
			out = append(out, c)
			continue
		}
		claimed := slices.IndexFunc(handWritten, func(words []string) bool {
			return len(c.Path) >= len(words) && slices.Equal(c.Path[:len(words)], words)
		})
		if claimed >= 0 {
			r.Notes = append(r.Notes, Note{Kind: NoteSkipped, Command: c.Name(), Operation: c.OperationID,
				Message: fmt.Sprintf("the hand-written command %q has its path", strings.Join(handWritten[claimed], " "))})
			continue
		}
		if handGroups[c.Path[0]] {
			r.Notes = append(r.Notes, Note{Kind: NoteSkipped, Command: c.Name(), Operation: c.OperationID,
				Message: fmt.Sprintf("%q is a group of hand-written commands", c.Path[0])})
			continue
		}
		var params []catalog.Param
		var refused []string
		for _, p := range c.Params {
			if !slices.Contains(cliFlags, p.Name) {
				params = append(params, p)
				continue
			}
			if p.Required {
				refused = append(refused, p.Name)
				continue
			}
			r.Notes = append(r.Notes, Note{Kind: NoteFlagDropped, Command: c.Name(), Operation: c.OperationID,
				Message: fmt.Sprintf("%s %s would be --%s, which the CLI uses; the command has no flag for it", p.In, p.Field, p.Name)})
		}
		if len(refused) > 0 {
			why := fmt.Sprintf("its required parameter --%s has the name of the CLI's own flag", strings.Join(refused, ", --"))
			if b := baseByID[c.OperationID]; b != nil {
				builtin[c.OperationID] = true
				out = append(out, *b)
				r.Notes = append(r.Notes, Note{Kind: NoteKeptBuiltin, Command: b.Name(), Operation: c.OperationID, Message: why + "; the built-in definition is used"})
			} else {
				r.Notes = append(r.Notes, Note{Kind: NoteSkipped, Command: c.Name(), Operation: c.OperationID, Message: why})
			}
			continue
		}
		c.Params = params
		out = append(out, c)
	}

	byID := map[string]*catalog.Command{}
	for i := range out {
		byID[out[i].OperationID] = &out[i]
	}
	drop := func(id, name, format string, args ...any) {
		r.Notes = append(r.Notes, Note{Kind: NoteOverlayDropped, Command: name, Operation: id, Message: fmt.Sprintf(format, args...)})
	}
	for _, id := range sortedKeys(o.Operations) {
		if builtin[id] {
			continue
		}
		c := byID[id]
		if c == nil {
			drop(id, "", "the overlay's entry for %s is not applied: the spec has no such operation", id)
			continue
		}
		op := o.Operations[id]
		for _, group := range op.Exclusive {
			var missing []string
			for _, field := range group {
				if c.Param(field) == nil {
					missing = append(missing, field)
				}
			}
			if len(missing) > 0 || len(group) < 2 {
				drop(id, c.Name(), "the exclusive group %v is not applied: %s has no %s", group, c.Name(), strings.Join(missing, ", "))
				continue
			}
			c.Exclusive = append(c.Exclusive, slices.Clone(group))
		}
		for _, p := range applyBilling(c, op.Billing) {
			drop(id, c.Name(), "%s", p)
		}
		if op.Hint != "" {
			c.Hint = strings.TrimSpace(op.Hint)
		}
		for _, p := range applyMedia(c, op.Media) {
			drop(id, c.Name(), "%s; that flag takes a URL or data URI only", p)
		}
	}
	for i := range out {
		c := &out[i]
		if c.Method == "POST" && c.Billing == "" {
			c.Billing = catalog.BillingMayCharge
			r.Notes = append(r.Notes, Note{Kind: NoteBillingAssumed, Command: c.Name(), Operation: c.OperationID,
				Message: "the CLI does not know whether this create spends credits, so it is treated as one that may"})
		}
	}
	return out
}

// runtimeResponseScopes are the overlay's response scopes that a login can
// ask for under this spec: all of them when the spec lists no scopes, else
// those its security scheme lists. One an operation declares is asked for
// already.
func runtimeResponseScopes(s *spec, o *overlay, operationScopes []string, r *Report) []string {
	registry, _ := s.scopeRegistry()
	out := []string{}
	for _, rs := range o.ResponseScopes {
		switch {
		case slices.Contains(out, rs.Name), slices.Contains(operationScopes, rs.Name):
		case len(registry) > 0 && !slices.Contains(registry, rs.Name):
			r.Notes = append(r.Notes, Note{Kind: NoteScopeDropped,
				Message: fmt.Sprintf("meshy auth login does not ask for %s: the spec's security scheme does not list it", rs.Name)})
		default:
			out = append(out, rs.Name)
		}
	}
	slices.Sort(out)
	return out
}
