package agent

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"regexp"
	"slices"
	"testing"
)

// The shared case table is the oracle: each case is an agent's environment,
// captured or read from its shipped code, and the segment the User-Agent
// must carry. It is the same file as 0.8's tests/fixtures/agent-env-cases.json.
type fixtureCase struct {
	Name          string            `json:"name"`
	Platform      string            `json:"platform"`
	Env           map[string]string `json:"env"`
	ExistingPaths []string          `json:"existing_paths"`
	Agent         string            `json:"agent"`
	Via           *string           `json:"via"`
	Override      string            `json:"override"`
}

func loadCases(t *testing.T) []fixtureCase {
	t.Helper()
	b, err := os.ReadFile("testdata/agent-env-cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Cases []fixtureCase `json:"cases"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Cases) == 0 {
		t.Fatal("no cases")
	}
	return f.Cases
}

// goos maps the table's Node platform names to GOOS.
func goos(platform string) string {
	if platform == "win32" {
		return "windows"
	}
	return platform
}

func TestDetectSharedCases(t *testing.T) {
	for _, c := range loadCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			d := DetectOn(func(k string) string { return c.Env[k] }, goos(c.Platform),
				func(p string) bool { return slices.Contains(c.ExistingPaths, p) })
			if got := d.Token(); got != c.Agent {
				t.Errorf("token = %q, want %q", got, c.Agent)
			}
			if c.Via != nil {
				if d.Agent == nil || d.Agent.Via != *c.Via {
					t.Errorf("via = %+v, want %q", d.Agent, *c.Via)
				}
			}
			want := Override(c.Override)
			if want == "" {
				want = OverrideUnset
			}
			if d.Override != want {
				t.Errorf("override = %q, want %q", d.Override, want)
			}
		})
	}
}

// While the 0.8 sources sit beside the Go ones, both read one table.
func TestSharedCasesMatchTheTSCopy(t *testing.T) {
	ts, err := os.ReadFile("../../tests/fixtures/agent-env-cases.json")
	if os.IsNotExist(err) {
		t.Skip("no 0.8 copy in this tree")
	}
	if err != nil {
		t.Fatal(err)
	}
	ours, err := os.ReadFile("testdata/agent-env-cases.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(ts, ours) {
		t.Error("testdata/agent-env-cases.json differs from tests/fixtures/agent-env-cases.json; keep one table")
	}
}

func TestCursorSocketProbedOnlyForCursorOnLinux(t *testing.T) {
	var probed []string
	exists := func(p string) bool { probed = append(probed, p); return false }
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	DetectOn(env(map[string]string{"CLAUDE_CODE_CHILD_SESSION": "1"}), "linux", exists)
	DetectOn(env(map[string]string{"CURSOR_AGENT": "1"}), "darwin", exists)
	if len(probed) != 0 {
		t.Fatalf("probed %v", probed)
	}
	DetectOn(env(map[string]string{"CURSOR_AGENT": "1"}), "linux", exists)
	if !slices.Equal(probed, []string{"/run/cursor/api.sock"}) {
		t.Fatalf("probed %v", probed)
	}
}

