package auth

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

const (
	envKey    = "msy_from_env_00000000000"
	fileKey   = "msy_from_env_file_000000"
	hostKey   = "msy_from_host_0000000000"
	hostToken = "eyJhbGciOiJub25lIn0.eyJzdWIiOiJob3N0In0.c2ln"
	storedKey = "msy_stored_default_00000"
	workToken = "eyJhbGciOiJub25lIn0.eyJzdWIiOiJ3b3JrIn0.c2ln"
)

// seed stores an API key profile "default" (active) and an OAuth profile
// "work" in the production file.
func seed(t *testing.T, getenv func(string) string) {
	t.Helper()
	s := testStore(t, getenv, "")
	if _, err := s.SaveProfile(t.Context(), "work", Profile{Kind: KindOAuth, AccessToken: workToken, RefreshToken: "msy_rt", ExpiresAt: 42, UserID: "user_1", LoginID: "login_1", Region: "cn"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveProfile(t.Context(), "default", Profile{Kind: KindAPIKey, APIKey: storedKey}); err != nil {
		t.Fatal(err)
	}
}

func envFileWith(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "keys.env")
	writeFile(t, path, content)
	return path
}

func TestResolveOrder(t *testing.T) {
	keyFile := envFileWith(t, "MESHY_API_KEY="+fileKey+"\n")
	cases := map[string]struct {
		env        []string
		profile    string
		apiKeyFile string
		want       Credential
	}{
		"the variable beats everything": {
			env: []string{APIKeyEnv, envKey, HostCredentialEnv, hostKey}, apiKeyFile: keyFile,
			want: Credential{Token: envKey, Kind: KindAPIKey, Source: SourceEnv},
		},
		"an empty variable is unset": {
			env: []string{APIKeyEnv, "  ", HostCredentialEnv, hostKey}, apiKeyFile: keyFile,
			want: Credential{Token: fileKey, Kind: KindAPIKey, Source: SourceEnvFile},
		},
		"the placeholder is unset": {
			env:  []string{APIKeyEnv, "YOUR_MESHY_API_KEY_HERE", HostCredentialEnv, hostKey, HostSubjectEnv, "user_host"},
			want: Credential{Token: hostKey, Kind: KindAPIKey, Source: SourceHost, Subject: "user_host"},
		},
		"a host access token is OAuth with its subject": {
			env:  []string{HostCredentialEnv, hostToken, HostSubjectEnv, "user_host"},
			want: Credential{Token: hostToken, Kind: KindOAuth, Source: SourceHost, Subject: "user_host"},
		},
		"the active profile": {
			want: Credential{Token: storedKey, Kind: KindAPIKey, Source: SourceFile, Profile: "default"},
		},
		"--profile picks a stored profile": {
			profile: "work",
			want:    Credential{Token: workToken, Kind: KindOAuth, Source: SourceFile, Profile: "work", ExpiresAt: 42, Subject: "user_1", LoginID: "login_1"},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			getenv, _ := testEnv(t, c.env...)
			seed(t, getenv)
			r := NewResolver(getenv, c.profile, c.apiKeyFile)
			got, err := r.Resolve(t.Context(), "")
			if err != nil {
				t.Fatal(err)
			}
			if *got != c.want {
				t.Errorf("Resolve =\n %+v\nwant\n %+v", *got, c.want)
			}
		})
	}
}

func TestResolveFailures(t *testing.T) {
	cases := map[string]struct {
		env        []string
		seed       bool
		profile    string
		apiKeyFile string
		// corruptFile writes an unparseable credentials file; foreignKey
		// replaces the master key the profiles were sealed under.
		corruptFile, foreignKey bool
		code                    output.Code
		message                 string
	}{
		"nothing anywhere":                     {code: output.CodeAuth, message: "No credentials found"},
		"an unknown --profile":                 {seed: true, profile: "nope", code: output.CodeAuth, message: "No stored profile named 'nope'"},
		"an --api-key-file without the key":    {apiKeyFile: "OTHER=1\n", code: output.CodeAuth, message: "does not define a usable MESHY_API_KEY"},
		"a broken file even when env wins":     {env: []string{APIKeyEnv, envKey}, apiKeyFile: "not an assignment\n", code: output.CodeUsage, message: "line 1"},
		"a missing --api-key-file":             {apiKeyFile: "-", code: output.CodeUsage, message: "file not found"},
		"--profile under MESHY_API_KEY":        {env: []string{APIKeyEnv, envKey}, seed: true, profile: "work", code: output.CodeUsage, message: "MESHY_API_KEY is set"},
		"--profile under --api-key-file":       {apiKeyFile: "MESHY_API_KEY=" + fileKey + "\n", seed: true, profile: "work", code: output.CodeUsage, message: "--api-key-file is given"},
		"--profile under a host credential":    {env: []string{HostCredentialEnv, hostKey}, seed: true, profile: "work", code: output.CodeUsage, message: "DSH_MESHY_CREDENTIAL is set"},
		"a corrupt credentials file":           {corruptFile: true, code: output.CodeLocalIO, message: "Invalid credentials file"},
		"a stored key this machine can't open": {seed: true, foreignKey: true, code: output.CodeAuth, message: "cannot be read"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			getenv, dir := testEnv(t, c.env...)
			if c.seed {
				seed(t, getenv)
			}
			if c.corruptFile {
				writeFile(t, filepath.Join(dir, "credentials.v2.json"), "{")
			}
			if c.foreignKey {
				writeFile(t, fileKeyPath(dir), "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
			}
			apiKeyFile := c.apiKeyFile
			switch apiKeyFile {
			case "":
			case "-":
				apiKeyFile = filepath.Join(t.TempDir(), "missing.env")
			default:
				apiKeyFile = envFileWith(t, apiKeyFile)
			}
			_, err := NewResolver(getenv, c.profile, apiKeyFile).Resolve(t.Context(), "")
			e, ok := errors.AsType[*output.Error](err)
			if !ok || e.Code != c.code || !strings.Contains(e.Message, c.message) {
				t.Fatalf("Resolve error = %v (%T); want code %s containing %q", err, err, c.code, c.message)
			}
		})
	}
}

