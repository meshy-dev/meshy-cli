package exec

import (
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/credential"
)

// The Creative Lab refusal of a login keeps to the run's site: a production
// one by its region, in MESHY_REGION next to MESHY_API_KEY and in the key's
// login; another API base by MESHY_BASE_URL_V2 staying set.
func TestCreativeLabKeyHintKeepsTheSite(t *testing.T) {
	login := credential.Credential{Kind: credential.OAuth, Source: "file", Profile: "work"}
	const lead = "The Creative Lab API takes an API key, not a sign-in. "
	for name, c := range map[string]struct {
		base, profile, want string
	}{
		"China, under --profile": {"https://api.meshy.cn/openapi/v2", "work", lead +
			"Either run the command again with MESHY_API_KEY=<msy_...> and MESHY_REGION=cn set, without --profile; or save the key under a profile of its own " +
			"(meshy auth login --with-key <msy_...> --profile <name> --region cn) and run the command with --profile <name> instead of --profile work."},
		"global, the active profile": {"https://api.meshy.ai/openapi/v2", "", lead +
			"Either run the command again with MESHY_API_KEY=<msy_...> and MESHY_REGION=global set; or save the key under a profile of its own " +
			"(meshy auth login --with-key <msy_...> --profile <name> --region global) and run the command with --profile <name>."},
		"another API base": {"https://api.staging.test/openapi/v2", "", lead +
			"With MESHY_BASE_URL_V2 still set to this API base, either run the command again with MESHY_API_KEY=<msy_...> set; or save the key under a profile of its own " +
			"(meshy auth login --with-key <msy_...> --profile <name>) and run the command with --profile <name>."},
	} {
		t.Run(name, func(t *testing.T) {
			if got := creativeLabKeyHint(login, c.base, c.profile); got != c.want {
				t.Errorf("hint\n got %q\nwant %q", got, c.want)
			}
		})
	}
}
