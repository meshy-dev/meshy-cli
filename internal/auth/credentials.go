// Package auth finds the credential a command sends and keeps the stored
// logins: the credentials file, its lock and the sealing of its secrets.
//
// The file is the one the 0.x releases (0.8 and later) read and write, so
// upgrading to this CLI keeps the login and a 0.x CLI on the same machine
// keeps working: ~/.config/meshy/credentials.v2.json, one JSON object holding
// named profiles. Secrets never reach the disk in the clear: a profile's API
// key or tokens are sealed under a master key held by the OS credential store
// (keyring.go), and the file keeps only the ciphertext plus what can be shown
// without it: kind, masked hint, expiry, region, account.
//
// Releases before 0.8 kept plaintext in credentials.json. That file is still
// read while the v2 file does not exist, and the first write moves its
// profiles over and deletes it: moves, never copies, since two stores holding
// one refresh token would each rotate it and the API revokes a login whose
// rotated-out refresh token is presented again.
//
// Non-production hosts get their own file, credentials.v2.dev.json, so
// pointing the CLI at staging cannot overwrite the production login. The
// global and China API hosts are both production: one account works on
// either.
package auth

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/config"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

// AuthVersion is the credentials file format version.
const AuthVersion = 2

// DefaultProfile is the profile a login writes when none is named.
const DefaultProfile = "default"

// CredentialsPathEnv names the credentials file outright, overriding the
// directory and the production/non-production split.
const CredentialsPathEnv = "MESHY_CREDENTIALS_PATH"

// prodAPIHosts are the global and China API hosts; they share accounts and
// the production file.
var prodAPIHosts = []string{"api.meshy.ai", "api.meshy.cn"}

// Kind is what a credential is.
type Kind string

// Credential kinds.
const (
	KindAPIKey Kind = "api_key"
	KindOAuth  Kind = "oauth"
)

// Profile is one stored login. The secret fields are in memory only: a write
// seals them into Secret. A pre-0.8 file carries them in the clear, which
// reads the same way.
type Profile struct {
	Kind         Kind   `json:"kind"`
	APIKey       string `json:"api_key,omitempty"`
	AccessToken  string `json:"access_token,omitempty"`
	RefreshToken string `json:"refresh_token,omitempty"`
	// Secret is the sealed secrets (keyring.go).
	Secret string `json:"secret,omitempty"`
	// Hint is the masked credential, so a profile can be listed without
	// opening it.
	Hint string `json:"hint,omitempty"`
	// Account is who the login belongs to, as the API reported it at login.
	Account json.RawMessage `json:"account,omitempty"`
	// ExpiresAt and IssuedAt are Unix epoch milliseconds of the access token.
	ExpiresAt int64  `json:"expires_at,omitempty"`
	IssuedAt  int64  `json:"issued_at,omitempty"`
	UserID    string `json:"user_id,omitempty"`
	// LoginID identifies one OAuth login across token refreshes.
	LoginID string `json:"login_id,omitempty"`
	// Region is "cn" when the login is on the China site.
	Region    string `json:"region,omitempty"`
	CreatedAt int64  `json:"created_at,omitempty"`
	// NeedsLoginAt, in Unix epoch milliseconds, marks an OAuth login the
	// server stopped accepting (NeedsLoginReason says how, such as
	// invalid_grant on a refresh): its tokens are dropped, and it is not
	// used again until a new login replaces the profile. The 0.x releases
	// keep these fields as they are; with the tokens gone they find no
	// credential in the profile either.
	NeedsLoginAt     int64  `json:"needs_login_at,omitempty"`
	NeedsLoginReason string `json:"needs_login_reason,omitempty"`

	// extra keeps the fields this version does not know, so rewriting the
	// file never drops what a newer 0.x release stored.
	extra map[string]json.RawMessage
}

type profileFields Profile

