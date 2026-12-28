package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/meshy-dev/meshy-cli/apiv2/spec"
	"github.com/meshy-dev/meshy-cli/internal/auth"
	"github.com/meshy-dev/meshy-cli/internal/catalog"
	"github.com/meshy-dev/meshy-cli/internal/credential"
	"github.com/meshy-dev/meshy-cli/internal/exec"
	"github.com/meshy-dev/meshy-cli/internal/files"
	"github.com/meshy-dev/meshy-cli/internal/operations"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

// The flags the CLI adds to generated commands. overlay/cli.yaml reserves
// them, so no generated parameter takes these names.
const (
	flagDryRun      = "dry-run"
	flagOperationID = "operation-id"
)

// newExecutor builds the executor of a run; tests replace it. The API base
// and the stored credential come from one read of the credentials file,
// made once per run: a login made meanwhile in another process must not
// move this run's requests, retries or journal record to another site, or
// pair one profile's site with another profile's credential.
var newExecutor = func(inv *Invocation) *exec.Executor {
	x := exec.New(inv.Getenv, inv.Globals.Profile, inv.Log)
	site := inv.site()
	x.Base = func() (string, error) {
		s, err := site()
		if err != nil {
			return "", err
		}
		return s.BaseURL, nil
	}
	x.Credentials = storedCredentials{inv.Auth(), site}
	x.Relogin = func(base, profile string) (command, hint string) {
		return inv.Auth().Relogin(base, profile, &auth.Profile{Region: string(auth.RegionOf(base))})
	}
	x.OnSend = func() { inv.calledAPI.Store(true) }
	return x
}

// storedCredentials is a credential.Resolver over the stored-credential
// resolver: MESHY_API_KEY, --api-key-file, a host credential, then the
// stored profile, refreshed when due. It is also a credential.Peeker (the
// same without the refresh) and a credential.Renewer: after a 401 it offers
// the stored login's token when another process has refreshed it since.
type storedCredentials struct {
	r    *auth.Resolver
	site func() (*auth.Site, error)
}

func (s storedCredentials) Resolve(ctx context.Context, _ credential.Query) (credential.Credential, error) {
	site, err := s.site()
	if err != nil {
		return credential.Credential{}, err
	}
	c, err := s.r.ResolveAt(ctx, site)
	if err != nil {
		return credential.Credential{}, err
	}
	return asCredential(c), nil
}

func (s storedCredentials) Peek(ctx context.Context, _ credential.Query) (credential.Credential, error) {
	site, err := s.site()
	if err != nil {
		return credential.Credential{}, err
	}
	c, err := s.r.PeekAt(ctx, site)
	if err != nil {
		return credential.Credential{}, err
	}
	return asCredential(c), nil
}

func (s storedCredentials) Renew(ctx context.Context, rejected credential.Credential) (credential.Credential, bool) {
	site, err := s.site()
	if err != nil {
		return credential.Credential{}, false
	}
	c, ok := s.r.Renewed(ctx, site, &auth.Credential{
		Token: rejected.Secret, Kind: auth.Kind(rejected.Kind), Source: auth.Source(rejected.Source),
		Profile: rejected.Profile, Subject: rejected.Subject, LoginID: rejected.LoginID,
	})
	if !ok {
		return credential.Credential{}, false
	}
	return asCredential(c), true
}

func asCredential(c *auth.Credential) credential.Credential {
	return credential.Credential{
		Secret:  c.Token,
		Kind:    credential.Kind(c.Kind),
		Source:  string(c.Source),
		Profile: c.Profile,
		Subject: c.Subject,
		LoginID: c.LoginID,
	}
}

// generatedAnnotation marks a command generated from the catalog, with its
// operationId.
const generatedAnnotation = "meshy.operation"

// apiCommands are the commands generated from the catalog, under their
// group commands, and tasks wait. Of the commands whose response is a
// stream, tasks stream follows its events; others would need code of their
// own and are left out.
func apiCommands(cat *catalog.Catalog, siteFlags ...string) []*cobra.Command {
	var top []*cobra.Command
	groups := map[string]*cobra.Command{}
	group := func(path []string) *cobra.Command {
		var parent *cobra.Command
		for i := range path {
			key := strings.Join(path[:i+1], " ")
			g, ok := groups[key]
			if !ok {
				g = &cobra.Command{Use: path[i], Short: "Commands for the " + key + " API"}
				groups[key] = g
				if parent == nil {
					top = append(top, g)
				} else {
					parent.AddCommand(g)
				}
			}
			parent = g
		}
		return parent
	}
	for i := range cat.Commands {
		c := &cat.Commands[i]
		var cmd *cobra.Command
		switch {
		case c.Name() == "tasks.stream":
			cmd = newTasksStreamCommand(c, siteFlags...)
		case c.Response.Kind == catalog.ResponseStream:
			continue
		default:
			cmd = apiCommand(c, &v2Tasks, siteFlags...)
		}
		if cmd.Annotations == nil {
			cmd.Annotations = map[string]string{}
		}
		cmd.Annotations[generatedAnnotation] = c.OperationID
		group(c.Path[:len(c.Path)-1]).AddCommand(cmd)
	}
	// tasks wait reads tasks get until a final status; no API operation is
	// its own.
	group([]string{"tasks"}).AddCommand(newWaitCommand(&v2Tasks))
	return top
}

