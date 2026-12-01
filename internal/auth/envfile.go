package auth

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// --api-key-file reads one variable, MESHY_API_KEY, from a dotenv-style file,
// with the grammar of the 0.x releases. The file is parsed, never executed:
// no variable expansion, no command substitution. Other keys are ignored and
// never change the process's configuration.
//
//	[export ]KEY=value   # value may be 'single' or "double" quoted
//	# comment            # blank lines and comments are skipped
//
// An unquoted value ends at the first whitespace followed by '#'. Quoted
// values keep their text verbatim. A MESHY_API_KEY holding ${...}, $(...),
// backticks or $NAME is refused rather than taken literally.

const envFileMaxBytes = 64 * 1024

const envFileKey = APIKeyEnv

// jsSpace is JavaScript's \s, which 0.x's parser uses: RE2's \s is ASCII
// only, so a no-break space or a byte-order mark around "=", before a "#"
// or inside a key would read differently without it.
const jsDot = `[^\n\r\x{2028}\x{2029}]`

const jsSpace = `[\t\n\v\f\r \x{00a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}]`

var (
	// The value is captured with jsDot, JavaScript's ".", which stops at a
	// line terminator: to 0.x a value holding U+2028 or U+2029 makes the
	// line no assignment, while around "=" and after "export" they are
	// white space like the others.
	envAssignment = regexp.MustCompile(`^(?:export` + jsSpace + `+)?([A-Za-z_][A-Za-z0-9_]*)` + jsSpace + `*=` + jsSpace + `*(` + jsDot + `*)$`)
	envLineBreak  = regexp.MustCompile(`\r?\n|\r`)
	envExpansion  = regexp.MustCompile("\\$\\{|\\$\\(|`|\\$[A-Za-z_]")
	envComment    = regexp.MustCompile(jsSpace + `#`)
	envAnySpace   = regexp.MustCompile(jsSpace)
)

// parseEnvFile returns the MESHY_API_KEY a file assigns, or "" when it
// assigns none.
func parseEnvFile(text, path string) (string, error) {
	invalid := func(line int, detail string) error {
		return output.Errorf(output.CodeUsage, "--api-key-file: %s: line %d %s", path, line, detail)
	}
	apiKey, seen := "", false
	for i, raw := range envLineBreak.Split(text, -1) {
		line := jsTrim(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		m := envAssignment.FindStringSubmatch(line)
		if m == nil {
			return "", invalid(i+1, "is not a KEY=value assignment")
		}
		key, rest := m[1], m[2]
		var value string
		if q := rest[:min(1, len(rest))]; q == `"` || q == "'" {
			end := strings.Index(rest[1:], q)
			if end < 0 {
				return "", invalid(i+1, "has an unterminated "+q+" quote")
			}
			value = rest[1 : end+1]
			if trailing := jsTrim(rest[end+2:]); trailing != "" && !strings.HasPrefix(trailing, "#") {
				return "", invalid(i+1, "has unexpected text after the closing quote")
			}
		} else {
			if loc := envComment.FindStringIndex(rest); loc != nil {
				rest = rest[:loc[0]]
			}
			value = jsTrim(rest)
		}
		if key != envFileKey {
			continue
		}
		if seen {
			return "", output.Errorf(output.CodeUsage, "--api-key-file: %s: %s is assigned more than once", path, envFileKey)
		}
		seen = true
		if envExpansion.MatchString(value) {
			return "", output.Errorf(output.CodeAuth, "%s: %s contains shell expansion syntax; env files are never evaluated, so write the literal key", path, envFileKey)
		}
		if envAnySpace.MatchString(value) {
			return "", output.Errorf(output.CodeAuth, "%s: %s contains whitespace; quote the value or remove the stray text", path, envFileKey)
		}
		apiKey = value
	}
	return apiKey, nil
}

// jsTrim trims what JavaScript's String.prototype.trim does, which 0.x
// applies to every line: the characters of jsSpace, so a file saved with a
// BOM (Windows PowerShell 5.1 writes one) reads the same.
func jsTrim(s string) string {
	return strings.TrimFunc(s, func(r rune) bool { return envAnySpace.MatchString(string(r)) })
}

// loadEnvFile reads, checks and parses an --api-key-file. Anything other
// than a readable, valid file is an error: naming a file is an instruction.
func loadEnvFile(path string) (apiKey string, err error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", output.Errorf(output.CodeUsage, "--api-key-file: %v", err)
	}
	info, err := os.Stat(abs)
	switch {
	case err != nil:
		return "", output.Errorf(output.CodeUsage, "--api-key-file: file not found: %s", path)
	case !info.Mode().IsRegular():
		return "", output.Errorf(output.CodeUsage, "--api-key-file: not a regular file: %s", path)
	case info.Size() > envFileMaxBytes:
		return "", output.Errorf(output.CodeUsage, "--api-key-file: %s is larger than %d bytes; env files hold keys, not data", path, envFileMaxBytes)
	}
	text, err := os.ReadFile(abs)
	if err != nil {
		return "", output.Errorf(output.CodeUsage, "--api-key-file: %s: %v", path, err)
	}
	return parseEnvFile(string(text), path)
}
