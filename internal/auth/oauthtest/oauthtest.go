// Package oauthtest is a fake Meshy authorization server and v2 API for
// tests: its authorization server metadata, the device authorization grant,
// a token endpoint that rotates refresh tokens with a grace period and
// revokes a login whose rotated-out refresh token comes back after it, the
// revocation and userinfo endpoints, and GET /openapi/v2/balance, which
// answers 401 to any token that is not a live access token.
package oauthtest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// Grace is how long a rotated-out refresh token may come back without
// revoking its login: a concurrent client, as the real server allows.
const Grace = 30 * time.Second

// Server is a fake authorization server and API on one origin.
type Server struct {
	*httptest.Server
	// Now is the server's clock; time.Now when nil.
	Now func() time.Time
	// AccessLifetime is the lifetime of an issued access token.
	AccessLifetime time.Duration

	// NoMetadata answers the metadata with 404; NoDevice and NoRevocation
	// leave those endpoints out of it.
	NoMetadata, NoDevice, NoRevocation bool
	// DeviceAnswers are the token endpoint's answers to the device code
	// polls before the approval, in order: "authorization_pending",
	// "slow_down", "access_denied", "expired_token".
	DeviceAnswers []string
	// UserID is sent in the token response, Name and Email by userinfo.
	UserID, Name, Email string
	// OnRefresh, when set, runs after a refresh rotated the tokens and
	// before the answer is written; returning false drops the connection
	// without an answer, as a client killed mid-request never sees one.
	OnRefresh func() bool
	// RefreshStatus, when not zero, answers every refresh with this status
	// and a server_error body, without rotating anything.
	RefreshStatus int
	// RevokeStatus, when not zero, answers every revocation with it.
	RevokeStatus int

	mu sync.Mutex
	// Scope is the scope of the last device authorization.
	Scope string
	// Counters.
	RefreshRequests, ReplayRevocations, DevicePolls, Revocations, APICalls int
	// RefreshTokensSeen counts how often each refresh token was sent.
	RefreshTokensSeen map[string]int
	logins            []*Login
	rotated           map[string]rotation
	next              int
}

// Login is one grant: its current tokens.
type Login struct {
	AccessToken, RefreshToken string
	ExpiresAt                 time.Time
	Revoked                   bool
	// old access tokens stay valid until they expire, as JWTs do.
	old map[string]time.Time
}

type rotation struct {
	login *Login
	at    time.Time
}

// New starts a server; t closes it.
func New(t *testing.T) *Server {
	s := &Server{AccessLifetime: 15 * time.Minute, rotated: map[string]rotation{}, RefreshTokensSeen: map[string]int{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", s.metadata)
	mux.HandleFunc("POST /openapi/oauth/device_authorization", s.device)
	mux.HandleFunc("POST /openapi/oauth/token", s.token)
	mux.HandleFunc("POST /openapi/oauth/revoke", s.revoke)
	mux.HandleFunc("GET /openapi/oauth/userinfo", s.userinfo)
	mux.HandleFunc("GET /openapi/v2/balance", s.balance)
	s.Server = httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

// BaseURL is the v2 API base of the server.
func (s *Server) BaseURL() string { return s.URL + "/openapi/v2" }

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Issue creates a login, as an approved device grant does, and returns it.
func (s *Server) Issue() *Login {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.issueLocked()
}

func (s *Server) issueLocked() *Login {
	l := &Login{old: map[string]time.Time{}}
	s.rotateLocked(l)
	s.logins = append(s.logins, l)
	return l
}

func (s *Server) rotateLocked(l *Login) {
	s.next++
	if l.AccessToken != "" {
		l.old[l.AccessToken] = l.ExpiresAt
	}
	l.AccessToken = fmt.Sprintf("at_%d", s.next)
	l.RefreshToken = fmt.Sprintf("rt_%d", s.next)
	l.ExpiresAt = s.now().Add(s.AccessLifetime)
}

// Logins are the logins issued so far.
func (s *Server) Logins() []Login {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Login, len(s.logins))
	for i, l := range s.logins {
		out[i] = *l
	}
	return out
}

// Counts reads the counters under the lock.
func (s *Server) Counts() (refreshes, replays, polls, revocations, apiCalls int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.RefreshRequests, s.ReplayRevocations, s.DevicePolls, s.Revocations, s.APICalls
}

// Seen is how many times a refresh token was sent.
func (s *Server) Seen(refreshToken string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.RefreshTokensSeen[refreshToken]
}

// LastScope is the scope of the last device authorization.
func (s *Server) LastScope() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Scope
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func oauthError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"error": code, "error_description": code})
}