// An API key from the environment needs no home directory: the
// credentials file is not looked for.
func TestResolveEnvKeyWithoutAHome(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "")
	t.Setenv("home", "")
	getenv := mapEnv(map[string]string{APIKeyEnv: envKey, "MESHY_KEYRING": "file"})
	got, err := NewResolver(getenv, "", "").Resolve(t.Context(), "")
	if err != nil || got.Token != envKey || got.Source != SourceEnv {
		t.Fatalf("Resolve = %+v, %v; want the variable's key", got, err)
	}
}

// A non-production base reads the dev file, never the production login.
func TestResolveKeepsProductionAndDevApart(t *testing.T) {
	getenv, _ := testEnv(t)
	seed(t, getenv)
	_, err := NewResolver(getenv, "", "").Resolve(t.Context(), "https://api-staging.example.com/openapi/v2")
	if e, ok := errors.AsType[*output.Error](err); !ok || e.Code != output.CodeAuth {
		t.Fatalf("Resolve against staging = %v; want no credentials", err)
	}
}

func TestBaseURL(t *testing.T) {
	cases := map[string]struct {
		env     []string
		profile string
		want    string
		code    output.Code
	}{
		"global by default":              {want: "https://api.meshy.ai/openapi/v2"},
		"the region of --profile":        {profile: "work", want: "https://api.meshy.cn/openapi/v2"},
		"MESHY_REGION beats the store":   {env: []string{RegionEnv, "global"}, profile: "work", want: "https://api.meshy.ai/openapi/v2"},
		"MESHY_REGION=cn":                {env: []string{RegionEnv, "cn"}, want: "https://api.meshy.cn/openapi/v2"},
		"a host credential's region":     {env: []string{HostCredentialEnv, hostKey, HostRegionEnv, "cn"}, want: "https://api.meshy.cn/openapi/v2"},
		"a host region alone is ignored": {env: []string{HostRegionEnv, "cn"}, want: "https://api.meshy.ai/openapi/v2"},
		"MESHY_BASE_URL_V2 wins":         {env: []string{BaseURLEnv, "https://api-staging.example.com/openapi/v2//", RegionEnv, "cn"}, want: "https://api-staging.example.com/openapi/v2"},
		"an invalid MESHY_REGION":        {env: []string{RegionEnv, "eu"}, code: output.CodeUsage},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			getenv, _ := testEnv(t, c.env...)
			seed(t, getenv)
			got, err := NewResolver(getenv, c.profile, "").BaseURL()
			if c.code != "" {
				if e, ok := errors.AsType[*output.Error](err); !ok || e.Code != c.code {
					t.Fatalf("BaseURL = %q, %v; want code %s", got, err, c.code)
				}
				return
			}
			if err != nil || got != c.want {
				t.Errorf("BaseURL = %q, %v; want %q", got, err, c.want)
			}
		})
	}
}

