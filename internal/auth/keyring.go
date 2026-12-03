package auth

// Sealing for the credential store. Secrets on disk are AES-256-GCM
// ciphertext under one 32-byte master key, and the master key lives in the
// OS credential store, exactly where the 0.x releases keep it, so either can
// open what the other sealed:
//
//   - macOS: the login Keychain, through /usr/bin/security. Going through
//     that binary keeps the item's trusted application the same for both
//     releases, so neither raises a "wants to use your keychain" prompt.
//   - Windows: DPAPI (current user, no extra entropy); the protected key sits
//     next to the credentials file in master.key.dpapi, base64-encoded, as
//     Windows PowerShell's ProtectedData writes it.
//   - Linux: the Secret Service (GNOME Keyring, KWallet, ...) through
//     secret-tool, when a session bus is present.
//
// When the OS store is missing, locked or refuses the write (CI, containers,
// SSH sessions, sandboxes), or MESHY_KEYRING=file, the key goes to a 0600
// master.key file instead, and once that file exists every later seal uses
// it. Each sealed value names the store that holds its key
// (v1.<store>.<base64 iv|ciphertext|tag>), so a profile sealed under one
// store stays readable after another one takes over.

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

// KeyStore names where a master key is kept. The names are part of every
// sealed value.
type KeyStore string

// Key stores.
const (
	StoreKeychain      KeyStore = "keychain"
	StoreDPAPI         KeyStore = "dpapi"
	StoreSecretService KeyStore = "secret-service"
	StoreFile          KeyStore = "file"
)

// Environment variables of the key stores.
const (
	// KeyringEnv set to "file" keeps the master key in master.key.
	KeyringEnv = "MESHY_KEYRING"
	// KeyringServiceEnv overrides the Keychain service and Secret Service
	// attribute; tests use it to stay off the real item.
	KeyringServiceEnv = "MESHY_KEYRING_SERVICE"
)

const (
	keyBytes   = 32
	ivBytes    = 12
	tagBytes   = 16
	sealPrefix = "v1"
	account    = "master-key"
	// A locked keychain may prompt, and waiting longer on a prompt helps
	// nobody.
	storeTimeout = 5 * time.Second
)

var stores = []KeyStore{StoreKeychain, StoreDPAPI, StoreSecretService, StoreFile}

func serviceName(getenv func(string) string) string {
	if s := strings.TrimSpace(getenv(KeyringServiceEnv)); s != "" {
		return s
	}
	return "meshy-cli"
}

func fileKeyPath(dir string) string  { return filepath.Join(dir, "master.key") }
func dpapiKeyPath(dir string) string { return filepath.Join(dir, "master.key.dpapi") }

// errStoreUnavailable is returned by a store that cannot be used on this
// machine at all, as opposed to one that holds no key yet.
var errStoreUnavailable = errors.New("not available on this machine")

// keyBackend reads and writes the master key of one store. get returns nil
// and no error when the store holds no key yet.
type keyBackend interface {
	get(ctx context.Context, dir string, getenv func(string) string) ([]byte, error)
	set(ctx context.Context, dir string, key []byte, getenv func(string) string) error
}

var backends = map[KeyStore]keyBackend{
	StoreKeychain:      keychain{},
	StoreDPAPI:         dpapiStore{},
	StoreSecretService: secretService{},
	StoreFile:          fileStore{},
}

func decodeKey(text, where string) ([]byte, error) {
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(text))
	if err != nil || len(key) != keyBytes {
		return nil, fmt.Errorf("the master key in %s is corrupt", where)
	}
	return key, nil
}

// run runs a key store's helper binary with stdin, bounded by storeTimeout
// and stopped when ctx is canceled; a canceled ctx is returned as such.
func run(ctx context.Context, name string, args []string, stdin string) (stdout string, stderr string, err error) {
	bounded, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	c := exec.CommandContext(bounded, name, args...)
	c.Stdin = strings.NewReader(stdin)
	var out, errOut bytes.Buffer
	c.Stdout, c.Stderr = &out, &errOut
	err = c.Run()
	switch {
	case ctx.Err() != nil:
		err = ctx.Err()
	case bounded.Err() != nil:
		err = fmt.Errorf("%s did not answer within %s", name, storeTimeout)
	}
	return out.String(), errOut.String(), err
}

