package version

import (
	"regexp"
	"runtime"
	"strings"
	"testing"
)

func TestUserAgentPlatform(t *testing.T) {
	cases := []struct{ goos, goarch, want string }{
		{"windows", "amd64", "meshy-cli/1.0.0 (win32 x64; go1.27.0)"},
		{"linux", "amd64", "meshy-cli/1.0.0 (linux x64; go1.27.0)"},
		{"darwin", "arm64", "meshy-cli/1.0.0 (darwin arm64; go1.27.0)"},
		{"darwin", "amd64", "meshy-cli/1.0.0 (darwin x64; go1.27.0)"},
		{"linux", "arm64", "meshy-cli/1.0.0 (linux arm64; go1.27.0)"},
		{"windows", "arm64", "meshy-cli/1.0.0 (win32 arm64; go1.27.0)"},
		{"windows", "386", "meshy-cli/1.0.0 (win32 ia32; go1.27.0)"},
	}
	for _, c := range cases {
		if got := userAgent("1.0.0", c.goos, c.goarch, "go1.27.0", "", ""); got != c.want {
			t.Errorf("userAgent(%s/%s) = %q, want %q", c.goos, c.goarch, got, c.want)
		}
	}
	if got, want := userAgent("1.0.0", "darwin", "arm64", "go1.27.0", "claude-code/desktop", "meshy-dcc/0.2.2 (blender)"),
		"meshy-cli/1.0.0 (darwin arm64; go1.27.0; agent claude-code/desktop) meshy-dcc/0.2.2 (blender)"; got != want {
		t.Errorf("userAgent with agent and client = %q, want %q", got, want)
	}
}

// env is a run's environment holding only kv.
func env(kv ...string) func(string) string {
	m := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return func(k string) string { return m[k] }
}

const meshy = "https://api.meshy.ai/openapi/v2/balance"

// withAgent is the plain string with an agent segment added inside the
// parentheses.
func withAgent(token string) string {
	return strings.TrimSuffix(UserAgent(env()), ")") + "; agent " + token + ")"
}

// The running binary's own User-Agent has the documented shape, and an
// empty environment adds nothing to it.
func TestUserAgentOfThisBuild(t *testing.T) {
	re := regexp.MustCompile(`^meshy-cli/\S+ \((win32|darwin|linux|[a-z]+) [a-z0-9]+; go\S+\)$`)
	if got := UserAgent(env()); !re.MatchString(got) || strings.Contains(got, "agent") {
		t.Errorf("UserAgent() = %q", got)
	}
	if got := APIUserAgent(env(), meshy); got != UserAgent(env()) {
		t.Errorf("APIUserAgent without an agent = %q", got)
	}
	if got := UserAgent(env("MESHY_CLI_CLIENT", "   ")); got != UserAgent(env()) {
		t.Errorf("a blank client: %q", got)
	}
}

func TestClientAfterTheParentheses(t *testing.T) {
	plain := UserAgent(env())
	if got, want := UserAgent(env("MESHY_CLI_CLIENT", "meshy-dcc/0.2.2 (blender)")), plain+" meshy-dcc/0.2.2 (blender)"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got, want := APIUserAgent(env("MESHY_CLI_CLIENT", " meshy-dcc/0.2.2 "), meshy), plain+" meshy-dcc/0.2.2"; got != want {
		t.Errorf("API: got %q, want %q", got, want)
	}
}

// Inside DeepSeek Harness a request still ends in dsh after the parentheses
// (D-087), and the agent segment says dsh too; MESHY_CLI_CLIENT still wins
// after the parentheses.
func TestDeepSeekHarness(t *testing.T) {
	plain := UserAgent(env())
	cases := []struct {
		name string
		got  string
		want string
	}{
		{"API to Meshy", APIUserAgent(env("DSH_SHELL", "1"), meshy), withAgent("dsh") + " dsh"},
		{"API to Meshy, client set", APIUserAgent(env("DSH_SHELL", "1", "MESHY_CLI_CLIENT", "meshy-dcc/0.2.2"), meshy), withAgent("dsh") + " meshy-dcc/0.2.2"},
		{"sign-in and downloads", UserAgent(env("DSH_SHELL", "1")), plain + " dsh"},
		{"API elsewhere", APIUserAgent(env("DSH_SHELL", "1"), "http://127.0.0.1:9/openapi/v2/balance"), plain + " dsh"},
		{"DSH_SHELL=0", APIUserAgent(env("DSH_SHELL", "0"), meshy), plain},
		{"agent detection off", APIUserAgent(env("DSH_SHELL", "1", "MESHY_CLI_AGENT", "none"), meshy), plain + " dsh"},
		// MESHY_CLI_CLIENT is trimmed as 0.8 (JavaScript) trims it: a byte
		// order mark alone is blank, a next-line character is not, and
		// a value that is not blank but has nothing printable leaves no tag.
		{"a client of a byte order mark", UserAgent(env("DSH_SHELL", "1", "MESHY_CLI_CLIENT", "\uFEFF")), plain + " dsh"},
		{"a client of a next-line character", UserAgent(env("DSH_SHELL", "1", "MESHY_CLI_CLIENT", "\u0085")), plain},
		{"a client with nothing printable", UserAgent(env("DSH_SHELL", "1", "MESHY_CLI_CLIENT", "\u00e9")), plain},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, c.got, c.want)
		}
	}
}

