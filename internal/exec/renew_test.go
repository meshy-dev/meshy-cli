package exec

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/catalog"
	"github.com/meshy-dev/meshy-cli/internal/credential"
	"github.com/meshy-dev/meshy-cli/internal/operations"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

// storedLogin is a stored OAuth login other processes may have refreshed:
// each Renew offers the next token of next, while there is one.
type storedLogin struct {
	kind credential.Kind
	next []string

	mu     sync.Mutex
	renews int
}

func (s *storedLogin) Resolve(context.Context, credential.Query) (credential.Credential, error) {
	return credential.Credential{Secret: "at_1", Kind: s.kind, Source: "file", Profile: "default", LoginID: "login-1"}, nil
}

func (s *storedLogin) Renew(_ context.Context, rejected credential.Credential) (credential.Credential, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.renews++
	if s.renews > len(s.next) {
		return credential.Credential{}, false
	}
	next := rejected
	next.Secret = s.next[s.renews-1]
	return next, true
}

// acceptOnly answers 401 to any token but the one it accepts.
func acceptOnly(token string, ok func(w http.ResponseWriter)) func(w http.ResponseWriter, r *http.Request, n int) {
	return func(w http.ResponseWriter, r *http.Request, n int) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, `{"type":"authentication_error","code":"invalid_token","message":"invalid token"}`)
			return
		}
		ok(w)
	}
}

func bearers(f *fake) []string {
	var out []string
	for _, r := range f.requests() {
		out = append(out, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	}
	return out
}

func TestA401IsSentAgainOnceWithARefreshedLogin(t *testing.T) {
	cases := map[string]struct {
		kind     credential.Kind
		next     []string
		accepted string
		want     []string
		wantCode output.Code
	}{
		"another process refreshed the login": {credential.OAuth, []string{"at_2"}, "at_2", []string{"at_1", "at_2"}, ""},
		"no other token is stored":            {credential.OAuth, nil, "at_2", []string{"at_1"}, output.CodeAuth},
		// Sent again once, however many newer tokens there would be.
		"the stored token is rejected as well": {credential.OAuth, []string{"at_2", "at_3"}, "at_9", []string{"at_1", "at_2"}, output.CodeAuth},
		"an API key is never swapped":          {credential.APIKey, []string{"at_2"}, "at_2", []string{"at_1"}, output.CodeAuth},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFake(t, acceptOnly(c.accepted, func(w http.ResponseWriter) { io.WriteString(w, `{"balance":1}`) }))
			x, _ := f.executor(t, nil)
			x.Credentials = &storedLogin{kind: c.kind, next: c.next}
			_, _, err := x.Run(t.Context(), command(t, "balance", "get"), catalog.Request{}, Options{})
			if got := bearers(f); strings.Join(got, ",") != strings.Join(c.want, ",") {
				t.Errorf("sent with %v, want %v", got, c.want)
			}
			if c.wantCode == "" && err != nil {
				t.Errorf("err %v", err)
			}
			if c.wantCode != "" && asError(t, err).Code != c.wantCode {
				t.Errorf("err %v, want %s", err, c.wantCode)
			}
		})
	}
}

