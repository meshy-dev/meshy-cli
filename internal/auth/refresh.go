package auth

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// Refreshing a stored OAuth login. The API rotates the refresh token on
// every refresh and revokes the whole login when a rotated-out one comes
// back after a short grace period, and several agents running the CLI at
// once is the normal case. So a refresh happens rarely, only under the
// credentials file's lock (the one the 0.x releases take), only from what
// the file holds at that moment, only to the site that issued the login,
// only when the file can be written, and its result is written before the
// lock is released. A refresh token the server refuses is not sent again:
// the file records the refusal (unless that very write fails, which is
// reported).

// maxRefreshSkew is how far ahead of expiry a login is refreshed.
const maxRefreshSkew = 30 * time.Minute

// refreshBudget bounds a refresh's requests. The lock is held meanwhile,
// and another process breaks a lock older than lockStale.
const refreshBudget = 2 * oauthTimeout

// refreshSkew is how far ahead of expiry p is refreshed: maxRefreshSkew, or
// two thirds of a shorter-lived token's lifetime, so a token is refreshed
// once a third of its life is gone and not by every command. A 15-minute
// token is refreshed with 10 minutes left. These are the 0.8.8 rules. The
// lifetime is expires_at - issued_at; a profile without issued_at (0.8.7
// and earlier write none) takes it from its access token's own iat and exp
// when the token is a JWT, and else is unknown, and maxRefreshSkew applies.
func refreshSkew(p *Profile, accessToken string) time.Duration {
	lifetime := time.Duration(p.ExpiresAt-p.IssuedAt) * time.Millisecond
	if p.ExpiresAt == 0 || p.IssuedAt == 0 {
		c := claimsOf(accessToken)
		lifetime = time.Duration(c.Exp-c.Iat) * time.Second
		if c.Iat == 0 || c.Exp == 0 {
			lifetime = 0
		}
	}
	if lifetime <= 0 {
		return maxRefreshSkew
	}
	return min(maxRefreshSkew, lifetime*2/3)
}

// refreshDue reports whether p's access token (accessToken, opened) is to
// be refreshed at now. A token without a known expiry is.
func refreshDue(p *Profile, accessToken string, now time.Time) bool {
	return time.UnixMilli(p.ExpiresAt).Sub(now) < refreshSkew(p, accessToken)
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

// jwtClaims are the claims of an access token the CLI reads.
type jwtClaims struct {
	Iss      string `json:"iss"`
	Iat, Exp int64
	// Scope is the token's space-separated scope; Restricted says the API
	// holds it to the permissions Scope names (TokenPermissions).
	Scope      string
	Restricted bool
}

// claimsOf reads the claims of a JWT access token without checking its
// signature (the token comes from this CLI's own store, sealed); a token
// that is not a JWT has none.
func claimsOf(accessToken string) jwtClaims {
	var c jwtClaims
	parts := strings.Split(accessToken, ".")
	if len(parts) != 3 {
		return c
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return c
	}
	var raw struct {
		Iss        string  `json:"iss"`
		Iat        float64 `json:"iat"`
		Exp        float64 `json:"exp"`
		Scope      string  `json:"scope"`
		Restricted bool    `json:"msy_restricted"`
	}
	if json.Unmarshal(payload, &raw) != nil {
		return c
	}
	return jwtClaims{Iss: raw.Iss, Iat: int64(raw.Iat), Exp: int64(raw.Exp), Scope: raw.Scope, Restricted: raw.Restricted}
}

// LacksScope reports whether an OAuth access token is held to some
// permissions, scope not among them: the API then leaves out of its
// responses whatever scope brings. A token that says nothing of being held
// (one with full access, or not a JWT) lacks nothing the CLI can tell.
func LacksScope(accessToken, scope string) bool {
	c := claimsOf(accessToken)
	return c.Restricted && !slices.Contains(strings.Fields(c.Scope), scope)
}

// issuerOf is the origin that issued an access token, its iss claim, or ""
// when it names none.
func issuerOf(accessToken string) string {
	u, err := url.Parse(claimsOf(accessToken).Iss)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
		return ""
	}
	return origin(u)
}