// The value lands in an HTTP header: it must never carry a line break or
// grow without bound.
func TestClientIsSanitized(t *testing.T) {
	ua := UserAgent(env("MESHY_CLI_CLIENT", "meshy-dcc/0.2.2\r\nX-Injected: 1 é"))
	if strings.ContainsAny(ua, "\r\n") || !strings.HasSuffix(ua, "meshy-dcc/0.2.2X-Injected: 1") {
		t.Errorf("got %q", ua)
	}
	if got, want := UserAgent(env("MESHY_CLI_CLIENT", strings.Repeat("x", 500))), UserAgent(env())+" "+strings.Repeat("x", 100); got != want {
		t.Errorf("a long client: %q, want its first 100 characters", got)
	}
}

func TestAgentInsideTheParentheses(t *testing.T) {
	plain := UserAgent(env())
	cases := []struct {
		name string
		got  string
		want string
	}{
		{"cursor", APIUserAgent(env("CURSOR_AGENT", "1"), meshy), withAgent("cursor")},
		{"claude desktop with a client",
			APIUserAgent(env("CLAUDE_CODE_CHILD_SESSION", "1", "CLAUDE_CODE_ENTRYPOINT", "claude-desktop", "MESHY_CLI_CLIENT", "meshy-3d-agent/0.9.2"), meshy),
			withAgent("claude-code/desktop") + " meshy-3d-agent/0.9.2"},
		{"MESHY_CLI_AGENT=none", APIUserAgent(env("CURSOR_AGENT", "1", "MESHY_CLI_AGENT", "none"), meshy), plain},
		{"MESHY_CLI_AGENT names one", APIUserAgent(env("MESHY_CLI_AGENT", "Grok-Bot"), meshy), withAgent("grok-bot")},
		{"never on the plain string", UserAgent(env("CURSOR_AGENT", "1")), plain},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, c.got, c.want)
		}
	}
}

// The readers known to us take the platform from the parentheses (their
// first token) and the tool name from after them: both read the same with
// an agent segment.
func TestReadersReadTheSame(t *testing.T) {
	ua := APIUserAgent(env("CURSOR_AGENT", "1", "MESHY_CLI_CLIENT", "meshy-dcc/0.2.2 (blender)"), meshy)
	inner := regexp.MustCompile(`\(([^)]+)\)`).FindStringSubmatch(ua)[1]
	if got := regexp.MustCompile(`[\s;]`).Split(inner, -1)[0]; got != nodePlatform(runtime.GOOS) {
		t.Errorf("platform read as %q from %q", got, ua)
	}
	after := strings.TrimSpace(ua[strings.Index(ua, ")")+1:])
	if got := regexp.MustCompile(`[\s/;]`).Split(after, -1)[0]; got != "meshy-dcc" {
		t.Errorf("tool read as %q from %q", got, ua)
	}
}

// Only a Meshy host is told the agent, decided by where the request goes;
// a server on this machine is not, since nothing says whose it is.
func TestAgentOnlyToMeshy(t *testing.T) {
	e := env("MESHY_CLI_AGENT", "test-agent")
	tagged, plain := withAgent("test-agent"), UserAgent(e)
	for _, u := range []string{
		"https://api.meshy.ai/openapi/v2/balance",
		"https://api.staging.meshy.ai/openapi/v2",
		"https://api.meshy.cn/openapi/creative-lab/x",
		"https://API.Meshy.AI./openapi/v2",
		"https://meshy.ai/openapi/v2",
	} {
		if got := APIUserAgent(e, u); got != tagged {
			t.Errorf("%s: %q, want the agent", u, got)
		}
	}
	for _, u := range []string{
		"https://api.example.com/openapi/v2",
		"https://meshy.ai.example.com/openapi/v2",
		"https://notmeshy.ai/openapi/v2",
		"https://meshy.ai-proxy.example/openapi/v2",
		"http://10.0.0.5/openapi/v2",
		"http://localhost:8080/openapi/v2",
		"http://127.0.0.1:9/openapi/v2",
		"http://[::1]:9/openapi/v2",
		"not a url",
		"://api.meshy.ai",
	} {
		if got := APIUserAgent(e, u); got != plain {
			t.Errorf("%s: %q, want no agent", u, got)
		}
	}
}
