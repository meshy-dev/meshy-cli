// Package oauthtest is a fake Meshy authorization server and v2 API for
// tests: its authorization server metadata, the device authorization grant,
// a token endpoint that rotates refresh tokens with a grace period and
// revokes a login whose rotated-out refresh token comes back after it, the
// revocation and userinfo endpoints, and GET /openapi/v2/balance, which
// answers 401 to any token that is not a live access token.
package oauthtest

import (
	"encoding/base64"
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

// Server is a fake authorization server and API on one origin. Change its
// settings with Set once it serves.
type Server struct {
	*httptest.Server
	cfg sync.RWMutex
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
	// Plan, when set, is sent by userinfo as the plan claim; a site that
	// does not report plans yet sends none.
	Plan string
	// OnRefresh, when set, runs after a refresh rotated the tokens and
	// before the answer is written; returning false drops the connection
	// without an answer, as a client killed mid-request never sees one.
	OnRefresh func() bool
	// RefreshStatus, when not zero, answers every refresh with this status
	// and a server_error body, without rotating anything.
	RefreshStatus int
	// RevokeStatus, when not zero, answers every revocation with it.
	RevokeStatus int
	// OnRevoke, when set, runs before a revocation is answered.
	OnRevoke func()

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

// Set changes the server's settings.
func (s *Server) Set(f func(*Server)) {
	s.cfg.Lock()
	defer s.cfg.Unlock()
	f(s)
}

// settings is a copy of the settings, read under their lock.
type settings struct {
	accessLifetime                     time.Duration
	noMetadata, noDevice, noRevocation bool
	userID, name, email, plan          string
	onRefresh                          func() bool
	refreshStatus, revokeStatus        int
	onRevoke                           func()
}

func (s *Server) settings() settings {
	s.cfg.RLock()
	defer s.cfg.RUnlock()
	return settings{s.AccessLifetime, s.NoMetadata, s.NoDevice, s.NoRevocation, s.UserID, s.Name, s.Email, s.Plan, s.OnRefresh, s.RefreshStatus, s.RevokeStatus, s.OnRevoke}
}

// BaseURL is the v2 API base of the server.
func (s *Server) BaseURL() string { return s.URL + "/openapi/v2" }

func (s *Server) now() time.Time {
	s.cfg.RLock()
	now := s.Now
	s.cfg.RUnlock()
	if now != nil {
		return now()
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
	l.AccessToken = s.Mint(fmt.Sprintf("at_%d", s.next))
	l.RefreshToken = fmt.Sprintf("rt_%d", s.next)
	l.ExpiresAt = s.now().Add(s.settings().accessLifetime)
}

// Mint is an access token shaped as the server's: a JWT whose iss is the
// server's origin and whose jti is name (Name reads it back). The signature
// is not one; nothing here checks it.
func (s *Server) Mint(name string) string { return MintFor(s.URL, name) }

// MintFor is an access token issued by iss, named name.
func MintFor(iss, name string) string {
	enc := base64.RawURLEncoding.EncodeToString
	claims, _ := json.Marshal(map[string]string{"iss": iss, "jti": name})
	return enc([]byte(`{"alg":"RS256","typ":"at+jwt"}`)) + "." + enc(claims) + ".sig"
}

// MintAt is an access token of iss, named name, issued at iat and expiring
// at exp, as the server's JWTs carry them.
func MintAt(iss, name string, iat, exp time.Time) string {
	enc := base64.RawURLEncoding.EncodeToString
	claims, _ := json.Marshal(map[string]any{"iss": iss, "jti": name, "iat": iat.Unix(), "exp": exp.Unix()})
	return enc([]byte(`{"alg":"RS256","typ":"at+jwt"}`)) + "." + enc(claims) + ".sig"
}

// Name is the jti of a token Mint made, or the token itself.
func Name(token string) string {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return token
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	var claims struct {
		Jti string `json:"jti"`
	}
	if err != nil || json.Unmarshal(b, &claims) != nil || claims.Jti == "" {
		return token
	}
	return claims.Jti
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
	set := s.settings()
	if set.noMetadata {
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
	if !set.noDevice {
		m["device_authorization_endpoint"] = s.URL + "/openapi/oauth/device_authorization"
	}
	if !set.noRevocation {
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
	if s.settings().noDevice {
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
	set := s.settings()
	body := map[string]any{
		"access_token": l.AccessToken, "token_type": "Bearer", "refresh_token": l.RefreshToken,
		"expires_in": int(set.accessLifetime.Seconds()), "scope": "openid",
	}
	if set.userID != "" {
		body["user_id"] = set.userID
	}
	writeJSON(w, http.StatusOK, body)
}

func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	if !formOf(w, r) {
		return
	}
	switch r.PostForm.Get("grant_type") {
	case "urn:ietf:params:oauth:grant-type:device_code":
		var answer string
		s.cfg.Lock()
		if len(s.DeviceAnswers) > 0 {
			answer, s.DeviceAnswers = s.DeviceAnswers[0], s.DeviceAnswers[1:]
		}
		s.cfg.Unlock()
		s.mu.Lock()
		s.DevicePolls++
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
	set := s.settings()
	s.mu.Lock()
	s.RefreshRequests++
	s.RefreshTokensSeen[rt]++
	if set.refreshStatus != 0 {
		s.mu.Unlock()
		oauthError(w, set.refreshStatus, "server_error")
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
	s.mu.Unlock()
	if hook := set.onRefresh; hook != nil && !hook() {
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
	set := s.settings()
	if set.noRevocation {
		http.NotFound(w, r)
		return
	}
	if !formOf(w, r) {
		return
	}
	if set.revokeStatus != 0 {
		oauthError(w, set.revokeStatus, "server_error")
		return
	}
	if set.onRevoke != nil {
		set.onRevoke()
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
	set := s.settings()
	claims := map[string]string{"sub": set.userID, "name": set.name, "email": set.email}
	if set.plan != "" {
		claims["plan"] = set.plan
	}
	writeJSON(w, http.StatusOK, claims)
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
