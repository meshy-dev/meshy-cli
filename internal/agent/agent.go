// Package agent says which AI coding agent is running this command, read
// from the variables the agent sets on the commands it executes. The answer
// only tags the User-Agent of API requests and doctor's report, so usage can
// be told apart by agent; no behaviour depends on it, and like the rest of a
// User-Agent it is self-reported (D-092, D-107).
//
// Only markers with first-party evidence count: the agent's own docs, source
// or shipped code. Signals that a human's terminal carries too
// (TERM_PROGRAM, VSCODE_*, CLAUDECODE alone, the retired CURSOR_TRACE_ID) or
// that are only user configuration are deliberately not read.
//
// Order matters when one agent runs inside another, because the inner one
// inherits the outer one's variables. A command-line agent started by an IDE
// agent is the one actually running the command, so command-line agents are
// checked first; the generic AI_AGENT comes last, since some agents leave an
// existing value alone and it is often the outer agent's.
//
// MESHY_CLI_AGENT names the agent explicitly (for an agent with no marker),
// or turns detection off with "none".
//
// The rules and the case table (testdata/agent-env-cases.json) are those of
// meshy-cli 0.8 (src/internal/agent.ts on the release/0.8 branch).
package agent

import (
	"os"
	"regexp"
	"runtime"
	"strings"
	"unicode"
)

// Agent is the agent the User-Agent names.
type Agent struct {
	// ID is a fixed lowercase id, such as "cursor" or "claude-code".
	ID string `json:"id"`
	// Surface is a sub-surface from a small fixed vocabulary, such as
	// "desktop"; "" when unknown.
	Surface string `json:"surface"`
	// Via is the variable that decided it: a name, never a value.
	Via string `json:"via"`
}

// Override is what MESHY_CLI_AGENT said.
type Override string

const (
	// OverrideUnset: MESHY_CLI_AGENT is unset or blank.
	OverrideUnset Override = "unset"
	// OverrideNone: MESHY_CLI_AGENT=none, detection is off.
	OverrideNone Override = "none"
	// OverrideValid: MESHY_CLI_AGENT names the agent.
	OverrideValid Override = "valid"
	// OverrideInvalid: MESHY_CLI_AGENT was ignored, and detection went on.
	OverrideInvalid Override = "invalid"
)

// Detection is the agent found, if any, and what MESHY_CLI_AGENT said.
type Detection struct {
	Agent    *Agent
	Override Override
}

// Token is the User-Agent's agent segment: "cursor", "claude-code/desktop";
// "" when there is no agent.
func (d Detection) Token() string {
	if d.Agent == nil {
		return ""
	}
	if d.Agent.Surface != "" {
		return d.Agent.ID + "/" + d.Agent.Surface
	}
	return d.Agent.ID
}