// issuerBase is where the stored login p is refreshed and revoked: the
// authorization server that issued it, never another site, whatever the
// run's API base is. Its access token names that server (iss). A login
// whose token names none (one issued before access tokens were JWTs) is
// sent only from the default production file, which holds production
// logins alone, to the site of its region; anywhere else (a non-production
// base, MESHY_CREDENTIALS_PATH, which several sites may share) it cannot be
// told apart from another site's login, so nothing is sent and the error
// says to sign in again on its own site.
func (r *Resolver) issuerBase(siteBase, name string, p *Profile, accessToken string) (string, error) {
	if iss := issuerOf(accessToken); iss != "" {
		return iss, nil
	}
	if !r.prodFile(siteBase) {
		command, hint := r.relogin(siteBase, name, p)
		return "", &output.Error{
			Code:     output.CodeAuth,
			Message:  fmt.Sprintf("cannot tell which site issued the login stored as profile '%s', so its refresh token is not sent to any", name),
			Hint:     hint,
			Recovery: &output.Recovery{Action: "login", Command: command},
		}
	}
	if p.Region == string(RegionCN) {
		return RegionBaseURL(RegionCN), nil
	}
	return RegionBaseURL(RegionGlobal), nil
}

// prodFile reports whether the credentials file of siteBase is the default
// production file, whose logins are all production ones.
func (r *Resolver) prodFile(siteBase string) bool {
	return !IsNonProdBaseURL(siteBase) && strings.TrimSpace(r.Getenv(CredentialsPathEnv)) == ""
}

// relogin is how to sign in again as the stored login p (profile name): the
// hint to show and, when it can be run as it is, the command, which writes
// the same profile on the login's own site. That is so on the default
// production file, where the command names the login's region (a new
// login's region otherwise follows the active profile), for a profile name
// that needs no quoting. With MESHY_BASE_URL_V2 set there, which would
// override the region, or on any other file, where the site is
// MESHY_BASE_URL_V2's and has to be the login's own, the hint says what to
// set first and there is no command.
func (r *Resolver) relogin(siteBase, name string, p *Profile) (command, hint string) {
	login, quote := loginCommand(name)
	if !r.prodFile(siteBase) {
		return "", fmt.Sprintf("With %s pointing at the site this login came from, run: %s%s  (or export MESHY_API_KEY)", BaseURLEnv, login, quote)
	}
	region := RegionGlobal
	if p.Region == string(RegionCN) {
		region = RegionCN
	}
	login += " --region " + string(region)
	switch {
	case strings.TrimSpace(r.Getenv(BaseURLEnv)) != "":
		return "", fmt.Sprintf("Unset %s, then run: %s%s  (or export MESHY_API_KEY)", BaseURLEnv, login, quote)
	case quote != "":
		return "", fmt.Sprintf("Run: %s%s  (or export MESHY_API_KEY)", login, quote)
	}
	return login, "Run: " + login + "  (or export MESHY_API_KEY)"
}

// loginCommand is meshy auth login as profile name, and what to add to a
// hint when the name needs quoting.
func loginCommand(name string) (login, quote string) {
	login = "meshy auth login"
	if name != DefaultProfile {
		login += " --profile " + name
	}
	if !plainName.MatchString(name) {
		quote = ", with the profile name quoted for your shell"
	}
	return login, quote
}

// Relogin is relogin, for meshy doctor's fix of a stored login.
func (r *Resolver) Relogin(siteBase, name string, p *Profile) (command, hint string) {
	return r.relogin(siteBase, name, p)
}