func exitCode(err error) int {
	if e, ok := errors.AsType[*exec.ExitError](err); ok {
		return e.ExitCode()
	}
	return -1
}

func missingBinary(err error) bool {
	return errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist)
}

const security = "/usr/bin/security"

// Exit statuses of `security`: "The specified item could not be found in
// the keychain" and "The specified item already exists in the keychain".
const (
	securityNotFound  = 44
	securityDuplicate = 45
)

type keychain struct{}

func (keychain) get(ctx context.Context, _ string, getenv func(string) string) ([]byte, error) {
	out, stderr, err := run(ctx, security, []string{"find-generic-password", "-s", serviceName(getenv), "-a", account, "-w"}, "")
	switch {
	case err == nil:
		return decodeKey(out, "the keychain")
	case exitCode(err) == securityNotFound:
		return nil, nil
	case missingBinary(err):
		return nil, fmt.Errorf("%s: %w", security, errStoreUnavailable)
	}
	return nil, fmt.Errorf("%w: %s", err, firstLine(stderr))
}

func (keychain) set(ctx context.Context, _ string, key []byte, getenv func(string) string) error {
	// Without a default keychain (a HOME that is not the user's own: CI,
	// sandboxes, test harnesses) macOS answers an add with a "A keychain
	// cannot be found" dialog rather than an error, so ask first; the query
	// itself never prompts.
	if _, _, err := run(ctx, security, []string{"default-keychain"}, ""); err != nil {
		if ctx.Err() != nil {
			return err
		}
		return fmt.Errorf("no default keychain: %w", errStoreUnavailable)
	}
	// `security -i` reads the command from stdin, so the key never appears
	// in a process listing. The caller reads the key back rather than
	// trusting the exit status.
	// No -U (which 0.x passes): set runs only after a lookup found no key,
	// and a key another process added since must not be replaced, or what
	// that process sealed with it could not be opened again. The add then
	// fails with exit 45 and the read-back returns that key instead.
	cmd := fmt.Sprintf("add-generic-password -s %s -a %s -w %s\n", serviceName(getenv), account, base64.StdEncoding.EncodeToString(key))
	_, stderr, err := run(ctx, security, []string{"-i"}, cmd)
	if err != nil && exitCode(err) != securityDuplicate {
		return fmt.Errorf("%w: %s", err, firstLine(stderr))
	}
	return nil
}

type secretService struct{}

func (secretService) get(ctx context.Context, _ string, getenv func(string) string) ([]byte, error) {
	out, stderr, err := run(ctx, "secret-tool", []string{"lookup", "service", serviceName(getenv), "account", account}, "")
	switch {
	case err == nil:
		if strings.TrimSpace(out) == "" {
			return nil, nil
		}
		return decodeKey(out, "the Secret Service")
	case missingBinary(err):
		return nil, fmt.Errorf("secret-tool: %w", errStoreUnavailable)
	case exitCode(err) == 1 && strings.TrimSpace(stderr) == "":
		// secret-tool exits 1 with nothing on stderr when the item is absent.
		return nil, nil
	}
	return nil, fmt.Errorf("%w: %s", err, firstLine(stderr))
}

func (secretService) set(ctx context.Context, _ string, key []byte, getenv func(string) string) error {
	_, stderr, err := run(ctx, "secret-tool", []string{"store", "--label=Meshy CLI", "service", serviceName(getenv), "account", account}, base64.StdEncoding.EncodeToString(key))
	if missingBinary(err) {
		return fmt.Errorf("secret-tool: %w", errStoreUnavailable)
	}
	if err != nil {
		return fmt.Errorf("%w: %s", err, firstLine(stderr))
	}
	return nil
}

type dpapiStore struct{}