// Detect reads the environment getenv gives (nil: the process's) on this
// machine.
func Detect(getenv func(string) string) Detection {
	if getenv == nil {
		getenv = os.Getenv
	}
	return DetectOn(getenv, runtime.GOOS, exists)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// DetectOn reads the environment getenv gives on an OS named as GOOS names
// it, with exists saying whether a path exists.
func DetectOn(getenv func(string) string, goos string, exists func(string) bool) Detection {
	e := env{getenv}
	override := OverrideUnset
	if named := lower(e.value("MESHY_CLI_AGENT")); named != "" {
		if named == "none" {
			return Detection{Override: OverrideNone}
		}
		if m := overridePattern.FindStringSubmatch(named); m != nil {
			return Detection{Agent: &Agent{ID: m[1], Surface: m[2], Via: "MESHY_CLI_AGENT"}, Override: OverrideValid}
		}
		override = OverrideInvalid
	}

	for _, r := range rules {
		if via := r.match(e); via != "" {
			a := &Agent{ID: r.id, Via: via}
			if r.surface != nil {
				a.Surface = r.surface(e, goos, exists)
			}
			return Detection{Agent: a, Override: override}
		}
	}

	if ai := e.value("AI_AGENT"); ai != "" && !claudeAny.MatchString(ai) {
		if known, ok := aiAgentNames[ai]; ok {
			return Detection{Agent: &Agent{ID: known.id, Surface: known.surface, Via: "AI_AGENT"}, Override: override}
		}
		if id := genericAIAgent(ai); id != "" {
			return Detection{Agent: &Agent{ID: id, Via: "AI_AGENT"}, Override: override}
		}
	}
	return Detection{Override: override}
}

var (
	// overridePattern is a MESHY_CLI_AGENT value that names an agent:
	// <id>[/<surface>].
	overridePattern = regexp.MustCompile(`^([a-z0-9][a-z0-9.-]{0,31})(?:/([a-z0-9][a-z0-9.-]{0,15}))?$`)
	// claudeAgent is the AI_AGENT Claude Code sets on the commands its
	// model runs: claude-code_<version>_agent.
	claudeAgent = regexp.MustCompile(`^claude-code_[0-9-]+_agent$`)
	// claudeAny is any AI_AGENT of Claude Code's; hooks, MCP servers and
	// other processes Claude Code itself starts carry its _harness form.
	claudeAny = regexp.MustCompile(`^claude-code[_/]`)
)

const cursorCloudSocket = "/run/cursor/api.sock"

type env struct{ getenv func(string) string }

func (e env) value(name string) string { return Trim(e.getenv(name)) }

// Trim trims s as JavaScript's String.prototype.trim does, so a value reads
// as 0.8 reads it: U+FEFF counts as space there and U+0085 does not, the
// other way round from strings.TrimSpace.
func Trim(s string) string {
	return strings.TrimFunc(s, func(r rune) bool { return r == '\uFEFF' || (r != '\u0085' && unicode.IsSpace(r)) })
}

// lower lowercases an agent id (MESHY_CLI_AGENT, AI_AGENT) as JavaScript's
// String.prototype.toLowerCase does, before it is matched against or cut to
// the id charset. strings.ToLower differs from it in U+0130, which it maps
// to "i" and JavaScript to "i" with a combining dot above, outside the
// charset, and in a final sigma, outside the charset either way.
func lower(s string) string { return strings.ToLower(strings.ReplaceAll(s, "\u0130", "i\u0307")) }

// is is name when the variable is set to expected, else "".
func (e env) is(name, expected string) string {
	if e.value(name) == expected {
		return name
	}
	return ""
}

type rule struct {
	id string
	// match is the name of the variable that matched, or "".
	match   func(env) string
	surface func(e env, goos string, exists func(string) bool) string
}

var rules = []rule{
	{id: "hermes-agent", match: func(e env) string { return e.is("HERMES_AGENT", "true") }},
	{id: "dsh", match: func(e env) string { return e.is("DSH_SHELL", "1") }},
	{id: "opencode", match: func(e env) string { return e.is("OPENCODE", "1") }},
	{id: "gemini-cli", match: func(e env) string { return e.is("GEMINI_CLI", "1") }},
	{
		// Kiro CLI exports a pair of per-call FIFOs only while it drives
		// the command; either name alone is generic.
		id: "kiro-cli",
		match: func(e env) string {
			if e.value("AGENT_DISPLAY_OUT") != "" && e.value("AGENT_CONTEXT_OUT") != "" {
				return "AGENT_DISPLAY_OUT+AGENT_CONTEXT_OUT"
			}
			return ""
		},
	},
	{
		id: "codex",
		match: func(e env) string {
			if e.value("CODEX_THREAD_ID") != "" {
				return "CODEX_THREAD_ID"
			}
			return e.is("CODEX_CI", "1")
		},
		surface: codexSurface,
	},
	{
		id: "claude-code",
		match: func(e env) string {
			ai := e.value("AI_AGENT")
			if claudeAgent.MatchString(ai) {
				return "AI_AGENT"
			}
			// Hooks and status lines carry CLAUDE_CODE_CHILD_SESSION too,
			// beside the _harness AI_AGENT: not a command the model ran.
			// Without a Claude AI_AGENT (older releases), the child marker
			// decides.
			if claudeAny.MatchString(ai) {
				return ""
			}
			return e.is("CLAUDE_CODE_CHILD_SESSION", "1")
		},
		surface: claudeSurface,
	},
	{
		id: "copilot",
		match: func(e env) string {
			if via := e.is("COPILOT_AGENT", "1"); via != "" {
				return via
			}
			return e.is("AI_AGENT", "github_copilot_vscode_agent")
		},
		surface: func(env, string, func(string) bool) string { return "vscode" },
	},
	{id: "cursor", match: func(e env) string { return e.is("CURSOR_AGENT", "1") }, surface: cursorSurface},
	{id: "cline", match: func(e env) string { return e.is("CLINE_ACTIVE", "true") }},
	{id: "roo-code", match: func(e env) string { return e.is("ROO_ACTIVE", "true") }},
}

// claudeSurface is CLAUDE_CODE_ENTRYPOINT, folded into a few surfaces; the
// raw value is never sent.
func claudeSurface(e env, _ string, _ func(string) bool) string {
	entry := e.value("CLAUDE_CODE_ENTRYPOINT")
	switch entry {
	case "":
		return ""
	case "cli", "sdk-cli":
		return "cli"
	case "sdk-ts", "sdk-py":
		return "sdk"
	case "claude-desktop", "claude-desktop-3p", "remote_desktop":
		return "desktop"
	case "claude-vscode":
		return "vscode"
	case "claude-code-github-action":
		return "action"
	case "local-agent", "local_agent", "remote_cowork":
		return "cowork"
	}
	switch {
	case strings.HasPrefix(entry, "claude-coworker"):
		return "cowork"
	case strings.HasPrefix(entry, "remote"):
		return "remote"
	}
	return "other"
}

// codexSurface: the desktop app passes its originator to the commands it
// runs; the CLI and the IDE extension do not.
func codexSurface(e env, _ string, _ func(string) bool) string {
	switch e.value("CODEX_INTERNAL_ORIGINATOR_OVERRIDE") {
	case "Codex Desktop", "codex_work_desktop":
		return "desktop"
	case "codex_sdk_ts":
		return "sdk"
	}
	return ""
}

// cursorSurface: Cursor's cloud machines serve agent metadata on a unix
// socket; nothing is read from it.
func cursorSurface(e env, goos string, exists func(string) bool) string {
	if goos != "linux" {
		return ""
	}
	socket := e.value("CURSOR_AGENT_SOCKET")
	if socket == "" {
		socket = cursorCloudSocket
	}
	if exists(socket) {
		return "cloud"
	}
	return ""
}

// aiAgentNames are the known AI_AGENT values that differ from our ids.
var aiAgentNames = map[string]struct{ id, surface string }{
	"github_copilot_cloud_agent": {"copilot", "cloud"},
	"github-copilot-cli":         {"copilot", "cli"},
	"opencode":                   {"opencode", ""},
	"hermes-agent":               {"hermes-agent", ""},
}

var (
	notIDChars    = regexp.MustCompile(`[^a-z0-9.-]+`)
	leadingMarks  = regexp.MustCompile(`^[.-]+`)
	trailingMarks = regexp.MustCompile(`[.-]+$`)
)

// genericAIAgent is any other AI_AGENT value, cut to the id charset:
// lowercase letters, digits, '.' and '-', at most 32.
func genericAIAgent(raw string) string {
	id := notIDChars.ReplaceAllString(lower(raw), "-")
	id = leadingMarks.ReplaceAllString(id, "")
	if len(id) > 32 {
		id = id[:32]
	}
	return trailingMarks.ReplaceAllString(id, "")
}