func TestParseEnvFile(t *testing.T) {
	ok := map[string]string{
		"plain":                   "MESHY_API_KEY=msy_a\n",
		"export and spaces":       "  export MESHY_API_KEY = msy_a  \n",
		"double quotes":           `MESHY_API_KEY="msy_a" # note`,
		"single quotes":           "MESHY_API_KEY='msy_a'",
		"comment after the value": "MESHY_API_KEY=msy_a # note",
		"CRLF and other keys":     "# keys\r\nOTHER=$HOME\r\nMESHY_API_KEY=msy_a\r\n",
		"a byte-order mark":       "\uFEFFMESHY_API_KEY=msy_a\r\n",
	}
	for name, text := range ok {
		t.Run(name, func(t *testing.T) {
			got, err := parseEnvFile(text, "keys.env")
			if err != nil || got != "msy_a" {
				t.Errorf("parseEnvFile = %q, %v; want msy_a", got, err)
			}
		})
	}
	if got, err := parseEnvFile("OTHER=1\n", "keys.env"); got != "" || err != nil {
		t.Errorf("no MESHY_API_KEY: %q, %v; want empty, no error", got, err)
	}
	bad := map[string]output.Code{
		"not an assignment":                output.CodeUsage,
		"MESHY_API_KEY=\"msy":              output.CodeUsage,
		"MESHY_API_KEY='a' b":              output.CodeUsage,
		"MESHY_API_KEY=a\nMESHY_API_KEY=b": output.CodeUsage,
		"MESHY_API_KEY=${KEY}":             output.CodeAuth,
		"MESHY_API_KEY=$(cat k)":           output.CodeAuth,
		"MESHY_API_KEY=`cat k`":            output.CodeAuth,
		"MESHY_API_KEY=$KEY":               output.CodeAuth,
		`MESHY_API_KEY="msy a"`:            output.CodeAuth,
	}
	for text, code := range bad {
		t.Run(text, func(t *testing.T) {
			_, err := parseEnvFile(text, "keys.env")
			if e, ok := errors.AsType[*output.Error](err); !ok || e.Code != code {
				t.Errorf("parseEnvFile(%q) = %v; want code %s", text, err, code)
			}
		})
	}
}

// envFileUnicodeCases are non-ASCII white space where 0.8.8's parser
// (JavaScript's \s and trim) puts it; the outcomes are what 0.8.8 itself
// returns (TestInterop088EnvFileParser checks them against it).
var envFileUnicodeCases = []struct {
	text string
	key  string      // the key read, when code is empty
	code output.Code // the error code otherwise
}{
	{"MESHY_API_KEY\u00a0=\u00a0msy_a", "msy_a", ""},
	{"MESHY_API_KEY=msy_a\u00a0# note", "msy_a", ""},
	{"export\u00a0MESHY_API_KEY=msy_a", "msy_a", ""},
	{"MESHY_API_KEY='msy_a'\u00a0# c", "msy_a", ""},
	{"\ufeffMESHY_API_KEY=msy_a", "msy_a", ""},
	{"MESHY_API_KEY=msy_a\u3000", "msy_a", ""},
	{"MESHY_API_KEY=\u2028msy_a", "msy_a", ""},
	{"MESHY_API_KEY=msy_a\u0085", "msy_a\u0085", ""}, // U+0085 is not white space to JavaScript
	{"MESHY_API_KEY=msy\u00a0a", "", output.CodeAuth},
	{"MESHY_API_KEY=msy\ufeffa", "", output.CodeAuth},
	{"MESHY_API_KEY='msy_a'\u00a0x", "", output.CodeUsage},
	{"MESHY_API_KEY=msy_a\u2029", "msy_a", ""}, // trimmed before the line is matched
	{"MESHY_API_KEY=msy\u2028a", "", output.CodeUsage},
	{"MESHY_API_KEY=msy\u2029a", "", output.CodeUsage},
	{"MESHY_API_KEY='msy_a'\ufeff# note", "msy_a", ""}, // trimmed after the closing quote
	{"MESHY_API_KEY='msy\u2028a'", "", output.CodeUsage},
	{"OTHER=x\u2028y", "", output.CodeUsage},
	{"MESHY_API_KEY=msy_a # c\u2028d", "", output.CodeUsage},
}

func TestParseEnvFileUnicodeWhiteSpace(t *testing.T) {
	for _, c := range envFileUnicodeCases {
		t.Run(fmt.Sprintf("%q", c.text), func(t *testing.T) {
			got, err := parseEnvFile(c.text, "keys.env")
			if c.code == "" {
				if err != nil || got != c.key {
					t.Errorf("parseEnvFile = %q, %v; want %q", got, err, c.key)
				}
				return
			}
			if e, ok := errors.AsType[*output.Error](err); !ok || e.Code != c.code {
				t.Errorf("parseEnvFile = %q, %v; want code %s", got, err, c.code)
			}
		})
	}
}

func TestLoadEnvFileRefusesWhatIsNotASmallFile(t *testing.T) {
	big := envFileWith(t, "MESHY_API_KEY=msy_a\n"+strings.Repeat("#", envFileMaxBytes))
	for name, path := range map[string]string{"a directory": t.TempDir(), "too large": big} {
		t.Run(name, func(t *testing.T) {
			_, err := loadEnvFile(path)
			if e, ok := errors.AsType[*output.Error](err); !ok || e.Code != output.CodeUsage {
				t.Errorf("loadEnvFile = %v; want a usage error", err)
			}
		})
	}
}
