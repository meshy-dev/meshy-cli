// Package catalog is the generated description of every API command: what
// each command sends, its parameters and their JSON Schemas, and what it gets
// back. cmd/catalog-gen writes catalog.json from spec/openapi.v2.json and
// overlay/cli.yaml; this package embeds it. A run usually builds its own
// from the spec the docs site publishes (internal/catalog/live) and falls
// back to this one.
//
// Do not edit catalog.json by hand: change the spec or the overlay and run
// `go generate ./internal/catalog`.
package catalog

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/meshy-dev/meshy-cli/apiv2/spec"
)

//go:generate go run ../../cmd/catalog-gen

//go:embed catalog.json
var embedded []byte

// Parameter locations, as the spec reader names them.
const (
	InPath   = spec.InPath
	InQuery  = spec.InQuery
	InHeader = spec.InHeader
	InBody   = spec.InBody
)

// Response kinds, as the spec reader names them.
const (
	ResponseObject = spec.ResponseObject // one JSON object
	ResponseList   = spec.ResponseList   // a JSON array, or an object whose data is one
	ResponseStream = spec.ResponseStream // Server-Sent Events
	ResponseEmpty  = spec.ResponseEmpty  // no body
)

// Catalog is every generated command.
type Catalog struct {
	Spec SpecInfo `json:"spec"`
	// Scopes is the union of every command's scopes, sorted.
	Scopes []string `json:"scopes"`
	// ResponseScopes are the scopes a login asks for beside Scopes: each
	// changes only what a response holds, so no command declares it
	// (overlay/cli.yaml response_scopes). Sorted.
	ResponseScopes []string  `json:"response_scopes"`
	Commands       []Command `json:"commands"`
}

// SpecInfo names the spec the catalog was generated from.
type SpecInfo struct {
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}

// Command is one API operation as a CLI command.
type Command struct {
	// Path is the command path, verb last: ["print", "analyze", "create"].
	Path        []string `json:"path"`
	OperationID string   `json:"operation_id"`
	Method      string   `json:"method"`
	// HTTPPath is the operation's path template under the API base URL,
	// such as /v2/tasks/{id}.
	HTTPPath    string `json:"http_path"`
	Summary     string `json:"summary,omitempty"`
	Description string `json:"description,omitempty"`
	// Scopes are the OAuth scopes the operation needs.
	Scopes     []string    `json:"scopes,omitempty"`
	Pagination *Pagination `json:"pagination,omitempty"`
	// Stream describes the events of a Server-Sent Events response.
	Stream *Stream `json:"stream,omitempty"`
	// Args are the path parameters, in path order; they are positional.
	Args []Param `json:"args,omitempty"`
	// Params are the query, header and body parameters, sorted by flag name.
	Params []Param `json:"params,omitempty"`
	// BodyDescription is the request body's own description.
	BodyDescription string `json:"body_description,omitempty"`
	// Exclusive lists groups of parameters (by wire name) of which a request
	// may send at most one.
	Exclusive [][]string `json:"exclusive,omitempty"`
	// OneOf lists groups of parameters (by wire name) of which a request
	// must send at least one. A group in both lists takes exactly one.
	OneOf [][]string `json:"one_of,omitempty"`
	// Billing says whether the call may spend credits: BillingMayCharge or
	// BillingNone. Every create has one, from the overlay.
	Billing string `json:"billing,omitempty"`
	// Hint is advice on when and how to use the command, from the overlay.
	Hint string `json:"hint,omitempty"`
	// Media are the body fields that refer to a media file and so also take
	// a local file path, from the overlay, sorted by field.
	Media    []Media  `json:"media,omitempty"`
	Response Response `json:"response"`
}

// Billing categories.
const (
	BillingMayCharge = "may-charge"
	BillingNone      = "none"
)

// Media kinds: what the file a media field refers to holds.
const (
	MediaImage = "image"
	MediaModel = "model"
	MediaVideo = "video"
)

// Media is a body field that refers to a media file by URL. On the command
// line it also takes a local file path, sent inline as a data URI.
type Media struct {
	// Field is the body field's wire name. A field whose schema is an array
	// takes one reference per item.
	Field string `json:"field"`
	// Kind is MediaImage, MediaModel or MediaVideo.
	Kind string `json:"kind"`
}

// Pagination says how a list command pages; Stream describes a
// Server-Sent Events response; Response is what a successful call returns.
// The spec reader reads them from the spec, and catalog.json holds them as
// it does.
type (
	Pagination = spec.Pagination
	Stream     = spec.Stream
	Response   = spec.Response
)

// Param is one parameter of a command.
type Param struct {
	// Name is the flag name without dashes, or the argument name for a path
	// parameter.
	Name string `json:"name"`
	// Field is the name on the wire: the body field, query parameter, header
	// or path parameter. A dotted body field (output.format) is a field of
	// an object body field: its flag sets that one field, over what the
	// object's own flag sent.
	Field       string `json:"field"`
	In          string `json:"in"`
	Required    bool   `json:"required,omitempty"`
	Description string `json:"description,omitempty"`
	// Schema is the parameter's JSON Schema with every $ref resolved and its
	// own description moved to Description.
	Schema map[string]any `json:"schema"`
}

// Name is the dotted command name used in the output envelope:
// "print.analyze.create".
func (c *Command) Name() string { return strings.Join(c.Path, ".") }

// Param returns the parameter whose wire name is field, or nil.
func (c *Command) Param(field string) *Param {
	for i := range c.Params {
		if c.Params[i].Field == field {
			return &c.Params[i]
		}
	}
	return nil
}

// MediaKind is the media kind of the body field whose wire name is field,
// or "" when it is not a media field.
func (c *Command) MediaKind(field string) string {
	for _, m := range c.Media {
		if m.Field == field {
			return m.Kind
		}
	}
	return ""
}

var (
	loadOnce sync.Once
	loaded   *Catalog
	loadErr  error
)

// Load returns the embedded catalog.
func Load() (*Catalog, error) {
	loadOnce.Do(func() {
		loaded, loadErr = Parse(embedded)
	})
	return loaded, loadErr
}

// Parse decodes a catalog.json.
func Parse(b []byte) (*Catalog, error) {
	var c Catalog
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("catalog: %w", err)
	}
	return &c, nil
}

// Find returns the command whose path is path, or nil.
func (c *Catalog) Find(path []string) *Command {
	for i := range c.Commands {
		if slices.Equal(c.Commands[i].Path, path) {
			return &c.Commands[i]
		}
	}
	return nil
}