// plainName is a profile name a command line carries as it is, in any shell.
var plainName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// refresh renews the access token of the stored OAuth login name, which the
// run read as snap, and returns the credential to send.
//
// It works from a fresh read under the lock: when another process has
// refreshed meanwhile, that token is used and nothing is sent. Nothing is
// sent either when the file could not be written afterwards. The token
// request is not canceled with the command, only bounded by refreshBudget,
// and its result is written even when the command is canceled meanwhile,
// so a Ctrl-C does not lose a rotated refresh token (a second one, which
// stops the process at once, or a kill still can).
//
// A refresh token the server refuses as invalid_grant is not sent again:
// the profile is marked as needing a new login and its tokens are dropped,
// which stops a 0.x release on the same file from sending it too. Any
// other failure keeps the login as it is: its access token is used while
// it is valid, and the failure is the error once it is not.
func (r *Resolver) refresh(ctx context.Context, siteBase string, store *Store, name string, snap *Profile, snapSecrets Secrets) (*Credential, error) {
	// keep decides at the moment it is called: a refresh that failed may
	// have taken until after the token expired.
	keep := func(cause error) (*Credential, error) {
		if usable(snap, r.now()) && snapSecrets.AccessToken != "" {
			r.log().Debug("oauth refresh skipped; the access token is still valid", "profile", name, "reason", cause)
			return credentialOf(name, snap, snapSecrets), nil
		}
		return nil, cause
	}
	if snapSecrets.RefreshToken == "" {
		return keep(r.expiredLogin(siteBase, name, snap, "it holds no refresh token"))
	}

	var out *Credential
	var outErr error
	rotated, marked := false, false
	stored, err := store.update(ctx, true, func(f *File) error {
		cur := f.Profiles[name]
		if cur == nil || !sameLogin(cur, snap) {
			// Another login replaced it since this run chose its site.
			out, outErr = keep(r.loginGone(f, siteBase, name, cur, sameAccount(snap.Kind, snap.UserID, cur)))
			return errNoChange
		}
		if cur.NeedsLoginAt != 0 {
			outErr = r.needsLoginError(siteBase, name, cur)
			return errNoChange
		}
		secrets, err := r.OpenSecrets(ctx, siteBase, store, name, cur)
		if err != nil {
			return err
		}
		if !refreshDue(cur, secrets.AccessToken, r.now()) {
			r.log().Debug("oauth token already refreshed by another process", "profile", name)
			out = credentialOf(name, cur, secrets)
			return errNoChange
		}
		if secrets.RefreshToken == "" {
			out, outErr = keep(r.expiredLogin(siteBase, name, cur, "it holds no refresh token"))
			return errNoChange
		}
		base, err := r.issuerBase(siteBase, name, cur, secrets.AccessToken)
		if err != nil {
			out, outErr = keep(err)
			return errNoChange
		}
		// The lock lives in a directory of its own: holding it does not
		// prove the file can be replaced.
		if err := store.CheckWritable(); err != nil {
			out, outErr = keep(cannotStore(name, store, err))
			return errNoChange
		}
		tok, err := r.redeem(ctx, base, secrets.RefreshToken)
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
			cur.NeedsLoginAt, cur.NeedsLoginReason = r.now().UnixMilli(), "invalid_grant"
			cur.AccessToken, cur.RefreshToken, cur.Secret, cur.Hint = "", "", "", ""
			outErr = r.needsLoginError(siteBase, name, cur)
			marked = true
			return nil
		case ctx.Err() != nil && !errors.Is(err, context.DeadlineExceeded):
			return err
		default:
			out, outErr = keep(r.asRelogin(err, siteBase, name, cur))
			return errNoChange
		}
	})
	// The file can hold the result although update failed: it was written,
	// and only deleting the pre-0.8 file after it failed.
	cause := err
	if stored == nil {
		cause = errors.Join(ErrRefreshNotStored, err)
	}
	switch {
	// The result is in the file; the pre-0.8 one it moved from is still
	// there. A login would not delete it either: it writes the file that
	// now exists, and only the first write moves the old one.
	case err != nil && stored != nil && rotated:
		return nil, &output.Error{Code: output.CodeLocalIO, Err: errors.Join(ErrLegacyNotRemoved, err),
			Message: fmt.Sprintf("the login stored as profile '%s' was refreshed and its new tokens stored in %s, but %v", name, store.Path, err),
			Hint:    legacyLeftHint(store, "")}
	case err != nil && stored != nil && marked:
		_, hint := r.relogin(siteBase, name, snap)
		return nil, &output.Error{Code: output.CodeLocalIO, Err: errors.Join(ErrLegacyNotRemoved, err),
			Message: fmt.Sprintf("the server refused the refresh token of the login stored as profile '%s' (invalid_grant); it is marked in %s as needing a new login, but %v", name, store.Path, err),
			Hint:    legacyLeftHint(store, "Then sign in again. "+hint),
			Details: map[string]any{"oauth_error": "invalid_grant"}}
	// The two cases below need a new login, which writes the same file: it
	// can be signed in again only once that write can succeed, so neither
	// error has a recovery that would sign in now.
	case err != nil && rotated:
		return nil, &output.Error{Code: output.CodeLocalIO, Err: cause,
			Message: fmt.Sprintf("the login stored as profile '%s' was refreshed, but the new tokens could not be stored (%v); it will have to be signed in again", name, err),
			Hint:    r.reloginOnceWritable(siteBase, store, name, snap)}
	case err != nil && marked:
		return nil, &output.Error{Code: output.CodeLocalIO, Err: cause,
			Message: fmt.Sprintf("the server refused the refresh token of the login stored as profile '%s' (invalid_grant), and marking it as needing a new login failed (%v); sign in again once the credentials file can be written", name, err),
			Hint:    r.reloginOnceWritable(siteBase, store, name, snap),
			Details: map[string]any{"oauth_error": "invalid_grant"}}
	case err != nil && outErr == nil && out == nil:
		// The lock or the file: nothing was sent.
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return keep(cannotStore(name, store, err))
	case outErr != nil:
		if marked {
			r.log().Debug("oauth refresh refused as invalid_grant; the profile now needs a new login", "profile", name)
		}
		return nil, outErr
	}
	return out, nil
}