// apiCommand is the command of one API operation: its path parameters are
// arguments, every other parameter a flag named after its field. src is
// where the tasks it creates, gets or deletes are read.
func apiCommand(c *catalog.Command, src *taskSource, siteFlags ...string) *cobra.Command {
	use, long := apiHelp(c, siteFlags...)
	cmd := &cobra.Command{
		Use:   use,
		Short: c.Summary,
		Long:  long,
		Args:  cobra.ExactArgs(len(c.Args)),
	}

	values := addParamFlags(cmd, c, siteFlags...)
	dryRun := cmd.Flags().Bool(flagDryRun, false, "print the request that would be sent, and send nothing")
	var operationID *string
	var wait *bool
	var timeout *float64
	var save *string
	if c.Method == "POST" {
		operationID = cmd.Flags().String(flagOperationID, "",
			"local journal id of this create (letters, digits, '.', '_', '-'): running it again with the same id and request returns the recorded outcome instead of creating again")
		wait = cmd.Flags().Bool(flagWait, false, "after the create, wait for the task to reach a final status (as tasks wait does)")
		timeout = cmd.Flags().Float64(flagTimeout, defaultTimeout, "with --wait: "+timeoutUsage)
		save = cmd.Flags().StringP(flagOutput, "o", "", "with --wait: "+outputUsage)
	}
	if c.Name() == src.command("get") {
		save = addOutputFlag(cmd)
	}

	cmd.RunE = RunE(func(ctx context.Context, inv *Invocation, args []string) (any, []output.Warning, error) {
		req, err := paramRequest(cmd, c, values, args)
		if err != nil {
			return nil, nil, err
		}
		o := exec.Options{DryRun: *dryRun, Reconcile: reconcileCommand(inv, src)}
		if operationID != nil && cmd.Flags().Changed(flagOperationID) {
			o.OperationID = *operationID
			if err := operations.CheckID(o.OperationID); err != nil {
				return nil, nil, output.Errorf(output.CodeUsage, "--%s: %v", flagOperationID, err)
			}
		}
		var budget time.Duration
		waiting := wait != nil && *wait
		if timeout != nil && cmd.Flags().Changed(flagTimeout) {
			if wait == nil || !*wait {
				return nil, nil, output.Errorf(output.CodeUsage, "--%s needs --%s", flagTimeout, flagWait)
			}
			var err error
			if budget, err = seconds(flagTimeout, *timeout, true); err != nil {
				return nil, nil, err
			}
		} else if waiting {
			budget = defaultTimeout * time.Second
		}
		var saving *saveFiles
		if save != nil {
			var err error
			if saving, err = outputFlag(cmd, save, src); err != nil {
				return nil, nil, err
			}
		}
		if saving != nil && c.Method == "POST" {
			if !waiting {
				return nil, nil, output.Errorf(output.CodeUsage, "-o needs --wait: the files exist only once the task SUCCEEDED")
			}
			// A path that would be refused after the task is paid for is
			// refused before a new create is sent. A replay of a recorded
			// --operation-id sends nothing, so the executor runs this only
			// for a new submission; the replayed task's download decides
			// what it may replace.
			out := *save
			o.BeforeSubmit = func() error { return files.Preflight(out, inv.Globals.Workspace) }
		}
		var shadowed map[string]any
		if o.OperationID != "" && !o.DryRun {
			shadowed = files.ShadowedMedia(c, req.Body)
		}
		if err := files.InlineMedia(c, req.Body, o.DryRun); err != nil {
			return nil, nil, err
		}
		if len(shadowed) > 0 {
			o.LegacyPayload = func() (exec.Call, bool) {
				legacyBody := maps.Clone(req.Body)
				if err := files.InlineMediaFields(c, legacyBody, shadowed, false); err != nil {
					return exec.Call{}, false
				}
				legacyReq := req
				legacyReq.Body = legacyBody
				legacyCall, err := exec.BuildCall(c, legacyReq)
				if err != nil {
					return exec.Call{}, false
				}
				return legacyCall, true
			}
		}
		pre := requestWarnings(c, req.Body)
		x := newExecutor(inv)
		result, warnings, err := x.Run(ctx, c, req, o)
		warnings = slices.Concat(pre, warnings)
		if e, ok := errors.AsType[*output.Error](err); ok {
			e.Warnings = slices.Concat(pre, e.Warnings)
		}
		if o.DryRun {
			return result, warnings, err
		}
		result, err = shapeResult(inv, c, src, args, result, err)
		if err == nil && saving != nil && c.Name() == src.command("get") {
			return saveGot(ctx, inv, x, result.(taskResult), args[0], *saving, warnings)
		}
		if err != nil || !waiting {
			return result, warnings, err
		}
		return createAndWait(ctx, inv, x, src, result, warnings, budget, saving)
	})
	return cmd
}