func (s *Server) metadata(w http.ResponseWriter, _ *http.Request) {
	if s.NoMetadata {
		http.NotFound(w, nil)
		return
	}
	m := map[string]any{
		"issuer":                 s.URL,
		"authorization_endpoint": s.URL + "/oauth/authorize",
		"token_endpoint":         s.URL + "/openapi/oauth/token",
		"userinfo_endpoint":      s.URL + "/openapi/oauth/userinfo",
		"grant_types_supported":  []string{"refresh_token", "urn:ietf:params:oauth:grant-type:device_code"},
	}
	if !s.NoDevice {
		m["device_authorization_endpoint"] = s.URL + "/openapi/oauth/device_authorization"
	}
	if !s.NoRevocation {
		m["revocation_endpoint"] = s.URL + "/openapi/oauth/revoke"
	}
	writeJSON(w, http.StatusOK, m)
}

func formOf(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" || r.ParseForm() != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request")
		return false
	}
	if r.PostForm.Get("client_id") != "meshy-cli" {
		oauthError(w, http.StatusUnauthorized, "invalid_client")
		return false
	}
	return true
}

func (s *Server) device(w http.ResponseWriter, r *http.Request) {
	if s.NoDevice {
		http.NotFound(w, r)
		return
	}
	if !formOf(w, r) {
		return
	}
	s.mu.Lock()
	s.Scope = r.PostForm.Get("scope")
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"device_code":               "dc_1",
		"user_code":                 "ABCD-EFGH",
		"verification_uri":          s.URL + "/oauth/device",
		"verification_uri_complete": s.URL + "/oauth/device?user_code=ABCD-EFGH",
		"expires_in":                600,
		"interval":                  5,
	})
}

func (s *Server) tokens(w http.ResponseWriter, l *Login) {
	body := map[string]any{
		"access_token": l.AccessToken, "token_type": "Bearer", "refresh_token": l.RefreshToken,
		"expires_in": int(s.AccessLifetime.Seconds()), "scope": "openid",
	}
	if s.UserID != "" {
		body["user_id"] = s.UserID
	}
	writeJSON(w, http.StatusOK, body)
}

func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	if !formOf(w, r) {
		return
	}
	switch r.PostForm.Get("grant_type") {
	case "urn:ietf:params:oauth:grant-type:device_code":
		s.mu.Lock()
		s.DevicePolls++
		var answer string
		if len(s.DeviceAnswers) > 0 {
			answer, s.DeviceAnswers = s.DeviceAnswers[0], s.DeviceAnswers[1:]
		}
		var l *Login
		if answer == "" {
			l = s.issueLocked()
		}
		s.mu.Unlock()
		if answer != "" {
			oauthError(w, http.StatusBadRequest, answer)
			return
		}
		s.tokens(w, l)
	case "refresh_token":
		s.refresh(w, r)
	default:
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type")
	}
}

func (s *Server) refresh(w http.ResponseWriter, r *http.Request) {
	rt := r.PostForm.Get("refresh_token")
	s.mu.Lock()
	s.RefreshRequests++
	s.RefreshTokensSeen[rt]++
	if s.RefreshStatus != 0 {
		s.mu.Unlock()
		oauthError(w, s.RefreshStatus, "server_error")
		return
	}
	var current *Login
	for _, l := range s.logins {
		if l.RefreshToken == rt && !l.Revoked {
			current = l
		}
	}
	if current == nil {
		rot, found := s.rotated[rt]
		if found && !rot.login.Revoked && s.now().Sub(rot.at) > Grace {
			rot.login.Revoked = true
			s.ReplayRevocations++
		}
		s.mu.Unlock()
		oauthError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	s.rotated[rt] = rotation{login: current, at: s.now()}
	s.rotateLocked(current)
	snapshot := *current
	hook := s.OnRefresh
	s.mu.Unlock()
	if hook != nil && !hook() {
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
			}
		}
		return
	}
	s.tokens(w, &snapshot)
}

func (s *Server) revoke(w http.ResponseWriter, r *http.Request) {
	if s.NoRevocation {
		http.NotFound(w, r)
		return
	}
	if !formOf(w, r) {
		return
	}
	if s.RevokeStatus != 0 {
		oauthError(w, s.RevokeStatus, "server_error")
		return
	}
	token := r.PostForm.Get("token")
	s.mu.Lock()
	s.Revocations++
	for _, l := range s.logins {
		if l.RefreshToken == token || l.AccessToken == token {
			l.Revoked = true
		}
	}
	if rot, ok := s.rotated[token]; ok {
		rot.login.Revoked = true
	}
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{})
}

// live reports whether an Authorization header carries a live access
// token.
func (s *Server) live(r *http.Request) bool {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range s.logins {
		if l.Revoked {
			continue
		}
		if l.AccessToken == token && s.now().Before(l.ExpiresAt) {
			return true
		}
		if exp, ok := l.old[token]; ok && s.now().Before(exp) {
			return true
		}
	}
	return false
}

func (s *Server) userinfo(w http.ResponseWriter, r *http.Request) {
	if !s.live(r) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"sub": s.UserID, "name": s.Name, "email": s.Email})
}

func (s *Server) balance(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.APICalls++
	s.mu.Unlock()
	if !s.live(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"type": "authentication_error", "code": "invalid_token", "message": "invalid token"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"balance": 100})
}
