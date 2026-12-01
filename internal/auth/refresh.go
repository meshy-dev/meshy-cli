package auth

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// Refreshing a stored OAuth login. The API rotates the refresh token on
// every refresh and revokes the whole login when a rotated-out one comes
// back after a short grace period, and several agents running the CLI at
// once is the normal case. So a refresh happens rarely, only under the
// credentials file's lock (the one the 0.x releases take), only from what
// the file holds at that moment, and its result is written before the lock
// is released. A refresh token the server refuses is never sent again.

// maxRefreshSkew is how far ahead of expiry a login is refreshed.
const maxRefreshSkew = 30 * time.Minute

// refreshBudget bounds a refresh's requests. The lock is held meanwhile,
// and another process breaks a lock older than lockStale.
const refreshBudget = 2 * oauthTimeout

// refreshSkew is how far ahead of expiry p is refreshed: maxRefreshSkew, or
// two thirds of a shorter-lived token's lifetime, so a token is refreshed
// once a third of its life is gone and not by every command. A 15-minute
// token is refreshed with 10 minutes left. Without issued_at the lifetime is
// unknown and maxRefreshSkew applies. These are the 0.8.8 rules.
func refreshSkew(p *Profile) time.Duration {
	if p.ExpiresAt == 0 || p.IssuedAt == 0 || p.ExpiresAt <= p.IssuedAt {
		return maxRefreshSkew
	}
	return min(maxRefreshSkew, time.Duration((p.ExpiresAt-p.IssuedAt)*2/3)*time.Millisecond)
}

// refreshDue reports whether p's access token is to be refreshed at now.
// A token without a known expiry is.
func refreshDue(p *Profile, now time.Time) bool {
	return time.UnixMilli(p.ExpiresAt).Sub(now) < refreshSkew(p)
}

// usable reports whether p's access token is unexpired at now (or of
// unknown expiry).
func usable(p *Profile, now time.Time) bool {
	return p.ExpiresAt == 0 || now.Before(time.UnixMilli(p.ExpiresAt))
}

// sameLogin reports whether two reads of a profile hold the same login,
// before and after any refresh.
func sameLogin(a, b *Profile) bool {
	return a.Kind == b.Kind && a.LoginID == b.LoginID && a.UserID == b.UserID
}

// oauthBase is the API base of the authorization server that issued a
// stored login: the base in use for a non-production file, and otherwise
// the production site of the login's own region. A login is refreshed and
// revoked where it was issued, whatever MESHY_REGION points requests at:
// the two production sites do not share logins, and a refresh token sent
// to the other would be refused as invalid_grant.
func oauthBase(siteBase string, p *Profile) string {
	if IsNonProdBaseURL(siteBase) {
		return siteBase
	}
	if p.Region == string(RegionCN) {
		return RegionBaseURL(RegionCN)
	}
	return RegionBaseURL(RegionGlobal)
}

// refresh renews the access token of the stored OAuth login name, which the
// run read as snap, and returns the credential to send.
//
// It works from a fresh read under the lock: when another process has
// refreshed meanwhile, that token is used and nothing is sent. The token
// request is not canceled with the command, only bounded by refreshBudget,
// and its result is written even when the command is canceled meanwhile,
// so a Ctrl-C cannot lose a rotated refresh token.
//
// A refresh token the server refuses as invalid_grant is never sent again:
// the profile is marked as needing a new login and its tokens are dropped,
// which stops a 0.x release on the same file from sending it too. Any
// other failure keeps the login as it is: its access token is used while
// it is valid, and the failure is the error once it is not.
func (r *Resolver) refresh(ctx context.Context, siteBase string, store *Store, name string, snap *Profile, snapSecrets Secrets) (*Credential, error) {
	now := r.now()
	keep := func(cause error) (*Credential, error) {
		if usable(snap, now) && snapSecrets.AccessToken != "" {
			r.log().Debug("oauth refresh skipped; the access token is still valid", "profile", name, "reason", cause)
			return credentialOf(name, snap, snapSecrets), nil
		}
		return nil, cause
	}
	if snapSecrets.RefreshToken == "" {
		return keep(expiredLogin(name, "it holds no refresh token"))
	}

	var out *Credential
	var outErr error
	rotated := false
	_, err := store.update(ctx, true, func(f *File) error {
		cur := f.Profiles[name]
		if cur == nil || !sameLogin(cur, snap) {
			// Another login replaced it since this run chose its site.
			out, outErr = keep(output.Errorf(output.CodeAuth, "the login stored as profile '%s' changed while this command started; run it again", name))
			return errNoChange
		}
		if cur.NeedsLoginAt != 0 {
			outErr = needsLoginError(name, cur)
			return errNoChange
		}
		secrets, err := store.Secrets(ctx, cur)
		if err != nil {
			return err
		}
		if !refreshDue(cur, r.now()) {
			r.log().Debug("oauth token already refreshed by another process", "profile", name)
			out = credentialOf(name, cur, secrets)
			return errNoChange
		}
		if secrets.RefreshToken == "" {
			out, outErr = keep(expiredLogin(name, "it holds no refresh token"))
			return errNoChange
		}
		tok, err := r.redeem(ctx, oauthBase(siteBase, cur), secrets.RefreshToken)
		switch {
		case err == nil:
			issued := r.now()
			cur.AccessToken, cur.RefreshToken, cur.Secret = tok.AccessToken, tok.RefreshToken, ""
			cur.IssuedAt, cur.ExpiresAt = issued.UnixMilli(), issued.Add(tok.ExpiresIn).UnixMilli()
			cur.UserID = cmp.Or(tok.UserID, cur.UserID)
			out = credentialOf(name, cur, Secrets{AccessToken: tok.AccessToken, RefreshToken: tok.RefreshToken})
			rotated = true
			return nil
		case errors.Is(err, errInvalidGrant):
			if adopted, ok := r.rotatedElsewhere(ctx, store, name, cur, secrets.RefreshToken); ok {
				out = adopted
				return errNoChange
			}
			cur.NeedsLoginAt, cur.NeedsLoginReason = r.now().UnixMilli(), "invalid_grant"
			cur.AccessToken, cur.RefreshToken, cur.Secret, cur.Hint = "", "", "", ""
			r.log().Debug("oauth refresh refused as invalid_grant; the profile now needs a new login", "profile", name)
			outErr = needsLoginError(name, cur)
			return nil
		case ctx.Err() != nil && !errors.Is(err, context.DeadlineExceeded):
			return err
		default:
			out, outErr = keep(err)
			return errNoChange
		}
	})
	switch {
	case err != nil && rotated:
		return nil, &output.Error{Code: output.CodeLocalIO, Err: err,
			Message: fmt.Sprintf("the login stored as profile '%s' was refreshed, but the new tokens could not be stored (%v); it will have to be signed in again", name, err),
			Hint:    "Run: meshy auth login once the credentials file can be written", Recovery: &output.Recovery{Action: "login"}}
	case err != nil && outErr == nil && out == nil:
		// The lock or the file: nothing was sent.
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if e, ok := errors.AsType[*output.Error](err); ok && e.Code == output.CodeLocalIO {
			// Typically a sandbox that can read the credentials file but
			// not write next to it: a refresh whose result could not be
			// stored would spend the refresh token, so none is sent.
			wrapped := *e
			wrapped.Message = fmt.Sprintf("the login stored as profile '%s' is due for a refresh, which needs the credentials lock: %s", name, e.Message)
			wrapped.Hint = fmt.Sprintf("Run any meshy command where %s is writable (outside a sandbox) to refresh the login, then retry; or export MESHY_API_KEY.", store.dir())
			err = &wrapped
		}
		return keep(err)
	case outErr != nil:
		return nil, outErr
	}
	return out, nil
}

