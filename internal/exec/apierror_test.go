package exec

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/credential"
)

// A credential limited to some permissions is refused with 403
// scope_not_granted: on v2 in the v2 body with required_scopes ([] when
// the API names none), on v1 as {"message", "code"} alone. Either is the
// scope_not_granted code, exit 15, and says what to do for the credential
// in use.
func TestScopeNotGranted(t *testing.T) {
	const (
		v2Body      = `{"type":"permission_denied","code":"scope_not_granted","message":"This credential lacks the permissions the request needs: task:task:read, asset:file:download","doc_url":null,"required_scopes":["task:task:read","asset:file:download"]}`
		v2NoneBody  = `{"type":"permission_denied","code":"scope_not_granted","message":"Credentials limited to some permissions are not accepted at the moment","doc_url":null,"required_scopes":[]}`
		v2OffBody   = `{"type":"permission_denied","code":"scope_not_granted","message":"Credentials limited to some permissions are not accepted at the moment","doc_url":null,"required_scopes":["task:task:read","asset:file:download"]}`
		v1Body      = `{"message":"This credential is limited to some permissions, which only API v2 (/openapi/v2) honors","code":"scope_not_granted"}`
		v2Message   = "POST /v2/remesh returned 403: This credential lacks the permissions the request needs: task:task:read, asset:file:download"
		v2Details   = `{"code":"scope_not_granted","doc_url":null,"required_scopes":["task:task:read","asset:file:download"],"type":"permission_denied"}`
		noneDetails = `{"code":"scope_not_granted","doc_url":null,"required_scopes":[],"type":"permission_denied"}`
		v1Details   = `{"code":"scope_not_granted","required_scopes":null}`
		// The last sentence of every hint.
		paused = " If the API's message says credentials limited to some permissions are not accepted at the moment, retry later or use a key with full access."
	)
	stored := credential.Credential{Secret: "eyJ.a.b", Kind: credential.OAuth, Source: "file", Profile: "default"}
	cases := []struct {
		name, body string
		cred       credential.Credential
		message    string
		details    string
		hint       string
	}{
		{"v2, key from MESHY_API_KEY", v2Body, credentialFromEnv(), v2Message, v2Details,
			"The credential is limited to some permissions, and this request needs task:task:read, asset:file:download. " +
				"Set MESHY_API_KEY to a key that has them; it takes precedence over a stored login."},
		{"v2, stored login", v2Body, stored, v2Message, v2Details,
			"The credential is limited to some permissions, and this request needs task:task:read, asset:file:download. " +
				"Sign in again with a key that has them: meshy auth login --with-key msy_... (or export MESHY_API_KEY)."},
		{"v2, stored profile other than default", v2Body, credential.Credential{Secret: "msy_l", Kind: credential.APIKey, Source: "file", Profile: "work"}, v2Message, v2Details,
			"The credential is limited to some permissions, and this request needs task:task:read, asset:file:download. " +
				"Sign in again with a key that has them: meshy auth login --with-key msy_... --profile work (or export MESHY_API_KEY)."},
		{"v2, --api-key-file", v2Body, credential.Credential{Secret: "msy_l", Kind: credential.APIKey, Source: "env-file"}, v2Message, v2Details,
			"The credential is limited to some permissions, and this request needs task:task:read, asset:file:download. " +
				"Set MESHY_API_KEY in the --api-key-file to a key that has them."},
		{"v2, host app's credential", v2Body, credential.Credential{Secret: "msy_l", Kind: credential.APIKey, Source: "host"}, v2Message, v2Details,
			"The credential is limited to some permissions, and this request needs task:task:read, asset:file:download. " +
				"The key comes from DSH_MESHY_CREDENTIAL, which the app running meshy sets: give that app a key that has them."},
		{"v2 while limited credentials are not accepted", v2OffBody, credentialFromEnv(),
			"POST /v2/remesh returned 403: Credentials limited to some permissions are not accepted at the moment", v2Details,
			"The credential is limited to some permissions, and this request needs task:task:read, asset:file:download. " +
				"Set MESHY_API_KEY to a key that has them; it takes precedence over a stored login."},
		{"v2 naming no permission", v2NoneBody, stored,
			"POST /v2/remesh returned 403: Credentials limited to some permissions are not accepted at the moment", noneDetails,
			"The credential is limited to some permissions, and the API does not accept it for this request. " +
				"Sign in again with a key with full access: meshy auth login --with-key msy_... (or export MESHY_API_KEY)."},
		{"v1, stored login", v1Body, stored,
			"POST /v2/remesh returned 403: This credential is limited to some permissions, which only API v2 (/openapi/v2) honors", v1Details,
			"The credential is limited to some permissions, and the API does not accept it for this request. " +
				"Sign in again with a key with full access: meshy auth login --with-key msy_... (or export MESHY_API_KEY)."},
		{"v1, key from MESHY_API_KEY", v1Body, credentialFromEnv(),
			"POST /v2/remesh returned 403: This credential is limited to some permissions, which only API v2 (/openapi/v2) honors", v1Details,
			"The credential is limited to some permissions, and the API does not accept it for this request. " +
				"Set MESHY_API_KEY to a key with full access; it takes precedence over a stored login."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := ResponseError(Call{Method: "POST", Path: "/v2/remesh"}, &Response{Status: 403, Header: http.Header{}, Body: []byte(tc.body)}, tc.cred, SpecRoute)
			if e.Code != "scope_not_granted" || e.ExitCode() != 15 || e.HTTPStatus != 403 || e.Retryable {
				t.Errorf("code %q exit %d status %d retryable %v, want scope_not_granted, 15, 403, false", e.Code, e.ExitCode(), e.HTTPStatus, e.Retryable)
			}
			if e.Message != tc.message {
				t.Errorf("message %q\nwant    %q", e.Message, tc.message)
			}
			if d, _ := json.Marshal(e.Details); string(d) != tc.details {
				t.Errorf("details %s\nwant    %s", d, tc.details)
			}
			if e.Recovery == nil || e.Recovery.Action != "login" || e.Recovery.Command != "" {
				t.Errorf("recovery %+v, want login without a command", e.Recovery)
			}
			if e.Hint != tc.hint+paused {
				t.Errorf("hint %q\nwant %q", e.Hint, tc.hint+paused)
			}
		})
	}
}

// Other 403s keep the 0.x classification: server, exit 1, no hint.
func TestOther403sAreUnchanged(t *testing.T) {
	for _, body := range []string{
		`{"type":"permission_denied","code":"ip_not_authorized","message":"ip","doc_url":null}`,
		`{"message":"This feature requires a higher plan"}`,
		`{"message":"Forbidden","code":"forbidden"}`,
	} {
		e := ResponseError(Call{Method: "GET", Path: "/v2/tasks/x"}, &Response{Status: 403, Header: http.Header{}, Body: []byte(body)}, credentialFromEnv(), SpecRoute)
		if e.Code != "server" || e.ExitCode() != 1 || e.Hint != "" || e.Recovery != nil {
			t.Errorf("%s: code %q exit %d hint %q recovery %+v, want server, 1, none", body, e.Code, e.ExitCode(), e.Hint, e.Recovery)
		}
	}
}