// addParamFlags defines a flag for each of c's parameters and returns what
// collects each one's values, in c.Params order.
func addParamFlags(cmd *cobra.Command, c *catalog.Command, siteFlags ...string) []*paramValue {
	values := make([]*paramValue, len(c.Params))
	for i := range c.Params {
		p := &c.Params[i]
		v := newParamValue(p.Schema)
		values[i] = v
		usage := firstSentence(p.Description)
		if c.MediaKind(p.Field) != "" {
			usage += " A local file path works too."
		}
		cmd.Flags().Var(v, p.Name, usage+flagNotes(c, p, siteFlags...))
	}
	return values
}

// Flag help lists up to maxListed allowed values. Of a longer list it shows
// the first shownOfLong, the number left out and the command that has them.
const (
	maxListed   = 15
	shownOfLong = 8
)

// schemaCommand builds the meshy schema lookup command for path, preserving
// any site-selecting flags (--base-url-v2 / --profile) from the invocation.
func schemaCommand(path, siteFlags []string) string {
	prefix := rootName
	if len(siteFlags) > 0 {
		prefix += " " + strings.Join(siteFlags, " ")
	}
	return prefix + " schema " + strings.Join(path, " ")
}

var (
	// defaultScopePattern matches spec sentences that explicitly state where a
	// schema default applies, such as "The default applies only with a size."
	// or "The `latest` default applies to one-call and preview tasks."
	defaultScopePattern = regexp.MustCompile(`(?i)\bthe\s+(?:[a-z0-9_.-]+\s+)?default\s+applies\s+([^.\n]+)`)
	// enumOmittedPattern matches spec prose explicitly stating that the schema
	// enum omits values accepted in another mode (for example refine).
	enumOmittedPattern = regexp.MustCompile(`(?i)\bwhich this list leaves out\b`)
)

func normalizedDescription(desc string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(desc, "`", "")), " ")
}

func defaultScope(desc string) string {
	m := defaultScopePattern.FindStringSubmatch(normalizedDescription(desc))
	if len(m) < 2 {
		return ""
	}
	return strings.TrimSpace(m[1])
}

func formatDefaultNote(vals []string, scope string) string {
	note := "default " + strings.Join(vals, ", ")
	if scope == "" {
		return note
	}
	if strings.HasPrefix(strings.ToLower(scope), "to ") {
		return note + " for " + strings.TrimSpace(scope[3:])
	}
	return note + " " + scope
}

func enumScope(c *catalog.Command, p *catalog.Param, scope string, siteFlags []string) (qualifier, otherModeNote string) {
	norm := normalizedDescription(p.Description)
	if !enumOmittedPattern.MatchString(norm) {
		return "", ""
	}
	if strings.HasPrefix(strings.ToLower(scope), "to ") {
		qualifier = strings.TrimSpace(scope[3:])
	}
	if mode := c.Param("mode"); mode != nil && slices.Contains(helpValues(mode.Schema["enum"]), "refine") &&
		strings.Contains(strings.ToLower(norm), "refine") {
		if c.OperationID != "" {
			otherModeNote = "for --mode refine see " + schemaCommand(c.Path, siteFlags)
		} else {
			otherModeNote = "for --mode refine see full description"
		}
	}
	return qualifier, otherModeNote
}