// knownProfileFields are the JSON names of Profile's fields.
var knownProfileFields = map[string]bool{
	"kind": true, "api_key": true, "access_token": true, "refresh_token": true, "secret": true, "hint": true,
	"account": true, "expires_at": true, "issued_at": true, "user_id": true, "login_id": true, "region": true, "created_at": true,
	"needs_login_at": true, "needs_login_reason": true,
}

// UnmarshalJSON reads a profile and keeps its unknown fields.
func (p *Profile) UnmarshalJSON(b []byte) error {
	var fields profileFields
	if err := json.Unmarshal(b, &fields); err != nil {
		return err
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(b, &all); err != nil {
		return err
	}
	*p = Profile(fields)
	for k, v := range all {
		if !knownProfileFields[k] {
			if p.extra == nil {
				p.extra = map[string]json.RawMessage{}
			}
			p.extra[k] = v
		}
	}
	return nil
}

// MarshalJSON writes a profile with the unknown fields it was read with.
func (p Profile) MarshalJSON() ([]byte, error) {
	b, err := json.Marshal(profileFields(p))
	if err != nil || len(p.extra) == 0 {
		return b, err
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(b, &all); err != nil {
		return nil, err
	}
	for k, v := range p.extra {
		if _, ok := all[k]; !ok {
			all[k] = v
		}
	}
	return json.Marshal(all)
}

// Secrets are the opened secrets of a profile.
type Secrets struct {
	APIKey       string `json:"api_key,omitempty"`
	AccessToken  string `json:"access_token,omitempty"`
	RefreshToken string `json:"refresh_token,omitempty"`
}

// File is the content of a credentials file.
type File struct {
	AuthVersion   int                 `json:"auth_version"`
	ActiveProfile string              `json:"active_profile"`
	Profiles      map[string]*Profile `json:"profiles"`
}

// ProfileNames are the names of the stored profiles, sorted.
func (f *File) ProfileNames() []string {
	if f == nil || len(f.Profiles) == 0 {
		return []string{}
	}
	return slices.Sorted(maps.Keys(f.Profiles))
}

// ConfigDir is the directory of the credentials file and its key.
func ConfigDir(getenv func(string) string) (string, error) {
	dir, err := config.Dir(getenv)
	if err != nil {
		return "", &output.Error{Code: output.CodeLocalIO, Message: err.Error(), Err: err}
	}
	return dir, nil
}

// IsNonProdBaseURL reports whether baseURL points somewhere other than
// production. An unparseable URL counts as non-production: a typo must not
// be able to touch the production login. Empty means the default, which is
// production.
func IsNonProdBaseURL(baseURL string) bool {
	if baseURL == "" {
		return false
	}
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return true
	}
	return !slices.Contains(prodAPIHosts, strings.TrimPrefix(origin(u), u.Scheme+"://"))
}

// origin is scheme://host of u, lower-cased and without the scheme's
// default port, as a WHATWG URL's origin is.
func origin(u *url.URL) string {
	host := strings.ToLower(u.Host)
	if (u.Scheme == "https" && strings.HasSuffix(host, ":443")) || (u.Scheme == "http" && strings.HasSuffix(host, ":80")) {
		host = host[:strings.LastIndexByte(host, ':')]
	}
	return u.Scheme + "://" + host
}

// CredentialsPath is the credentials file for an API base URL:
// $MESHY_CREDENTIALS_PATH when set, else credentials.v2.json in the
// configuration directory, or credentials.v2.dev.json when baseURL is not
// production.
func CredentialsPath(getenv func(string) string, baseURL string) (string, error) {
	if explicit := strings.TrimSpace(getenv(CredentialsPathEnv)); explicit != "" {
		return explicit, nil
	}
	dir, err := ConfigDir(getenv)
	if err != nil {
		return "", err
	}
	name := "credentials.v2.json"
	if IsNonProdBaseURL(baseURL) {
		name = "credentials.v2.dev.json"
	}
	return filepath.Join(dir, name), nil
}

// legacyPath is the pre-0.8 plaintext file a default v2 file replaces, or ""
// for any other file.
func legacyPath(file string) string {
	legacy := map[string]string{"credentials.v2.json": "credentials.json", "credentials.v2.dev.json": "credentials.dev.json"}[filepath.Base(file)]
	if legacy == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(file), legacy)
}