func (dpapiStore) get(_ context.Context, dir string, _ func(string) string) ([]byte, error) {
	blob, err := os.ReadFile(dpapiKeyPath(dir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sealed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(blob)))
	if err != nil {
		return nil, fmt.Errorf("the master key in %s is corrupt", dpapiKeyPath(dir))
	}
	key, err := dpapiUnprotect(sealed)
	if err != nil {
		return nil, err
	}
	if len(key) != keyBytes {
		return nil, fmt.Errorf("the master key in %s is corrupt", dpapiKeyPath(dir))
	}
	return key, nil
}

func (dpapiStore) set(_ context.Context, dir string, key []byte, _ func(string) string) error {
	sealed, err := dpapiProtect(key)
	if err != nil {
		return err
	}
	// Another process wrote one first: the read-back uses that key.
	err = writeNewFile(dpapiKeyPath(dir), base64.StdEncoding.EncodeToString(sealed))
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	return err
}

// writeNewFile creates file with 0600, failing with fs.ErrExist rather than
// replacing one another process wrote first.
func writeNewFile(file, content string) error {
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.WriteString(content)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return werr
}

type fileStore struct{}

func (fileStore) get(_ context.Context, dir string, _ func(string) string) ([]byte, error) {
	b, err := os.ReadFile(fileKeyPath(dir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeKey(string(b), fileKeyPath(dir))
}

func (fileStore) set(_ context.Context, dir string, key []byte, _ func(string) string) error {
	err := writeNewFile(fileKeyPath(dir), base64.StdEncoding.EncodeToString(key))
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	return err
}

// PlatformKeyStore is the OS store for goos, or the file when there is none
// or MESHY_KEYRING=file.
func PlatformKeyStore(getenv func(string) string, goos string) KeyStore {
	switch {
	case strings.EqualFold(strings.TrimSpace(getenv(KeyringEnv)), "file"):
		return StoreFile
	case goos == "darwin":
		return StoreKeychain
	case goos == "windows":
		return StoreDPAPI
	case goos == "linux" && getenv("DBUS_SESSION_BUS_ADDRESS") != "":
		return StoreSecretService
	}
	return StoreFile
}

// Keyring seals and opens the secrets of the credential files in one
// process. It caches the master keys it has read, so a store is asked at
// most once per key per process.
type Keyring struct {
	Getenv func(string) string
	// Log receives why an OS store was passed over for the key file.
	Log *slog.Logger

	mu    sync.Mutex
	cache map[string][]byte
}

func (k *Keyring) logger() *slog.Logger {
	if k.Log != nil {
		return k.Log
	}
	return slog.New(slog.DiscardHandler)
}

func (k *Keyring) readKey(ctx context.Context, store KeyStore, dir string) ([]byte, error) {
	id := string(store) + ":" + serviceName(k.Getenv)
	if store == StoreFile || store == StoreDPAPI {
		id = string(store) + ":" + dir
	}
	k.mu.Lock()
	hit := k.cache[id]
	k.mu.Unlock()
	if hit != nil {
		return hit, nil
	}
	key, err := backends[store].get(ctx, dir, k.Getenv)
	if err != nil || key == nil {
		return nil, err
	}
	k.mu.Lock()
	if k.cache == nil {
		k.cache = map[string][]byte{}
	}
	k.cache[id] = key
	k.mu.Unlock()
	return key, nil
}

// sealingKey is the key a new seal uses, created on first use. A key is
// only stored where none is found, and it is read back after creation, so
// the value used is the value stored. The Keychain, DPAPI and file stores
// also keep a key another process stored at the same moment; secret-tool
// has no way to refuse, so the Secret Service replaces it, as in 0.x.
func (k *Keyring) sealingKey(ctx context.Context, dir string) (KeyStore, []byte, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, err
	}
	preferred := PlatformKeyStore(k.Getenv, runtime.GOOS)
	if _, err := os.Stat(fileKeyPath(dir)); err == nil {
		preferred = StoreFile
	}
	if preferred != StoreFile {
		key, err := k.createKey(ctx, preferred, dir)
		if err == nil {
			return preferred, key, nil
		}
		if ctx.Err() != nil {
			// Canceled, not unusable: falling back would still write.
			return "", nil, ctx.Err()
		}
		k.logger().Debug("OS key store unavailable for the credentials key; using the key file",
			"store", string(preferred), "file", fileKeyPath(dir), "reason", err.Error())
	}
	key, err := k.createKey(ctx, StoreFile, dir)
	if err != nil {
		return "", nil, fmt.Errorf("could not create %s: %w", fileKeyPath(dir), err)
	}
	return StoreFile, key, nil
}

func (k *Keyring) createKey(ctx context.Context, store KeyStore, dir string) ([]byte, error) {
	if key, err := k.readKey(ctx, store, dir); err != nil || key != nil {
		return key, err
	}
	fresh := make([]byte, keyBytes)
	if _, err := rand.Read(fresh); err != nil {
		return nil, err
	}
	if err := backends[store].set(ctx, dir, fresh, k.Getenv); err != nil {
		return nil, err
	}
	key, err := k.readKey(ctx, store, dir)
	if err == nil && key == nil {
		err = errors.New("the key did not read back after it was stored")
	}
	return key, err
}

// Seal encrypts plaintext for the credentials file in dir.
func (k *Keyring) Seal(ctx context.Context, dir, plaintext string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	store, key, err := k.sealingKey(ctx, dir)
	if err != nil {
		return "", err
	}
	gcm, err := newGCM(key)
	if err != nil {
		return "", err
	}
	iv := make([]byte, ivBytes)
	if _, err := rand.Read(iv); err != nil {
		return "", err
	}
	payload := gcm.Seal(iv, iv, []byte(plaintext), nil)
	return sealPrefix + "." + string(store) + "." + base64.StdEncoding.EncodeToString(payload), nil
}

// SealedIn is the key store a value from Seal names, or "" when the value
// is not one.
func SealedIn(sealed string) KeyStore {
	parts := strings.Split(sealed, ".")
	if len(parts) != 3 || parts[0] != sealPrefix || !slices.Contains(stores, KeyStore(parts[1])) {
		return ""
	}
	return KeyStore(parts[1])
}

// Open decrypts a value from Seal. Every failure (an unknown format, a key
// that is gone or cannot be read, a value that does not decrypt) is an
// *UnreadableError, except a canceled ctx, which is returned as such.
func (k *Keyring) Open(ctx context.Context, dir, sealed string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	parts := strings.Split(sealed, ".")
	if len(parts) != 3 || parts[0] != sealPrefix || !slices.Contains(stores, KeyStore(parts[1])) || parts[2] == "" {
		return "", &UnreadableError{Detail: "the sealed value has an unknown format"}
	}
	store := KeyStore(parts[1])
	key, err := k.readKey(ctx, store, dir)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", &UnreadableError{Detail: fmt.Sprintf("the %s key could not be read (%s)", store, firstLine(err.Error())), Err: err}
	}
	if key == nil {
		return "", &UnreadableError{Detail: fmt.Sprintf("its %s key is gone", store)}
	}
	raw, err := base64.StdEncoding.DecodeString(parts[2])
	if err != nil || len(raw) < ivBytes+tagBytes {
		return "", &UnreadableError{Detail: fmt.Sprintf("it does not match the %s key", store)}
	}
	gcm, err := newGCM(key)
	if err != nil {
		return "", &UnreadableError{Detail: fmt.Sprintf("its %s key is unusable", store), Err: err}
	}
	plain, err := gcm.Open(nil, raw[:ivBytes], raw[ivBytes:], nil)
	if err != nil {
		return "", &UnreadableError{Detail: fmt.Sprintf("it does not match the %s key", store)}
	}
	return string(plain), nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// UnreadableError is a stored secret this process cannot open: its key is
// missing or locked, or the value was not sealed under it.
type UnreadableError struct {
	Detail string
	Err    error
}

func (e *UnreadableError) Error() string {
	return "the stored login cannot be read: " + e.Detail
}

func (e *UnreadableError) Unwrap() error { return e.Err }

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