// flagNotes ends a flag's help with what its schema fixes: whether it is
// required, the values it takes and its default, as in " (one of: triangle,
// quad; default triangle)", or "" when it fixes none of them. A range is
// left to the description: a schema's bounds can be wider than the rule.
func flagNotes(c *catalog.Command, p *catalog.Param, siteFlags ...string) string {
	var notes []string
	if p.Required {
		notes = append(notes, "required")
	}
	scope := defaultScope(p.Description)
	enumQual, otherModeNote := enumScope(c, p, scope, siteFlags)
	enum, label := p.Schema["enum"], "one of"
	if items, ok := p.Schema["items"].(map[string]any); ok {
		enum, label = items["enum"], "any of"
	}
	if values := helpValues(enum); len(values) > 0 {
		more := ""
		// Only the catalog's commands are in meshy schema (see apiHelp).
		if len(values) > maxListed && c.OperationID != "" {
			more = fmt.Sprintf(" and %d more in %s", len(values)-shownOfLong, schemaCommand(c.Path, siteFlags))
			values = values[:shownOfLong]
		}
		prefix := label + ": "
		if enumQual != "" {
			prefix = label + " (for " + enumQual + "): "
		}
		notes = append(notes, prefix+strings.Join(values, ", ")+more)
	}
	if values := helpValues(p.Schema["default"]); len(values) > 0 {
		notes = append(notes, formatDefaultNote(values, scope))
	}
	if otherModeNote != "" {
		notes = append(notes, otherModeNote)
	}
	if len(notes) == 0 {
		return ""
	}
	// No backquotes, as in firstSentence.
	return " (" + strings.ReplaceAll(strings.Join(notes, "; "), "`", "") + ")"
}

// helpValues are the values of an enum, or of a default (one value or a
// list), as they are typed. null is left out: a flag cannot send it.
func helpValues(v any) []string {
	list, ok := v.([]any)
	if !ok {
		list = []any{v}
	}
	var out []string
	for _, v := range list {
		switch v := v.(type) {
		case nil:
		case string:
			if v == "" {
				v = `""`
			}
			out = append(out, v)
		default:
			if b, err := json.Marshal(v); err == nil {
				out = append(out, string(b))
			}
		}
	}
	return out
}

// paramRequest is the request of c from its arguments and the parameter
// flags given (values, from addParamFlags).
func paramRequest(cmd *cobra.Command, c *catalog.Command, values []*paramValue, args []string) (catalog.Request, error) {
	req := catalog.Request{Path: map[string]string{}, Query: map[string]any{}, Header: map[string]any{}, Body: map[string]any{}}
	for i, a := range c.Args {
		req.Path[a.Field] = args[i]
	}
	// A flag for a field inside an object goes after the object's own flag,
	// so it wins.
	for _, inside := range []bool{false, true} {
		for i := range c.Params {
			p := &c.Params[i]
			if strings.Contains(p.Field, ".") != inside || !cmd.Flags().Changed(p.Name) {
				continue
			}
			v, err := values[i].value(p.Schema)
			if err != nil {
				return req, output.Errorf(output.CodeUsage, "--%s: %v", p.Name, err)
			}
			switch p.In {
			case catalog.InQuery:
				req.Query[p.Field] = v
			case catalog.InHeader:
				req.Header[p.Field] = v
			case catalog.InBody:
				if err := req.SetBody(p.Field, v); err != nil {
					return req, output.Errorf(output.CodeUsage, "--%s: %v", p.Name, err)
				}
			}
		}
	}
	return req, nil
}

// apiHelp is the usage line and long help of an API command.
func apiHelp(c *catalog.Command, siteFlags ...string) (use, long string) {
	words := []string{c.Path[len(c.Path)-1]}
	for _, a := range c.Args {
		words = append(words, "<"+a.Name+">")
	}
	long = c.Summary
	if c.Hint != "" {
		long += "\n\n" + c.Hint
	}
	if c.Description != "" {
		long += "\n\n" + c.Description
	}
	switch c.Billing {
	case catalog.BillingMayCharge:
		long += "\n\nBilling: may spend credits. A create whose outcome is unknown, or that may have taken effect, is not sent again."
	case catalog.BillingNone:
		long += "\n\nBilling: spends no credits."
	}
	if len(c.Media) > 0 {
		var flags []string
		for _, m := range c.Media {
			if p := c.Param(m.Field); p != nil {
				flags = append(flags, "--"+p.Name)
			}
		}
		verb := "take"
		if len(flags) == 1 {
			verb = "takes"
		}
		long += "\n\nLocal files: " + strings.Join(flags, ", ") + " also " + verb + " a local file path, which is sent inline as a data URI\n" +
			"(--dry-run shows a placeholder naming the file). The API's formats and sizes are in the full parameter descriptions."
	}
	// Only the catalog's commands, which come from the API spec and so have
	// an operation id, are in meshy schema.
	if c.OperationID != "" {
		long += "\n\nFlag values and defaults below are from the API schema and may depend on mode or other flags; full parameter descriptions and schemas: " + schemaCommand(c.Path, siteFlags)
	}
	return strings.Join(words, " "), long
}