func TestLongOddAIAgentStaysInCharset(t *testing.T) {
	raw := "-A." + string(bytes.Repeat([]byte("x"), 80)) + "\r\nY"
	d := DetectOn(func(k string) string {
		if k == "AI_AGENT" {
			return raw
		}
		return ""
	}, "linux", func(string) bool { return false })
	if d.Agent == nil || !regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,31}$`).MatchString(d.Agent.ID) {
		t.Fatalf("agent = %+v", d.Agent)
	}
}

// Pins of D-092's rules that the shared table does not reach on its own:
// each marker alone, the AI_AGENT values that name a surface, and the edges
// of the id charset and of MESHY_CLI_AGENT.
func TestDetectRuleEdges(t *testing.T) {
	long := func(n int) string { return string(bytes.Repeat([]byte("a"), n)) }
	cases := []struct {
		name     string
		env      map[string]string
		token    string
		via      string
		override Override
	}{
		{"Hermes from its own marker", map[string]string{"HERMES_AGENT": "true"}, "hermes-agent", "HERMES_AGENT", OverrideUnset},
		{"Kiro names both FIFOs", map[string]string{"AGENT_DISPLAY_OUT": "/tmp/a", "AGENT_CONTEXT_OUT": "/tmp/b"}, "kiro-cli", "AGENT_DISPLAY_OUT+AGENT_CONTEXT_OUT", OverrideUnset},
		{"Kiro's context FIFO alone is generic", map[string]string{"AGENT_CONTEXT_OUT": "/tmp/b"}, "", "", OverrideUnset},
		{"Copilot in VS Code through AI_AGENT", map[string]string{"AI_AGENT": "github_copilot_vscode_agent"}, "copilot/vscode", "AI_AGENT", OverrideUnset},
		{"Copilot CLI through AI_AGENT", map[string]string{"AI_AGENT": "github-copilot-cli"}, "copilot/cli", "AI_AGENT", OverrideUnset},
		{"a marker is read trimmed", map[string]string{"CURSOR_AGENT": " 1 "}, "cursor", "CURSOR_AGENT", OverrideUnset},
		{"AI_AGENT keeps a run of dashes", map[string]string{"AI_AGENT": "a--b"}, "a--b", "AI_AGENT", OverrideUnset},
		{"AI_AGENT loses trailing marks", map[string]string{"AI_AGENT": "Some Agent!"}, "some-agent", "AI_AGENT", OverrideUnset},
		{"AI_AGENT cut at 32 loses the marks before the cut", map[string]string{"AI_AGENT": long(31) + "-xyz"}, long(31), "AI_AGENT", OverrideUnset},
		{"MESHY_CLI_AGENT of 32", map[string]string{"MESHY_CLI_AGENT": long(32)}, long(32), "MESHY_CLI_AGENT", OverrideValid},
		{"MESHY_CLI_AGENT of 33", map[string]string{"MESHY_CLI_AGENT": long(33)}, "", "", OverrideInvalid},
		{"a surface of 16", map[string]string{"MESHY_CLI_AGENT": "x/" + long(16)}, "x/" + long(16), "MESHY_CLI_AGENT", OverrideValid},
		{"a surface of 17", map[string]string{"MESHY_CLI_AGENT": "x/" + long(17)}, "", "", OverrideInvalid},
		{"MESHY_CLI_AGENT with a space", map[string]string{"MESHY_CLI_AGENT": "my agent"}, "", "", OverrideInvalid},
		{"MESHY_CLI_AGENT outside the charset", map[string]string{"MESHY_CLI_AGENT": "grok_bot"}, "", "", OverrideInvalid},
		{"MESHY_CLI_AGENT with a mark outside the charset", map[string]string{"MESHY_CLI_AGENT": "grok!bot"}, "", "", OverrideInvalid},
		{"MESHY_CLI_AGENT starting with a dash", map[string]string{"MESHY_CLI_AGENT": "-x"}, "", "", OverrideInvalid},
		{"MESHY_CLI_AGENT with an empty surface", map[string]string{"MESHY_CLI_AGENT": "x/"}, "", "", OverrideInvalid},
		{"MESHY_CLI_AGENT NONE", map[string]string{"MESHY_CLI_AGENT": " NONE ", "CURSOR_AGENT": "1"}, "", "", OverrideNone},
		// Values read as 0.8 (JavaScript) reads them: toLowerCase maps U+0130
		// to "i" and a combining dot, the Kelvin sign to "k"; trim drops
		// U+FEFF and keeps U+0085.
		{"MESHY_CLI_AGENT with a dotted capital I", map[string]string{"MESHY_CLI_AGENT": "\u0130stanbul-bot", "CURSOR_AGENT": "1"}, "cursor", "CURSOR_AGENT", OverrideInvalid},
		{"AI_AGENT with a dotted capital I", map[string]string{"AI_AGENT": "\u0130stanbul-bot"}, "i-stanbul-bot", "AI_AGENT", OverrideUnset},
		{"MESHY_CLI_AGENT with a Kelvin sign", map[string]string{"MESHY_CLI_AGENT": "\u212Aelvin"}, "kelvin", "MESHY_CLI_AGENT", OverrideValid},
		{"AI_AGENT with a Kelvin sign", map[string]string{"AI_AGENT": "\u212Aelvin"}, "kelvin", "AI_AGENT", OverrideUnset},
		{"MESHY_CLI_AGENT after a byte order mark", map[string]string{"MESHY_CLI_AGENT": "\uFEFFgrok"}, "grok", "MESHY_CLI_AGENT", OverrideValid},
		{"MESHY_CLI_AGENT before a next-line character", map[string]string{"MESHY_CLI_AGENT": "grok\u0085"}, "", "", OverrideInvalid},
		{"a marker after a byte order mark", map[string]string{"CURSOR_AGENT": "\uFEFF1"}, "cursor", "CURSOR_AGENT", OverrideUnset},
		{"a marker before a next-line character", map[string]string{"CURSOR_AGENT": "1\u0085"}, "", "", OverrideUnset},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := DetectOn(func(k string) string { return c.env[k] }, "linux", func(string) bool { return false })
			via := ""
			if d.Agent != nil {
				via = d.Agent.Via
			}
			if d.Token() != c.token || via != c.via || d.Override != c.override {
				t.Errorf("got %q via %q (%s), want %q via %q (%s)", d.Token(), via, d.Override, c.token, c.via, c.override)
			}
		})
	}
}

// Every value the surface folds read, as 0.8 folds it: a value that is not
// in a fold sends no surface of its own (Claude Code's "other").
func TestSurfaceFolds(t *testing.T) {
	cases := []struct{ marker, value, entry, token string }{
		{"CLAUDE_CODE_CHILD_SESSION", "1", "cli", "claude-code/cli"},
		{"CLAUDE_CODE_CHILD_SESSION", "1", "sdk-cli", "claude-code/cli"},
		{"CLAUDE_CODE_CHILD_SESSION", "1", "sdk-ts", "claude-code/sdk"},
		{"CLAUDE_CODE_CHILD_SESSION", "1", "sdk-py", "claude-code/sdk"},
		{"CLAUDE_CODE_CHILD_SESSION", "1", "claude-desktop", "claude-code/desktop"},
		{"CLAUDE_CODE_CHILD_SESSION", "1", "claude-desktop-3p", "claude-code/desktop"},
		{"CLAUDE_CODE_CHILD_SESSION", "1", "remote_desktop", "claude-code/desktop"},
		{"CLAUDE_CODE_CHILD_SESSION", "1", "claude-vscode", "claude-code/vscode"},
		{"CLAUDE_CODE_CHILD_SESSION", "1", "claude-code-github-action", "claude-code/action"},
		{"CLAUDE_CODE_CHILD_SESSION", "1", "local-agent", "claude-code/cowork"},
		{"CLAUDE_CODE_CHILD_SESSION", "1", "local_agent", "claude-code/cowork"},
		{"CLAUDE_CODE_CHILD_SESSION", "1", "remote_cowork", "claude-code/cowork"},
		{"CLAUDE_CODE_CHILD_SESSION", "1", "claude-coworker-mac", "claude-code/cowork"},
		{"CLAUDE_CODE_CHILD_SESSION", "1", "remote-mobile", "claude-code/remote"},
		{"CLAUDE_CODE_CHILD_SESSION", "1", "something-new", "claude-code/other"},
		{"CODEX_THREAD_ID", "t", "Codex Desktop", "codex/desktop"},
		{"CODEX_THREAD_ID", "t", "codex_work_desktop", "codex/desktop"},
		{"CODEX_THREAD_ID", "t", "codex_sdk_ts", "codex/sdk"},
		{"CODEX_THREAD_ID", "t", "codex_vscode", "codex"},
	}
	for _, c := range cases {
		entry := "CLAUDE_CODE_ENTRYPOINT"
		if c.marker == "CODEX_THREAD_ID" {
			entry = "CODEX_INTERNAL_ORIGINATOR_OVERRIDE"
		}
		m := map[string]string{c.marker: c.value, entry: c.entry}
		d := DetectOn(func(k string) string { return m[k] }, "linux", func(string) bool { return false })
		if d.Token() != c.token {
			t.Errorf("%s=%q: %q, want %q", entry, c.entry, d.Token(), c.token)
		}
	}
}

// One agent inside another inherits its variables: every command-line agent
// wins over every IDE agent's marker and over a generic AI_AGENT, and every
// IDE agent wins over a generic AI_AGENT (D-092), as in 0.8.
func TestInnerAgentWins(t *testing.T) {
	outer := map[string]string{"COPILOT_AGENT": "1", "CURSOR_AGENT": "1", "CLINE_ACTIVE": "true", "ROO_ACTIVE": "true", "AI_AGENT": "some-agent"}
	commandLine := []struct {
		token, via string
		env        map[string]string
	}{
		{"hermes-agent", "HERMES_AGENT", map[string]string{"HERMES_AGENT": "true"}},
		{"dsh", "DSH_SHELL", map[string]string{"DSH_SHELL": "1"}},
		{"opencode", "OPENCODE", map[string]string{"OPENCODE": "1"}},
		{"gemini-cli", "GEMINI_CLI", map[string]string{"GEMINI_CLI": "1"}},
		{"kiro-cli", "AGENT_DISPLAY_OUT+AGENT_CONTEXT_OUT", map[string]string{"AGENT_DISPLAY_OUT": "/tmp/a", "AGENT_CONTEXT_OUT": "/tmp/b"}},
		{"codex", "CODEX_THREAD_ID", map[string]string{"CODEX_THREAD_ID": "t"}},
		{"claude-code", "CLAUDE_CODE_CHILD_SESSION", map[string]string{"CLAUDE_CODE_CHILD_SESSION": "1"}},
	}
	for _, c := range commandLine {
		m := maps.Clone(outer)
		maps.Copy(m, c.env)
		d := DetectOn(func(k string) string { return m[k] }, "darwin", func(string) bool { return false })
		if d.Token() != c.token || d.Agent.Via != c.via {
			t.Errorf("%s inside the IDE agents: %q via %+v, want %q via %s", c.token, d.Token(), d.Agent, c.token, c.via)
		}
	}
	ide := []struct{ marker, value, token string }{
		{"COPILOT_AGENT", "1", "copilot/vscode"},
		{"CURSOR_AGENT", "1", "cursor"},
		{"CLINE_ACTIVE", "true", "cline"},
		{"ROO_ACTIVE", "true", "roo-code"},
	}
	for _, c := range ide {
		m := map[string]string{c.marker: c.value, "AI_AGENT": "some-agent"}
		d := DetectOn(func(k string) string { return m[k] }, "darwin", func(string) bool { return false })
		if d.Token() != c.token || d.Agent.Via != c.marker {
			t.Errorf("%s with a generic AI_AGENT: %q via %+v, want %q", c.marker, d.Token(), d.Agent, c.token)
		}
	}
}