// Once a 401 swapped the login's token, the run's later requests carry the
// new one from the start.
func TestLaterRequestsUseTheRenewedToken(t *testing.T) {
	f := newFake(t, acceptOnly("at_2", func(w http.ResponseWriter) { io.WriteString(w, `{"balance":1}`) }))
	x, _ := f.executor(t, nil)
	login := &storedLogin{kind: credential.OAuth, next: []string{"at_2"}}
	x.Credentials = login
	for range 2 {
		if _, _, err := x.Run(t.Context(), command(t, "balance", "get"), catalog.Request{}, Options{}); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Join(bearers(f), ","); got != "at_1,at_2,at_2" || login.renews != 1 {
		t.Errorf("sent with %s after %d renewals; want at_1,at_2,at_2 after 1", got, login.renews)
	}
}

// A 401 is answered before anything is created, so a create is sent again
// once with the refreshed login and its journal record says accepted.
func TestCreateAfterA401IsSentAgainOnce(t *testing.T) {
	f := newFake(t, acceptOnly("at_2", func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, rigTask)
	}))
	x, _ := f.executor(t, nil)
	x.Credentials = &storedLogin{kind: credential.OAuth, next: []string{"at_2"}}
	res, _, err := x.Run(t.Context(), command(t, "rigging", "create"), rigRequest("https://example.com/a.glb"), Options{OperationID: "op-1"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(bearers(f), ","); got != "at_1,at_2" {
		t.Errorf("sent with %s, want at_1,at_2", got)
	}
	recs := journal(t, x)
	if res.(CreateResult).Submission.State != operations.Accepted || len(recs) != 1 || recs[0].State != operations.Accepted {
		t.Errorf("result %+v, journal %+v", res, recs)
	}
}

func TestStreamOpenAfterA401(t *testing.T) {
	f := newFake(t, acceptOnly("at_2", func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "event: message\ndata: {}\n\n")
	}))
	x, _ := f.executor(t, nil)
	login := &storedLogin{kind: credential.OAuth, next: []string{"at_2"}}
	x.Credentials = login
	cred, _ := login.Resolve(t.Context(), credential.Query{})
	resp, err := x.Open(t.Context(), cred, Call{Method: http.MethodGet, Path: "/v2/tasks/t-1/stream"})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := strings.Join(bearers(f), ","); got != "at_1,at_2" || resp.StatusCode != http.StatusOK {
		t.Errorf("sent with %s, status %d; want at_1,at_2 and 200", got, resp.StatusCode)
	}
}

// refreshCounter resolves a credential, counting how often it was resolved
// for sending (Resolve, which may refresh) and only looked at (Peek).
type refreshCounter struct {
	mu              sync.Mutex
	resolves, peeks int
}

func (r *refreshCounter) Resolve(context.Context, credential.Query) (credential.Credential, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.resolves++
	return credential.Credential{Secret: "at_1", Kind: credential.OAuth, Source: "file", Profile: "default", LoginID: "login-1"}, nil
}

func (r *refreshCounter) Peek(context.Context, credential.Query) (credential.Credential, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.peeks++
	return credential.Credential{Secret: "at_1", Kind: credential.OAuth, Source: "file", Profile: "default", LoginID: "login-1"}, nil
}

// An --operation-id the journal already holds is answered from its record
// without resolving a credential for sending: no token refresh either.
func TestReplayResolvesNothingToSend(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, rigTask)
	})
	x, _ := f.executor(t, nil)
	creds := &refreshCounter{}
	x.Credentials = creds
	for range 2 {
		if _, _, err := x.Run(t.Context(), command(t, "rigging", "create"), rigRequest("https://example.com/a.glb"), Options{OperationID: "op-1"}); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.requests()) != 1 || creds.resolves != 1 {
		t.Errorf("%d requests, %d resolutions for sending; want 1 and 1 (the replay resolves none)", len(f.requests()), creds.resolves)
	}
}

// The journal decides an --operation-id before any credential is resolved
// for sending: one whose record file another operation id already holds is
// refused from the journal, with no token refresh either.
func TestJournalConflictResolvesNothingToSend(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, rigTask)
	})
	x, _ := f.executor(t, nil)
	creds := &refreshCounter{}
	x.Credentials = creds
	if _, _, err := x.Run(t.Context(), command(t, "rigging", "create"), rigRequest("https://example.com/a.glb"), Options{OperationID: "job"}); err != nil {
		t.Fatal(err)
	}
	// "job." is stored in the same journal file as "job".
	_, _, err := x.Run(t.Context(), command(t, "rigging", "create"), rigRequest("https://example.com/a.glb"), Options{OperationID: "job."})
	if e := asError(t, err); e.Code != output.CodeOperationConflict || len(f.requests()) != 1 || creds.resolves != 1 {
		t.Errorf("error %v, %d requests, %d resolutions for sending; want operation_conflict, 1 and 1", err, len(f.requests()), creds.resolves)
	}
}

// storedLoginOnce is a stored OAuth login whose refresh fails the first
// time (failFirst) and whose refreshed credential names the account
// (backfill: the stored one carried only the login id).
type storedLoginOnce struct {
	mu                  sync.Mutex
	failFirst, backfill bool
	resolves            int
}