// paramValue collects what was typed for one parameter's flag. A list
// parameter's flag can be repeated; any other keeps the last value.
type paramValue struct {
	kind string
	raw  []string
}

func newParamValue(schema map[string]any) *paramValue {
	types := spec.Types(schema)
	kind := "string"
	switch {
	case slices.Contains(types, "array"):
		kind = "list"
	case slices.Contains(types, "object"):
		kind = "json"
	case slices.Contains(types, "string"):
	case slices.Contains(types, "boolean"):
		kind = "bool"
	case slices.Contains(types, "integer"):
		kind = "int"
	case slices.Contains(types, "number"):
		kind = "number"
	}
	return &paramValue{kind: kind}
}

func (v *paramValue) String() string { return "" }
func (v *paramValue) Type() string   { return v.kind }

// IsBoolFlag makes a boolean's flag work without a value, and help show
// that it takes [=true|false].
func (v *paramValue) IsBoolFlag() bool { return v.kind == "bool" }

func (v *paramValue) Set(s string) error {
	if v.kind == "list" {
		v.raw = append(v.raw, s)
	} else {
		v.raw = []string{s}
	}
	return nil
}

// value is the typed value for the request. A list flag takes one item
// per use, a JSON array, or, when its items are numbers, booleans or one of
// fixed values, comma-separated items. An object flag takes a JSON object.
// A value that does not parse as the type asked for stays a string, which
// validation then reports with the type it wanted.
func (v *paramValue) value(schema map[string]any) (any, error) {
	switch v.kind {
	case "list":
		items, _ := schema["items"].(map[string]any)
		out := []any{}
		for _, r := range v.raw {
			if strings.HasPrefix(strings.TrimSpace(r), "[") {
				var list []any
				if err := decodeJSON(r, &list); err != nil {
					return nil, fmt.Errorf("want a JSON array: %v", err)
				}
				out = append(out, list...)
				continue
			}
			parts := []string{r}
			if commaSeparated(items) {
				parts = strings.Split(r, ",")
			}
			for _, part := range parts {
				out = append(out, scalarValue(items, part))
			}
		}
		return out, nil
	case "json":
		var obj any
		if err := decodeJSON(v.raw[0], &obj); err != nil {
			return nil, fmt.Errorf("want a JSON object: %v", err)
		}
		return obj, nil
	}
	return scalarValue(schema, v.raw[0]), nil
}

// commaSeparated says whether a list's items can be given comma-separated:
// only when no item can itself hold a comma.
func commaSeparated(items map[string]any) bool {
	if items == nil {
		return false
	}
	if _, ok := items["enum"]; ok {
		return true
	}
	types := spec.Types(items)
	if len(types) == 0 {
		return false
	}
	for _, t := range types {
		if t != "integer" && t != "number" && t != "boolean" {
			return false
		}
	}
	return true
}

// scalarValue reads one typed value: a string as typed, a boolean or a
// number when the schema asks for one and it parses.
func scalarValue(schema map[string]any, raw string) any {
	types := spec.Types(schema)
	if slices.Contains(types, "string") || len(types) == 0 {
		return raw
	}
	text := strings.TrimSpace(raw)
	if slices.Contains(types, "boolean") {
		if b, err := strconv.ParseBool(text); err == nil {
			return b
		}
	}
	if slices.Contains(types, "integer") || slices.Contains(types, "number") {
		// Decode into any: decoding null into a json.Number gives an
		// empty one, which encodes as 0.
		var v any
		if err := decodeJSON(text, &v); err == nil {
			if n, ok := v.(json.Number); ok {
				return n
			}
		}
	}
	return raw
}

func decodeJSON(s string, v any) error {
	dec := json.NewDecoder(bytes.NewReader([]byte(s)))
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if rest := strings.TrimSpace(s[dec.InputOffset():]); rest != "" {
		return fmt.Errorf("unexpected %q after the JSON value", clipText(rest, 20))
	}
	return nil
}

func clipText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// firstSentence is a description's first sentence, for flag help, without
// backquotes: pflag would take the first backquoted word for the value's
// name. It ends with its paragraph; a line break inside one is a space.
func firstSentence(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "`", ""))
	s, _, _ = strings.Cut(s, "\n\n")
	s = strings.Join(strings.Fields(s), " ")
	if i := strings.Index(s, ". "); i >= 0 {
		s = s[:i+1]
	}
	return s
}
