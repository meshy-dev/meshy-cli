// Package skills holds the agent skills this repository publishes. The
// binary carries them, so `meshy skills` reads the ones written for its own
// version, with no skills directory on the machine.
package skills

import "embed"

// FS holds each skill's directory: <name>/SKILL.md and the files beside it.
// A skill added here is listed in the embed pattern too; a test fails when a
// directory with a SKILL.md is left out.
//
//go:embed meshy-cli
var FS embed.FS
