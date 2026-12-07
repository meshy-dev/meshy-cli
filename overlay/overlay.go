// Package overlay embeds cli.yaml, what the CLI adds by hand to the commands
// generated from the API spec, so a run can build its command catalog from a
// spec fetched at run time with the same overlay cmd/catalog-gen used.
package overlay

import _ "embed"

// CLI is cli.yaml.
//
//go:embed cli.yaml
var CLI []byte
