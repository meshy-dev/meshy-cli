package exec

import (
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/credential"
)

// The Creative Lab refusal of a login keeps to the run's site: a production
// one by its region, in MESHY_REGION next to MESHY_API_KEY; another API base
// by MESHY_BASE_URL_V2 staying set. --profile, refused next to
// MESHY_API_KEY, is left out.
func TestCreativeLabKeyHintKeepsTheSite(t *testing.T) {
	login := credential.Credential{Kind: credential.OAuth, Source: "file", Profile: "work"}
	const lead = "The Creative Lab API takes an API key, not a sign-in: run the command again with MESHY_API_KEY=<msy_...> "
	for name, c := range map[string]struct {
		base, profile, want string
	}{
		"China, under --profile":     {"https://api.meshy.cn/openapi/v2", "work", lead + "and MESHY_REGION=cn set, without --profile."},
		"global, the active profile": {"https://api.meshy.ai/openapi/v2", "", lead + "and MESHY_REGION=global set."},
		"another API base":           {"https://api.staging.test/openapi/v2", "", lead + "set, keeping MESHY_BASE_URL_V2 set to this API base."},
	} {
		t.Run(name, func(t *testing.T) {
			if got := creativeLabKeyHint(login, c.base, c.profile); got != c.want {
				t.Errorf("hint\n got %q\nwant %q", got, c.want)
			}
		})
	}
}
