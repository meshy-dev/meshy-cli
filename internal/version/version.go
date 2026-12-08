// Package version holds the build's version and the User-Agent it sends.
package version

import (
	"fmt"
	"net/url"
	"os"
	"runtime"
	"strings"

	"github.com/meshy-dev/meshy-cli/internal/agent"
)

// Version is the CLI version, set at build time with
// -ldflags "-X github.com/meshy-dev/meshy-cli/internal/version.Version=1.2.3".
// A plain `go build` reports 0.0.0-dev.
var Version = "0.0.0-dev"

// maxClient caps MESHY_CLI_CLIENT's part of the User-Agent.
const maxClient = 100

// UserAgent is the User-Agent of every request but those of the API client
// to a Meshy host: sign-in, refresh and revocation, as 0.8 sends them; file
// downloads and the spec fetch, which follow redirects to hosts not chosen
// here; and API requests to any other host:
//
//	meshy-cli/<version> (<platform> <arch>; go<version>)[ <client>]
//
// Platform and arch use Node's names (win32 x64, darwin arm64, linux x64),
// the names the 0.x releases sent, so the server-side readers that take the
// platform from inside the parentheses keep working unchanged.
//
// A tool that runs meshy-cli for its users, such as Meshy DCC Core, names
// itself in MESHY_CLI_CLIENT ("meshy-dcc/0.2.2 (blender)"), appended after
// the parentheses so the API can tell which product a request came through
// (D-087, D-092). Only printable ASCII is kept, which also keeps CR and LF
// out of the header. DeepSeek Harness sets DSH_SHELL=1 on every model shell
// call but lets a plugin add only DSH_* variables, so without
// MESHY_CLI_CLIENT such a call is tagged "dsh" there.
//
// getenv is the run's environment; nil is the process's.
func UserAgent(getenv func(string) string) string {
	return userAgent(Version, runtime.GOOS, runtime.GOARCH, runtime.Version(), "", client(orEnv(getenv)))
}

// APIUserAgent is the User-Agent of an API request to rawURL. It names the
// AI agent running the command (package agent) inside the parentheses only
// when the URL's host is Meshy's (meshy.ai, meshy.cn and their subdomains):
//
//	meshy-cli/<version> (<platform> <arch>; go<version>; agent <id>[/<surface>])[ <client>]
//
// The readers known to us take only the platform from the parentheses and
// the tool name from after them, so they read the same with the segment as
// without it (D-092). Any other host, a server on this machine included,
// since nothing says whose it is, gets UserAgent. The API transport never
// follows a redirect, so the host it names is the only one reached.
func APIUserAgent(getenv func(string) string, rawURL string) string {
	getenv = orEnv(getenv)
	token := ""
	if u, err := url.Parse(rawURL); err == nil && isMeshyHost(u.Hostname()) {
		token = agent.Detect(getenv).Token()
	}
	return userAgent(Version, runtime.GOOS, runtime.GOARCH, runtime.Version(), token, client(getenv))
}

func userAgent(version, goos, goarch, goVersion, agentToken, client string) string {
	inner := fmt.Sprintf("%s %s; %s", nodePlatform(goos), nodeArch(goarch), goVersion)
	if agentToken != "" {
		inner += "; agent " + agentToken
	}
	ua := fmt.Sprintf("meshy-cli/%s (%s)", version, inner)
	if client != "" {
		ua += " " + client
	}
	return ua
}

// client is the part after the parentheses: MESHY_CLI_CLIENT, else "dsh"
// inside DeepSeek Harness, kept to printable ASCII and maxClient characters.
func client(getenv func(string) string) string {
	raw := strings.TrimSpace(getenv("MESHY_CLI_CLIENT"))
	if raw == "" && getenv("DSH_SHELL") == "1" {
		raw = "dsh"
	}
	kept := strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e {
			return -1
		}
		return r
	}, raw)
	kept = strings.TrimSpace(kept)
	if len(kept) > maxClient {
		kept = kept[:maxClient]
	}
	return kept
}

func isMeshyHost(hostname string) bool {
	host := strings.TrimSuffix(strings.ToLower(hostname), ".")
	for _, domain := range []string{"meshy.ai", "meshy.cn"} {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return true
		}
	}
	return false
}

func orEnv(getenv func(string) string) func(string) string {
	if getenv == nil {
		return os.Getenv
	}
	return getenv
}

// nodePlatform maps GOOS to Node's process.platform; the names that agree are
// passed through.
func nodePlatform(goos string) string {
	if goos == "windows" {
		return "win32"
	}
	return goos
}

// nodeArch maps GOARCH to Node's process.arch; the names that agree (arm64,
// arm, s390x, riscv64, loong64, …) are passed through.
func nodeArch(goarch string) string {
	switch goarch {
	case "amd64":
		return "x64"
	case "386":
		return "ia32"
	case "ppc64le":
		return "ppc64"
	case "mipsle":
		return "mipsel"
	}
	return goarch
}
