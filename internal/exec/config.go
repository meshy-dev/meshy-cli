package exec

import (
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// Environment variables, named as in the 0.x releases. The CLI calls only
// the v2 API, so MESHY_BASE_URL_V1 is not read.
const (
	// BaseURLEnv overrides the v2 API base, such as
	// https://api.meshy.ai/openapi/v2.
	BaseURLEnv = "MESHY_BASE_URL_V2"
	// RegionEnv picks the site when BaseURLEnv is unset: global or cn.
	RegionEnv = "MESHY_REGION"
	// ConnectTimeoutEnv and ReadTimeoutEnv are in milliseconds. The read
	// timeout bounds a whole request, the response body included.
	ConnectTimeoutEnv = "MESHY_CONNECT_TIMEOUT_MS"
	ReadTimeoutEnv    = "MESHY_READ_TIMEOUT_MS"
)

// regionAPIs are the API hosts of Meshy's two sites, which share accounts.
var regionAPIs = map[string]string{
	"global": "https://api.meshy.ai",
	"cn":     "https://api.meshy.cn",
}

const (
	defaultConnectTimeout = 10 * time.Second
	defaultReadTimeout    = 120 * time.Second
)

// BaseURL is the v2 API base without a trailing slash: MESHY_BASE_URL_V2
// when set, else the site MESHY_REGION names, else the global site.
func BaseURL(getenv func(string) string) (string, error) {
	if raw := strings.TrimSpace(getenv(BaseURLEnv)); raw != "" {
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return "", output.Errorf(output.CodeUsage, "%s must be an http(s) URL such as https://api.meshy.ai/openapi/v2, got %q", BaseURLEnv, raw)
		}
		return strings.TrimRight(raw, "/"), nil
	}
	region := strings.TrimSpace(getenv(RegionEnv))
	if region == "" {
		region = "global"
	}
	api, ok := regionAPIs[region]
	if !ok {
		return "", output.Errorf(output.CodeUsage, "%s must be global or cn, got %q", RegionEnv, region)
	}
	return api + "/openapi/v2", nil
}

// timeouts reads the connect and read timeouts; an unset, invalid or
// non-positive value is the default.
func timeouts(getenv func(string) string) (connect, read time.Duration) {
	return millis(getenv(ConnectTimeoutEnv), defaultConnectTimeout), millis(getenv(ReadTimeoutEnv), defaultReadTimeout)
}

func millis(raw string, fallback time.Duration) time.Duration {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n <= 0 {
		return fallback
	}
	return time.Duration(n) * time.Millisecond
}