// redeem sends a refresh token to the authorization server of base. The
// token request is not canceled with ctx: once sent, its answer must be
// read and stored.
func (r *Resolver) redeem(ctx context.Context, base, refreshToken string) (*tokens, error) {
	o, err := newOAuth(r.HTTPClient, base)
	if err != nil {
		return nil, err
	}
	dctx, cancel := context.WithTimeout(ctx, oauthTimeout)
	defer cancel()
	ep, err := o.discover(dctx)
	if err != nil {
		return nil, err
	}
	tctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshBudget-oauthTimeout)
	defer cancel()
	return o.refresh(tctx, ep, refreshToken)
}

// rotatedElsewhere is the login's current credential when a process that
// refreshes without the lock (0.x before 0.8.1) rotated the refresh token
// while this one was refused: the refusal was for the old token.
func (r *Resolver) rotatedElsewhere(ctx context.Context, store *Store, name string, cur *Profile, sent string) (*Credential, bool) {
	f, err := readStateFile(store.Path)
	if err != nil || f == nil {
		return nil, false
	}
	p := f.Profiles[name]
	if p == nil || !sameLogin(p, cur) || p.NeedsLoginAt != 0 {
		return nil, false
	}
	secrets, err := store.Secrets(ctx, p)
	if err != nil || secrets.RefreshToken == "" || secrets.RefreshToken == sent || secrets.AccessToken == "" || !usable(p, r.now()) {
		return nil, false
	}
	return credentialOf(name, p, secrets), true
}

func expiredLogin(name, why string) *output.Error {
	return &output.Error{
		Code:     output.CodeAuth,
		Message:  fmt.Sprintf("the login stored as profile '%s' has expired and cannot be refreshed: %s", name, why),
		Hint:     LoginHint,
		Recovery: &output.Recovery{Action: "login"},
	}
}

// Renewed is the credential to send again after the API answered c with a
// 401: the same login's access token as the credentials file holds it now,
// when another process has refreshed it since c was read. ok is false when
// there is none (the file holds the same token, another login, an expired
// or marked one, or cannot be read), and the 401 stands. Nothing is
// refreshed here.
//
// A host credential (DSH_MESHY_CREDENTIAL) is renewed from the active
// profile when that is the host's login: the host hands over the token a
// stored login held, and a process outside its sandbox may have refreshed
// it since.
func (r *Resolver) Renewed(ctx context.Context, site *Site, c *Credential) (*Credential, bool) {
	if c.Kind != KindOAuth || (c.Source != SourceFile && c.Source != SourceHost) {
		return nil, false
	}
	store, err := r.Store(site.BaseURL)
	if err != nil {
		return nil, false
	}
	f, err := store.Read()
	if err != nil || f == nil {
		return nil, false
	}
	name := c.Profile
	if c.Source == SourceHost {
		name = f.ActiveProfile
	}
	p := f.Profiles[name]
	if p == nil || p.Kind != KindOAuth || p.NeedsLoginAt != 0 || !usable(p, r.now()) {
		return nil, false
	}
	switch c.Source {
	case SourceFile:
		if c.LoginID != p.LoginID || (c.Subject != "" && c.Subject != p.UserID) {
			return nil, false
		}
	case SourceHost:
		if c.Subject == "" || (c.Subject != p.UserID && c.Subject != p.LoginID) {
			return nil, false
		}
	}
	secrets, err := store.Secrets(ctx, p)
	if err != nil || secrets.AccessToken == "" || secrets.AccessToken == c.Token {
		return nil, false
	}
	out := *c
	out.Token, out.ExpiresAt = secrets.AccessToken, p.ExpiresAt
	return &out, true
}
