package credential

import (
	"errors"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

func TestEnv(t *testing.T) {
	cases := map[string]struct {
		value string
		ok    bool
	}{
		"a key":               {"msy_abc", true},
		"surrounding space":   {"  msy_abc\n", true},
		"unset":               {"", false},
		"blank":               {"   ", false},
		"example placeholder": {"YOUR_MESHY_API_KEY_HERE", false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			env := Env{Getenv: func(k string) string {
				if k == "MESHY_API_KEY" {
					return tc.value
				}
				return ""
			}}
			c, err := env.Resolve(t.Context(), Query{Profile: "work", BaseURL: "https://api.meshy.ai/openapi/v2"})
			if !tc.ok {
				e, isOut := errors.AsType[*output.Error](err)
				if !isOut || e.Code != output.CodeAuth || e.ExitCode() != 3 {
					t.Fatalf("got %+v, %v; want an auth error", c, err)
				}
				return
			}
			if err != nil || c != (Credential{Secret: "msy_abc", Kind: APIKey, Source: SourceEnv}) {
				t.Fatalf("got %+v, %v", c, err)
			}
		})
	}
}

// The vectors come from the 0.x releases' credentialFingerprint, so a
// record either version writes binds to the same credential.
func TestIdentityMatchesTheZeroXReleases(t *testing.T) {
	cases := map[string]struct {
		cred     Credential
		want     string
		verified bool
	}{
		"API key from the environment": {
			Credential{Secret: "msy_test_key", Kind: APIKey, Source: "env"},
			"a9d6ad9871540d9c6fcf7609320a243a11eef78fec57b8097c03aec2eb8f9b3a", true,
		},
		"OAuth login with a user id": {
			Credential{Secret: "msy_at_rotates", Kind: OAuth, Source: "file", Profile: "default", Subject: "user-1"},
			"cfbfd9be526a124f695874d78fd5ab8c61ae6c21ef0a585be1b35a3da021e2c0", true,
		},
		"OAuth login with only a login id": {
			Credential{Secret: "msy_at_rotates", Kind: OAuth, Source: "file", Profile: "default", LoginID: "login-7"},
			"455dfc2b3df5a830c37c85593977cf8e29b4cb4c157c7d46c572083e73416839", true,
		},
		"OAuth login without an identity": {
			Credential{Secret: "msy_at_rotates", Kind: OAuth, Source: "file", Profile: "default"},
			"a9cb1f118b9f96e76aebcf25de9a80681b805dc1330ca52cf31ec06cc4b59f5c", false,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, verified := tc.cred.Identity("https://api.meshy.ai")
			if got != tc.want || verified != tc.verified {
				t.Errorf("got %s %v, want %s %v", got, verified, tc.want, tc.verified)
			}
		})
	}
}

func TestIdentitySeparatesKeysAndOrigins(t *testing.T) {
	a, _ := Credential{Secret: "msy_a", Kind: APIKey, Source: SourceEnv}.Identity("https://api.meshy.ai")
	b, _ := Credential{Secret: "msy_b", Kind: APIKey, Source: SourceEnv}.Identity("https://api.meshy.ai")
	c, _ := Credential{Secret: "msy_a", Kind: APIKey, Source: SourceEnv}.Identity("https://api.meshy.cn")
	if a == b || a == c {
		t.Errorf("identities collide: %s %s %s", a, b, c)
	}
	// A refreshed token of the same login keeps its identity.
	d, _ := Credential{Secret: "msy_at_1", Kind: OAuth, Source: "file", Subject: "u"}.Identity("https://api.meshy.ai")
	e, _ := Credential{Secret: "msy_at_2", Kind: OAuth, Source: "file", Subject: "u"}.Identity("https://api.meshy.ai")
	if d != e {
		t.Errorf("a refreshed token changed identity")
	}
}

func TestOrigin(t *testing.T) {
	for in, want := range map[string]string{
		"https://api.meshy.ai/openapi/v2": "https://api.meshy.ai",
		"http://127.0.0.1:8080/x":         "http://127.0.0.1:8080",
	} {
		if got := Origin(in); got != want {
			t.Errorf("Origin(%q) = %q, want %q", in, got, want)
		}
	}
}
