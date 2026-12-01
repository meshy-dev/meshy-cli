package auth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// The device authorization grant (RFC 8628): the CLI asks for a user code,
// the user approves it in a browser, and the CLI polls the token endpoint
// until the approval arrives.

const (
	// defaultDeviceInterval and defaultDeviceLifetime apply when the server
	// names none.
	defaultDeviceInterval = 5 * time.Second
	defaultDeviceLifetime = 10 * time.Minute
	// maxDeviceInterval caps the poll interval slow_down raises.
	maxDeviceInterval = 60 * time.Second
	// maxPollFailures is how many polls in a row may fail (no answer, a
	// 5xx) before the login gives up.
	maxPollFailures = 3
	// deviceCodeGrant is the device grant's grant_type.
	deviceCodeGrant = "urn:ietf:params:oauth:grant-type:device_code"
)

// DevicePrompt is what the user needs to approve a login.
type DevicePrompt struct {
	UserCode        string
	VerificationURI string
	// VerificationURIComplete carries the user code; equal to
	// VerificationURI when the server sends none.
	VerificationURIComplete string
	ExpiresIn               time.Duration
}

// deviceGrant is a started device authorization.
type deviceGrant struct {
	DevicePrompt
	deviceCode string
	interval   time.Duration
}

// startDevice asks for a device code and its user code (RFC 8628 §3.1).
func (o *oauth) startDevice(ctx context.Context, ep *Endpoints, scope string) (*deviceGrant, error) {
	if ep.DeviceAuthorization == "" {
		return nil, unavailable(o.origin, "device login")
	}
	what := "starting the login at " + ep.DeviceAuthorization
	resp, err := o.post(ctx, ep.DeviceAuthorization, url.Values{"client_id": {ClientID}, "scope": {scope}}, what)
	if err != nil {
		return nil, err
	}
	if resp.status != http.StatusOK {
		e := statusError(what, resp)
		if code := oauthErrorOf(resp).Error; code == "invalid_client" || code == "unauthorized_client" {
			// The site does not let this CLI sign in by device code.
			e.Hint, e.Recovery = UseAPIKeyHint, &output.Recovery{Action: "use_api_key"}
		}
		return nil, e
	}
	var raw struct {
		DeviceCode              string          `json:"device_code"`
		UserCode                string          `json:"user_code"`
		VerificationURI         string          `json:"verification_uri"`
		VerificationURIComplete string          `json:"verification_uri_complete"`
		ExpiresIn               json.RawMessage `json:"expires_in"`
		Interval                json.RawMessage `json:"interval"`
	}
	if err := json.Unmarshal(resp.body, &raw); err != nil || raw.DeviceCode == "" || raw.UserCode == "" || raw.VerificationURI == "" {
		return nil, output.Errorf(output.CodeProtocol, "%s: the response has no device_code, user_code or verification_uri", what)
	}
	g := &deviceGrant{
		DevicePrompt: DevicePrompt{
			UserCode:                raw.UserCode,
			VerificationURI:         raw.VerificationURI,
			VerificationURIComplete: raw.VerificationURIComplete,
			ExpiresIn:               seconds(raw.ExpiresIn, defaultDeviceLifetime),
		},
		deviceCode: raw.DeviceCode,
		interval:   seconds(raw.Interval, defaultDeviceInterval),
	}
	if g.VerificationURIComplete == "" {
		g.VerificationURIComplete = g.VerificationURI
	}
	return g, nil
}

// seconds reads a positive number of seconds, or fallback.
func seconds(raw json.RawMessage, fallback time.Duration) time.Duration {
	var n float64
	if json.Unmarshal(raw, &n) != nil || n < 1 || n > 86400 {
		return fallback
	}
	return time.Duration(n * float64(time.Second))
}

// pollDevice polls the token endpoint for g until the user approves or
// denies it, it expires, or ctx ends (RFC 8628 §3.4, §3.5).
func (o *oauth) pollDevice(ctx context.Context, ep *Endpoints, g *deviceGrant, now func() time.Time, sleep func(context.Context, time.Duration) error) (*tokens, error) {
	deadline := now().Add(g.ExpiresIn)
	interval := g.interval
	failures := 0
	what := "waiting for the login at " + ep.Token
	expired := func() error {
		return &output.Error{Code: output.CodeTimedOut, Message: "The login was not approved in time: its code expired.",
			Hint: "Run: meshy auth login", Recovery: &output.Recovery{Action: "login"}, Details: map[string]any{"oauth_error": "expired_token"}}
	}
	for {
		if err := sleep(ctx, interval); err != nil {
			return nil, err
		}
		if !now().Before(deadline) {
			return nil, expired()
		}
		resp, err := o.post(ctx, ep.Token, url.Values{
			"grant_type":  {deviceCodeGrant},
			"device_code": {g.deviceCode},
			"client_id":   {ClientID},
		}, what)
		if err != nil {
			if e, ok := err.(*output.Error); ok && e.Code == output.CodeNetwork && failures+1 < maxPollFailures {
				failures++
				continue
			}
			return nil, err
		}
		if resp.status == http.StatusOK {
			return parseTokens(what, resp.body)
		}
		switch code := oauthErrorOf(resp).Error; {
		case code == "authorization_pending":
			failures = 0
		case code == "slow_down" || resp.status == http.StatusTooManyRequests:
			failures = 0
			interval = min(interval+5*time.Second, maxDeviceInterval)
			if d, ok := retryAfter(resp.header); ok && d > interval {
				interval = min(d, maxDeviceInterval)
			}
		case code == "expired_token":
			return nil, expired()
		case code == "access_denied":
			return nil, &output.Error{Code: output.CodeAuth, Message: "The login was denied in the browser.",
				Hint: "Run: meshy auth login", Recovery: &output.Recovery{Action: "login"}, Details: map[string]any{"oauth_error": code}}
		case resp.status >= 500 && failures+1 < maxPollFailures:
			failures++
		default:
			return nil, statusError(what, resp)
		}
	}
}

// retryAfter reads a Retry-After header in seconds.
func retryAfter(h http.Header) (time.Duration, bool) {
	n, err := strconv.Atoi(strings.TrimSpace(h.Get("Retry-After")))
	if err != nil || n < 0 {
		return 0, false
	}
	return time.Duration(n) * time.Second, true
}

// newLoginID is a random UUID (version 4) that names one login across its
// refreshes.
func newLoginID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return fmt.Sprintf("%s-%s-%s-%s-%s", h[0:8], h[8:12], h[12:16], h[16:20], h[20:])
}