// Store is one credentials file and the keyring that seals its secrets.
type Store struct {
	Path    string
	Keyring *Keyring
}

func (s *Store) dir() string { return filepath.Dir(s.Path) }

// Read reads the file, or, while a default v2 file does not exist yet, the
// pre-0.8 file it replaces. It returns nil and no error when neither exists:
// that is "not logged in". A file that exists but cannot be understood is a
// local_io error, never "no credentials". Profiles come back sealed; see
// Secrets.
func (s *Store) Read() (*File, error) {
	f, err := readStateFile(s.Path)
	if f != nil || err != nil {
		return f, err
	}
	if legacy := legacyPath(s.Path); legacy != "" {
		return readStateFile(legacy)
	}
	return nil, nil
}

func readStateFile(file string) (*File, error) {
	raw, err := readShared(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, localIO(err, "reading the credentials file")
	}
	invalid := func(detail string) error {
		return &output.Error{Code: output.CodeLocalIO, Message: fmt.Sprintf("Invalid credentials file at %s: %s", file, detail),
			Hint: "Fix or delete that file, then sign in again. " + LoginHint}
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil || top == nil {
		return nil, invalid("expected a JSON object")
	}
	var profiles map[string]json.RawMessage
	if err := json.Unmarshal(top["profiles"], &profiles); err != nil || profiles == nil {
		return nil, invalid("missing a 'profiles' object")
	}
	f := &File{AuthVersion: AuthVersion, ActiveProfile: DefaultProfile, Profiles: map[string]*Profile{}}
	// Like 0.x: a missing or mistyped active_profile or auth_version takes
	// the default rather than failing the whole file.
	_ = json.Unmarshal(top["active_profile"], &f.ActiveProfile)
	_ = json.Unmarshal(top["auth_version"], &f.AuthVersion)
	for name, b := range profiles {
		p := &Profile{}
		if err := json.Unmarshal(b, p); err != nil {
			return nil, invalid(fmt.Sprintf("profile %q is not a valid profile", name))
		}
		f.Profiles[name] = p
	}
	return f, nil
}

// readShared reads a file another process may rename over meanwhile.
func readShared(file string) ([]byte, error) {
	f, err := openShared(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

// Secrets opens the secrets of one profile from its sealed form, or reads
// them as they are from a pre-0.8 plaintext profile. Failing to open them is
// an auth error.
func (s *Store) Secrets(ctx context.Context, p *Profile) (Secrets, error) {
	if p.Secret == "" || p.APIKey != "" || p.AccessToken != "" {
		return Secrets{APIKey: p.APIKey, AccessToken: p.AccessToken, RefreshToken: p.RefreshToken}, nil
	}
	plain, err := s.Keyring.Open(ctx, s.dir(), p.Secret)
	if ctx.Err() != nil {
		return Secrets{}, ctx.Err()
	}
	if err != nil {
		return Secrets{}, unreadableError(err)
	}
	var opened map[string]any
	if err := json.Unmarshal([]byte(plain), &opened); err != nil {
		return Secrets{}, unreadableError(&UnreadableError{Detail: "its sealed value is not a JSON object"})
	}
	str := func(k string) string { v, _ := opened[k].(string); return v }
	return Secrets{APIKey: str("api_key"), AccessToken: str("access_token"), RefreshToken: str("refresh_token")}, nil
}

func unreadableError(err error) *output.Error {
	msg := err.Error()
	if u, ok := errors.AsType[*UnreadableError](err); ok {
		msg = "The stored login cannot be read: " + u.Detail + "."
	}
	return &output.Error{Code: output.CodeAuth, Message: msg, Err: err,
		Hint:     unlockHint + LoginHint,
		Recovery: &output.Recovery{Action: "login"}}
}

// unlockHint opens the hint of a stored login whose secrets cannot be
// opened; how to sign in again follows (Resolver.OpenSecrets).
const unlockHint = "Unlock the OS keychain and retry, or sign in again. "

// seal is the on-disk form of a profile: any secret it carries in the clear
// is sealed into Secret, with a masked Hint.
func (s *Store) seal(ctx context.Context, p *Profile) (*Profile, error) {
	secrets := Secrets{APIKey: p.APIKey, AccessToken: p.AccessToken, RefreshToken: p.RefreshToken}
	if secrets == (Secrets{}) {
		return p, nil
	}
	plain, err := json.Marshal(secrets)
	if err != nil {
		return nil, err
	}
	sealed, err := s.Keyring.Seal(ctx, s.dir(), string(plain))
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, localIO(err, "sealing the credential")
	}
	out := *p
	out.APIKey, out.AccessToken, out.RefreshToken = "", "", ""
	out.Secret = sealed
	out.Hint = MaskSecret(cmp.Or(p.APIKey, p.AccessToken))
	return &out, nil
}

// write replaces the file with f, through a temp file and a rename, so a
// crash mid-write cannot leave a half-written file. Secrets are sealed on
// the way out; f itself is left as it is. Callers hold the lock.
func (s *Store) write(ctx context.Context, f *File) error {
	if err := os.MkdirAll(s.dir(), 0o700); err != nil {
		return localIO(err, "creating the configuration directory")
	}
	onDisk := File{AuthVersion: AuthVersion, ActiveProfile: f.ActiveProfile, Profiles: map[string]*Profile{}}
	for name, p := range f.Profiles {
		sealed, err := s.seal(ctx, p)
		if err != nil {
			return err
		}
		onDisk.Profiles[name] = sealed
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(onDisk); err != nil {
		return err
	}
	// The last point a canceled command can stop at: from here the write
	// is committed.
	if err := ctx.Err(); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.%d.tmp", s.Path, os.Getpid())
	if err := writeSynced(tmp, buf.Bytes()); err != nil {
		_ = os.Remove(tmp)
		return localIO(err, "writing the credentials file")
	}
	if err := replaceFile(tmp, s.Path); err != nil {
		_ = os.Remove(tmp)
		return localIO(err, "writing the credentials file")
	}
	// The rename keeps the temp file's mode, but assert it either way.
	if err := os.Chmod(s.Path, 0o600); err != nil {
		return localIO(err, "writing the credentials file")
	}
	return nil
}

// replaceFile renames tmp over file, in one directory. It goes through
// os.Root because on Windows that rename uses POSIX semantics, which replace
// a file other processes hold open (with delete sharing, as Node and
// openShared open it); os.Rename there fails with "Access is denied" while
// any reader has the file open.
func replaceFile(tmp, file string) error {
	root, err := os.OpenRoot(filepath.Dir(file))
	if err != nil {
		return err
	}
	defer root.Close()
	return root.Rename(filepath.Base(tmp), filepath.Base(file))
}

func writeSynced(file string, data []byte) error {
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// errNoChange, returned by an Update's mutate, leaves the file as it is.
var errNoChange = errors.New("no change")

// Update reads, changes and writes the file under its lock. The first write
// to a default v2 file starts from the pre-0.8 file and then deletes it, so
// its profiles move rather than copy; when only that delete fails, the
// error comes with the file as written.
func (s *Store) Update(ctx context.Context, mutate func(*File) error) (*File, error) {
	return s.update(ctx, false, mutate)
}

// update is Update. With commit, a change mutate made is written even when
// ctx ends meanwhile: mutate holds something that exists nowhere else, such
// as tokens a refresh just rotated. When the file was written and only
// deleting the pre-0.8 file failed, the file as written comes with that
// error.
func (s *Store) update(ctx context.Context, commit bool, mutate func(*File) error) (*File, error) {
	return withLock(ctx, s.Path, func() (*File, error) {
		f, err := readStateFile(s.Path)
		if err != nil {
			return nil, err
		}
		legacy := ""
		if f == nil {
			if legacy = legacyPath(s.Path); legacy != "" {
				if f, err = readStateFile(legacy); err != nil {
					return nil, err
				}
			}
		}
		seeded := f != nil && legacy != ""
		if f == nil {
			f = &File{AuthVersion: AuthVersion, ActiveProfile: DefaultProfile, Profiles: map[string]*Profile{}}
		}
		if err := mutate(f); errors.Is(err, errNoChange) {
			return f, nil
		} else if err != nil {
			return nil, err
		}
		wctx := ctx
		if commit {
			c, cancel := committed(ctx)
			defer cancel()
			wctx = c
		}
		if err := s.write(wctx, f); err != nil {
			return nil, err
		}
		if seeded {
			// The profiles are in the v2 file now: the plaintext copy goes
			// even if the command was canceled meanwhile.
			cleanup, cancel := committed(ctx)
			defer cancel()
			if _, err := removeUnderLock(cleanup, legacy); err != nil {
				return f, err
			}
		}
		return f, nil
	})
}

func removeUnderLock(ctx context.Context, file string) (bool, error) {
	return withLock(ctx, file, func() (bool, error) {
		err := os.Remove(file)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, localIO(err, "deleting "+file)
		}
		return true, nil
	})
}

// committed is the context for finishing a change that has been committed:
// the command's values without its cancellation, bounded by the lock wait.
func committed(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), lockTimeout+time.Second)
}

// SaveProfile stores p under name and makes it the active profile.
func (s *Store) SaveProfile(ctx context.Context, name string, p Profile) (*File, error) {
	if p.CreatedAt == 0 {
		p.CreatedAt = time.Now().UnixMilli()
	}
	return s.Update(ctx, func(f *File) error {
		f.Profiles[name] = &p
		f.ActiveProfile = name
		return nil
	})
}

// RemoveProfile deletes one profile and reports whether it was there; when
// it was not, the file is left alone. When it was the active one, the first
// remaining profile by name becomes active, so the file never points at a
// profile that is not there.
func (s *Store) RemoveProfile(ctx context.Context, name string) (bool, *File, error) {
	existed := false
	f, err := s.Update(ctx, func(f *File) error {
		if _, existed = f.Profiles[name]; !existed {
			return errNoChange
		}
		delete(f.Profiles, name)
		if f.ActiveProfile == name {
			f.ActiveProfile = DefaultProfile
			if names := f.ProfileNames(); len(names) > 0 {
				f.ActiveProfile = names[0]
			}
		}
		return nil
	})
	return existed, f, err
}

// Logout outcomes of RemoveLogin and DeleteLogins.
const (
	LogoutRemoved  = "removed"
	LogoutNothing  = "nothing_to_remove"
	LogoutReplaced = "replaced"
)

// sameStoredLogin reports whether cur, read now, holds the login old held
// when it was read: the same OAuth login, refreshed meanwhile or not, or
// the same API key.
func (s *Store) sameStoredLogin(ctx context.Context, cur, old *Profile) bool {
	if cur.Kind != old.Kind {
		return false
	}
	if cur.Kind != KindAPIKey {
		return sameLogin(cur, old)
	}
	if cur.Secret == old.Secret && cur.APIKey == old.APIKey {
		return true
	}
	// The same key may be sealed now and was plaintext then (a pre-0.8
	// file the first write moved over), or sealed afresh: compare the keys.
	a, errA := s.Secrets(ctx, cur)
	b, errB := s.Secrets(ctx, old)
	return errA == nil && errB == nil && a.APIKey != "" && a.APIKey == b.APIKey
}

// RemoveLogin deletes profile name when it still holds the login it held as
// read (old; nil when there was none), and says what it found: removed,
// nothing to remove, or replaced, when another login was saved under name
// since: that one is kept. The active profile moves as RemoveProfile moves
// it.
func (s *Store) RemoveLogin(ctx context.Context, name string, old *Profile) (string, *File, error) {
	outcome := LogoutNothing
	f, err := s.Update(ctx, func(f *File) error {
		cur := f.Profiles[name]
		switch {
		case cur == nil:
			return errNoChange
		case old == nil || !s.sameStoredLogin(ctx, cur, old):
			outcome = LogoutReplaced
			return errNoChange
		}
		outcome = LogoutRemoved
		removeFrom(f, name)
		return nil
	})
	return outcome, f, err
}

func removeFrom(f *File, name string) {
	delete(f.Profiles, name)
	if f.ActiveProfile == name {
		f.ActiveProfile = DefaultProfile
		if names := f.ProfileNames(); len(names) > 0 {
			f.ActiveProfile = names[0]
		}
	}
}

// DeleteLogins deletes the whole file, and the pre-0.8 file it replaces, as
// Delete does, when it holds only the logins it held as read (old): logins
// saved since, under a new name or replacing a read one, are kept in it,
// the rest removed, and their names returned. old is nil when there was no
// file; unreadable says the read failed, and the file is then deleted only
// if it still cannot be read. Everything is decided and done under the
// file's lock, the pre-0.8 file's removal included. That keeping covers
// the v2 file, which 0.8 and later share; a pre-0.8 file is deleted as it
// is, with whatever a pre-0.8 release wrote to it meanwhile.
func (s *Store) DeleteLogins(ctx context.Context, old *File, unreadable bool) (deleted bool, kept []string, err error) {
	type outcome struct {
		deleted bool
		kept    []string
	}
	res, err := withLock(ctx, s.Path, func() (outcome, error) {
		var o outcome
		cur, rerr := readStateFile(s.Path)
		switch {
		case rerr != nil && !unreadable:
			// Readable when read, broken now: not this logout's to delete.
			return o, rerr
		case rerr != nil:
			if err := os.Remove(s.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return o, localIO(err, "deleting "+s.Path)
			}
			o.deleted = true
		case cur != nil:
			for name, p := range cur.Profiles {
				if old != nil && old.Profiles[name] != nil && s.sameStoredLogin(ctx, p, old.Profiles[name]) {
					removeFrom(cur, name)
				} else {
					o.kept = append(o.kept, name)
				}
			}
			if len(o.kept) > 0 {
				slices.Sort(o.kept)
				return o, s.write(ctx, cur)
			}
			if err := os.Remove(s.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return o, localIO(err, "deleting "+s.Path)
			}
			o.deleted = true
		}
		// Without a v2 file now, what was read came from the pre-0.8 one,
		// if anything: it goes too, canceled or not once the v2 file is
		// gone. Its lock is taken within this one, as Update does.
		legacy := legacyPath(s.Path)
		if legacy == "" || (!o.deleted && old == nil && !unreadable) {
			return o, nil
		}
		lctx := ctx
		if o.deleted {
			c, cancel := committed(ctx)
			defer cancel()
			lctx = c
		}
		gone, err := removeUnderLock(lctx, legacy)
		o.deleted = o.deleted || gone
		return o, err
	})
	return res.deleted, res.kept, err
}

// Delete removes the whole file, and the pre-0.8 file it replaces, and
// reports whether there was anything to delete.
func (s *Store) Delete(ctx context.Context) (bool, error) {
	deleted, err := removeUnderLock(ctx, s.Path)
	if err != nil {
		return false, err
	}
	if legacy := legacyPath(s.Path); legacy != "" {
		// Once the v2 file is gone, its pre-0.8 copy goes too, canceled or
		// not, so a logout never leaves a login behind. While nothing has
		// been removed, a cancellation still stops the logout here.
		lctx := ctx
		if deleted {
			cleanup, cancel := committed(ctx)
			defer cancel()
			lctx = cleanup
		}
		gone, err := removeUnderLock(lctx, legacy)
		if err != nil {
			return false, err
		}
		deleted = deleted || gone
	}
	return deleted, nil
}

// MaskSecret shows enough of a credential to tell two apart and not enough
// to use one: msy_abcd…wxyz.
func MaskSecret(secret string) string {
	if len(secret) <= 12 {
		return secret[:min(2, len(secret))] + "…"
	}
	return secret[:8] + "…" + secret[len(secret)-4:]
}
