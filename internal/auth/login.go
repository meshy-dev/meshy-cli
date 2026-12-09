package auth

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"runtime"
	"syscall"

	"github.com/meshy-dev/meshy-cli/internal/output"
	"github.com/meshy-dev/meshy-cli/internal/proxy"
)

// DeviceLogin signs in at the API base by the device authorization grant,
// asking for scope: it shows the user code through prompt, waits for the
// user to approve it, and returns the profile to store, with a new login
// id. Nothing is stored here.
func (r *Resolver) DeviceLogin(ctx context.Context, baseURL, scope string, prompt func(DevicePrompt)) (*Profile, error) {
	o, err := newOAuth(r.oauthClient(), baseURL, r.Getenv)
	if err != nil {
		return nil, err
	}
	ep, err := o.discover(ctx)
	if err != nil {
		return nil, orUseAPIKey(err)
	}
	g, err := o.startDevice(ctx, ep, scope)
	if err != nil {
		return nil, orUseAPIKey(err)
	}
	prompt(g.DevicePrompt)
	tok, err := o.pollDevice(ctx, ep, g, r.now, r.sleep)
	if err != nil {
		return nil, orUseAPIKey(err)
	}
	issued := r.now()
	return &Profile{
		Kind:         KindOAuth,
		AccessToken:  tok.AccessToken,
		RefreshToken: tok.RefreshToken,
		IssuedAt:     issued.UnixMilli(),
		ExpiresAt:    issued.Add(tok.ExpiresIn).UnixMilli(),
		UserID:       tok.UserID,
		LoginID:      newLoginID(),
		Region:       string(RegionOf(baseURL)),
		Account:      o.account(ctx, ep, tok.AccessToken),
	}, nil
}

// Discover reads the OAuth metadata of the API base and checks it as a
// login does, sending nothing but that GET. A device login needs the
// DeviceAuthorization endpoint it returns.
func (r *Resolver) Discover(ctx context.Context, baseURL string) (*Endpoints, error) {
	o, err := newOAuth(r.oauthClient(), baseURL, r.Getenv)
	if err != nil {
		return nil, err
	}
	return o.discover(ctx)
}

// Revoke revokes the stored OAuth login p (profile name), read from the
// credentials file of siteBase, at the authorization server that issued it
// (RFC 7009, issuerBase): revoking its refresh token ends the whole login. A profile that holds no
// OAuth token (an API key, a login marked as needing a new one) needs
// nothing: revoked is false and err nil.
func (r *Resolver) Revoke(ctx context.Context, siteBase string, store *Store, name string, p *Profile) (revoked bool, err error) {
	if p.Kind != KindOAuth {
		return false, nil
	}
	secrets, err := store.Secrets(ctx, p)
	if err != nil {
		return false, err
	}
	token, hint := secrets.RefreshToken, "refresh_token"
	if token == "" {
		token, hint = secrets.AccessToken, "access_token"
	}
	if token == "" {
		return false, nil
	}
	base, err := r.issuerBase(siteBase, name, p, secrets.AccessToken)
	if err != nil {
		return false, err
	}
	o, err := newOAuth(r.oauthClient(), base, r.Getenv)
	if err != nil {
		return false, err
	}
	ep, err := o.discover(ctx)
	if err != nil {
		return false, err
	}
	if err := o.revoke(ctx, ep, token, hint); err != nil {
		return false, err
	}
	return true, nil
}

// orUseAPIKey adds signing in with an API key to the hint of a login that
// failed for a reason other than the user's decision or the proxy, keeping
// its code, retryability and recovery.
func orUseAPIKey(err error) error {
	e, ok := errors.AsType[*output.Error](err)
	if !ok || e.Recovery != nil && e.Recovery.Action == "use_api_key" || e.Hint == proxy.Hint {
		return err
	}
	if d, _ := e.Details.(map[string]any); d["oauth_error"] == "access_denied" || d["oauth_error"] == "expired_token" {
		return err
	}
	out := *e
	alt := "Or sign in with an API key: meshy auth login --with-key msy_...  (or export MESHY_API_KEY)"
	if out.Hint == "" || out.Hint == "Run: meshy auth login" {
		out.Hint = "Retry: meshy auth login. " + alt
	} else {
		out.Hint += " " + alt
	}
	return &out
}

// CheckWritable fails when the credentials file cannot be written here,
// such as in a sandbox, so a login does not ask the user to approve
// something it then cannot store.
func (s *Store) CheckWritable() error {
	if err := os.MkdirAll(s.dir(), 0o700); err != nil {
		return notWritable(s, err)
	}
	f, err := os.CreateTemp(s.dir(), ".write-check-*")
	if err != nil {
		return notWritable(s, writeFailed(err))
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return nil
}

// errWriteRefused is in the chain of a write the system refused
// (writeFailed).
var errWriteRefused = errors.New("the system refused the write")

// errorWriteProtect is Windows' ERROR_WRITE_PROTECT, a write to a
// write-protected volume.
const errorWriteProtect = syscall.Errno(19)

// writeFailed is err, the failure of a write, with errWriteRefused in its
// chain when the system refused the write: a directory that is read-only,
// on a write-protected volume, or not this process's to write (a sandbox).
// Only writes are passed to it: a read refused is not a write refused.
func writeFailed(err error) error {
	if errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EROFS) ||
		runtime.GOOS == "windows" && errors.Is(err, errorWriteProtect) {
		return refusedWrite{err}
	}
	return err
}

// refusedWrite is a write error the system refused; it reads as the error.
type refusedWrite struct{ error }

func (r refusedWrite) Unwrap() []error { return []error{r.error, errWriteRefused} }

func notWritable(s *Store, err error) *output.Error {
	return &output.Error{
		Code:    output.CodeLocalIO,
		Message: fmt.Sprintf("cannot write the credentials file in %s here: %v", s.dir(), err),
		Hint:    "Sign in where that directory is writable (outside a sandbox), or export MESHY_API_KEY.",
		Err:     err,
	}
}