func (s *storedLoginOnce) Peek(context.Context, credential.Query) (credential.Credential, error) {
	return credential.Credential{Secret: "at_1", Kind: credential.OAuth, Source: "file", Profile: "default", LoginID: "login-1"}, nil
}

func (s *storedLoginOnce) Resolve(context.Context, credential.Query) (credential.Credential, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resolves++
	if s.failFirst && s.resolves == 1 {
		return credential.Credential{}, &output.Error{Code: output.CodeServer, Message: "refreshing the login: HTTP 503", Retryable: true}
	}
	c := credential.Credential{Secret: "at_2", Kind: credential.OAuth, Source: "file", Profile: "default", LoginID: "login-1"}
	if s.backfill {
		c.Subject = "user-1"
	}
	return c, nil
}

// A credential that cannot be had before a create is sent leaves nothing
// in the journal: the same --operation-id goes out once it works, and once.
// A refresh that fills in the account is the same login: the create goes.
func TestCreateCredentialBeforeTheJournalRecord(t *testing.T) {
	cases := map[string]struct{ failFirst, backfill bool }{
		"a refresh that fails once":           {failFirst: true},
		"a refresh that fills in the account": {backfill: true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			login := &storedLoginOnce{failFirst: c.failFirst, backfill: c.backfill}
			f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
				w.WriteHeader(http.StatusAccepted)
				io.WriteString(w, rigTask)
			})
			x, _ := f.executor(t, nil)
			x.Credentials = login
			run := func() error {
				_, _, err := x.Run(t.Context(), command(t, "rigging", "create"), rigRequest("https://example.com/a.glb"), Options{OperationID: "op-7"})
				return err
			}
			if login.failFirst {
				if err := run(); err == nil || len(journal(t, x)) != 0 {
					t.Fatalf("first run: %v, journal %v; want the refresh failure and no record", err, journal(t, x))
				}
			}
			if err := run(); err != nil {
				t.Fatal(err)
			}
			recs := journal(t, x)
			if len(f.requests()) != 1 || len(recs) != 1 || recs[0].State != operations.Accepted || bearers(f)[0] != "at_2" {
				t.Fatalf("%d requests with %v, journal %+v; want one create, sent with at_2 and accepted", len(f.requests()), bearers(f), recs)
			}
			// The record binds the credential sent, not the one read first.
			origin := credential.Origin(f.srv.URL + "/openapi/v2")
			sent, _ := login.Resolve(t.Context(), credential.Query{})
			sentID, _ := sent.Identity(origin)
			peeked, _ := login.Peek(t.Context(), credential.Query{})
			peekedID, _ := peeked.Identity(origin)
			if recs[0].CredentialFingerprint != sentID || (c.backfill && sentID == peekedID) {
				t.Errorf("the record binds %s; want the sent credential's %s", recs[0].CredentialFingerprint, sentID)
			}
		})
	}
}

// swappedKey is an API key from --api-key-file whose file another key
// replaced after the run first read it.
type swappedKey struct {
	mu       sync.Mutex
	resolves int
}

func (s *swappedKey) Peek(context.Context, credential.Query) (credential.Credential, error) {
	return credential.Credential{Secret: "msy_first_account", Kind: credential.APIKey, Source: "env-file"}, nil
}

func (s *swappedKey) Resolve(context.Context, credential.Query) (credential.Credential, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resolves++
	return credential.Credential{Secret: "msy_other_account", Kind: credential.APIKey, Source: "env-file"}, nil
}

// A create sends with the static key it matched the journal with: a key
// swapped in meanwhile is another account's, which must not pay for it.
func TestCreateKeepsTheKeyItReadFirst(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, rigTask)
	})
	x, _ := f.executor(t, nil)
	key := &swappedKey{}
	x.Credentials = key
	if _, _, err := x.Run(t.Context(), command(t, "rigging", "create"), rigRequest("https://example.com/a.glb"), Options{OperationID: "op-9"}); err != nil {
		t.Fatal(err)
	}
	if got := bearers(f); len(got) != 1 || got[0] != "msy_first_account" || key.resolves != 0 {
		t.Errorf("sent with %v after %d resolutions for sending; want msy_first_account and none", got, key.resolves)
	}
}