// ErrRefreshNotStored is in the chain of the error for a refresh whose
// result, new tokens or the mark that the login needs a new one, could not
// be written back. The login has to be signed in again, and a login writes
// the same file: it can succeed only once what stopped that write is fixed.
// A result written whose pre-0.8 file alone could not be deleted afterwards
// is not one (ErrLegacyNotRemoved).
var ErrRefreshNotStored = errors.New("the result of a refresh could not be stored")

// ErrLegacyNotRemoved is in the chain of the error for a refresh whose
// result was written to the v2 credentials file, moving the login there from
// the file a release before 0.8 wrote, when that file could not be deleted
// afterwards. The old file is deleted by hand; the login needs nothing else,
// unless what was written is its mark as needing a new login (invalid_grant),
// which a login then replaces.
var ErrLegacyNotRemoved = errors.New("the credentials file of a release before 0.8 could not be deleted")

// legacyLeftHint is the hint of a pre-0.8 credentials file left behind next
// to store's file, which now holds its logins, followed by then. It does not
// say to run the command again: after a create was accepted, that would
// create another task (the caller adds how to pick the task up).
func legacyLeftHint(store *Store, then string) string {
	return strings.TrimSpace(fmt.Sprintf("Delete %s by hand: it may still hold the login in plain text, and the CLI no longer reads it once %s exists. %s",
		legacyPath(store.Path), store.Path, then))
}

// cannotStore explains a refresh that was not sent because its result
// could not have been stored, typically in a sandbox that can read the
// credentials file but not write next to it: a refresh spends the refresh
// token whether or not the new one is kept. It is the error only once the
// access token can no longer be used. Where the system refuses the write
// (writeRefused) it is an auth failure (exit 3), as for any login that has
// to be renewed. Any other failure stays local_io: a lock another process
// held past the wait keeps its retry, and a broken path is not a login to
// renew.
func cannotStore(name string, store *Store, err error) error {
	e, ok := errors.AsType[*output.Error](err)
	if !ok || e.Code != output.CodeLocalIO {
		return err
	}
	wrapped := *e
	if writeRefused(e.Err) {
		wrapped.Code = output.CodeAuth
	}
	wrapped.Message = fmt.Sprintf("the login stored as profile '%s' is due for a refresh, which needs to write the credentials file: %s", name, e.Message)
	wrapped.Hint = fmt.Sprintf("Run any meshy command where %s is writable (outside a sandbox) to refresh the login, then retry; or export MESHY_API_KEY.", store.dir())
	return &wrapped
}

// writeRefused reports whether err is a write the system refused: a
// directory that is read-only, or not this process's to write (a sandbox).
func writeRefused(err error) bool {
	return errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EROFS)
}

// redeem sends a refresh token to the authorization server of base. The
// token request is not canceled with ctx: once sent, its answer must be
// read and stored.
func (r *Resolver) redeem(ctx context.Context, base, refreshToken string) (*tokens, error) {
	o, err := newOAuth(r.oauthClient(), base, r.Getenv)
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

// reloginOnceWritable is the hint of a stored login p (profile name) that
// has to be signed in again in a credentials file that could not be
// written: first whatever stopped the write (a directory, the key store),
// then relogin.
func (r *Resolver) reloginOnceWritable(siteBase string, store *Store, name string, p *Profile) string {
	_, hint := r.relogin(siteBase, name, p)
	return fmt.Sprintf("First fix what kept %s from being written (see the error message), then sign in again. %s", store.Path, hint)
}

// expiredLogin is the error for the stored login p (profile name), whose
// access token has expired and cannot be refreshed: it is signed in again
// as itself, on its own site (relogin).
func (r *Resolver) expiredLogin(siteBase, name string, p *Profile, why string) *output.Error {
	command, hint := r.relogin(siteBase, name, p)
	return &output.Error{
		Code:     output.CodeAuth,
		Message:  fmt.Sprintf("the login stored as profile '%s' has expired and cannot be refreshed: %s", name, why),
		Hint:     hint,
		Recovery: &output.Recovery{Action: "login", Command: command},
	}
}

// asRelogin is err, when it asks for a login without naming one (a token
// endpoint refusing a refresh), as signing in again as the stored login p
// (profile name) on its own site; any other err as it is.
func (r *Resolver) asRelogin(err error, siteBase, name string, p *Profile) error {
	e, ok := errors.AsType[*output.Error](err)
	if !ok || e.Recovery == nil || e.Recovery.Action != "login" || e.Recovery.Command != "" {
		return err
	}
	command, hint := r.relogin(siteBase, name, p)
	out := *e
	out.Hint, out.Recovery = hint, &output.Recovery{Action: "login", Command: command}
	return &out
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
