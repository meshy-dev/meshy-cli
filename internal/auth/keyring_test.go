package auth

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf16"
)

func TestSealOpenRoundTrip(t *testing.T) {
	getenv, dir := testEnv(t)
	k := &Keyring{Getenv: getenv}
	a, err := k.Seal(t.Context(), dir, "msy_secret_value")
	if err != nil {
		t.Fatal(err)
	}
	b, err := k.Seal(t.Context(), dir, "msy_secret_value")
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Error("two seals of one value are equal; each needs a fresh IV")
	}
	if !strings.HasPrefix(a, "v1.file.") || strings.Contains(a, "msy_secret_value") {
		t.Errorf("sealed = %q, want v1.file.<ciphertext>", a)
	}
	// A new keyring reads the key from the store, not from its cache.
	got, err := (&Keyring{Getenv: getenv}).Open(t.Context(), dir, a)
	if err != nil || got != "msy_secret_value" {
		t.Fatalf("Open = %q, %v", got, err)
	}
}

func TestFileKeyIsPrivateAndReused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no POSIX modes")
	}
	getenv, dir := testEnv(t)
	if _, err := (&Keyring{Getenv: getenv}).Seal(t.Context(), dir, "x"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(fileKeyPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("master.key mode = %v, want 0600", info.Mode().Perm())
	}
	before, _ := os.ReadFile(fileKeyPath(dir))
	if _, err := (&Keyring{Getenv: getenv}).Seal(t.Context(), dir, "y"); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(fileKeyPath(dir)); string(after) != string(before) {
		t.Error("a later seal replaced master.key")
	}
}

func TestOpenRefusesWhatItCannotOpen(t *testing.T) {
	getenv, dir := testEnv(t)
	k := &Keyring{Getenv: getenv}
	sealed, err := k.Seal(t.Context(), dir, "msy_secret_value")
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(sealed, ".")
	raw, _ := base64.StdEncoding.DecodeString(parts[2])
	raw[len(raw)-20] ^= 0xff
	otherEnv, otherDir := testEnv(t)
	cases := map[string]struct {
		k      *Keyring
		dir    string
		sealed string
	}{
		"tampered":       {k, dir, parts[0] + "." + parts[1] + "." + base64.StdEncoding.EncodeToString(raw)},
		"other key":      {&Keyring{Getenv: otherEnv}, otherDir, sealed},
		"no key at all":  {k, t.TempDir(), sealed},
		"other version":  {k, dir, "v9.file.AAAA"},
		"unknown store":  {k, dir, "v1.vault.AAAA"},
		"no payload":     {k, dir, "v1.file."},
		"short payload":  {k, dir, "v1.file.AAAA"},
		"not base64":     {k, dir, "v1.file.%%%%"},
		"extra segments": {k, dir, sealed + ".x"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := c.k.Open(t.Context(), c.dir, c.sealed)
			if _, ok := errors.AsType[*UnreadableError](err); !ok {
				t.Fatalf("Open = %q, %v; want an *UnreadableError", got, err)
			}
		})
	}
}

func TestCorruptMasterKeyIsUnreadable(t *testing.T) {
	getenv, dir := testEnv(t)
	sealed, err := (&Keyring{Getenv: getenv}).Seal(t.Context(), dir, "x")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileKeyPath(dir), []byte("c2hvcnQ="), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = (&Keyring{Getenv: getenv}).Open(t.Context(), dir, sealed)
	if u, ok := errors.AsType[*UnreadableError](err); !ok || !strings.Contains(u.Detail, "corrupt") {
		t.Fatalf("Open = %v, want an unreadable error naming the corrupt key", err)
	}
}

func TestPlatformKeyStore(t *testing.T) {
	none := mapEnv(nil)
	cases := []struct {
		getenv func(string) string
		goos   string
		want   KeyStore
	}{
		{none, "darwin", StoreKeychain},
		{none, "windows", StoreDPAPI},
		{mapEnv(map[string]string{"DBUS_SESSION_BUS_ADDRESS": "unix:path=/run/user/1000/bus"}), "linux", StoreSecretService},
		{none, "linux", StoreFile}, // no session bus, no Secret Service
		{none, "freebsd", StoreFile},
		{mapEnv(map[string]string{"MESHY_KEYRING": " FILE "}), "darwin", StoreFile},
		{mapEnv(map[string]string{"MESHY_KEYRING": "file"}), "windows", StoreFile},
	}
	for _, c := range cases {
		if got := PlatformKeyStore(c.getenv, c.goos); got != c.want {
			t.Errorf("PlatformKeyStore(%s) = %s, want %s", c.goos, got, c.want)
		}
	}
}

// A HOME without a keychain (CI, sandboxes) must fall back to the key file
// without asking the Keychain to store: that raises a dialog, not an error.
func TestKeychainWithoutDefaultKeychainUsesTheFile(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS only")
	}
	if os.Getenv("MESHY_TEST_OS_KEYRING") != "1" {
		t.Skip("set MESHY_TEST_OS_KEYRING=1 to call this machine's security tool")
	}
	t.Setenv("HOME", t.TempDir())
	getenv, dir := testEnv(t, "MESHY_KEYRING", "")
	sealed, err := (&Keyring{Getenv: getenv}).Seal(t.Context(), dir, "x")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(sealed, "v1.file.") {
		t.Fatalf("sealed = %q, want the file key", sealed)
	}
}

// An existing master.key wins over the OS store for new seals, so a profile
// sealed after a fallback keeps using the same key.
func TestExistingFileKeyWinsOverTheOSStore(t *testing.T) {
	getenv, dir := testEnv(t)
	if _, err := (&Keyring{Getenv: getenv}).Seal(t.Context(), dir, "x"); err != nil {
		t.Fatal(err)
	}
	osEnv := func(k string) string {
		if k == KeyringEnv {
			return ""
		}
		return getenv(k)
	}
	sealed, err := (&Keyring{Getenv: osEnv}).Seal(t.Context(), dir, "y")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(sealed, "v1.file.") {
		t.Fatalf("sealed = %q, want the existing file key", sealed)
	}
}

// A canceled command stops a key store helper and gets the cancellation
// back, not an error that would send the key to master.key instead.
func TestRunReportsCancellation(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := run(canceled, exe, []string{"-test.run=^$"}, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("run with a canceled context = %v, want context.Canceled", err)
	}
	if _, _, err := run(t.Context(), exe, []string{"-test.run=^$"}, ""); err != nil {
		t.Fatalf("run = %v", err)
	}
}

// osKeyringEnv opts a test into this machine's real key store, under a
// throwaway service name it removes afterwards.
func osKeyringEnv(t *testing.T) (getenv func(string) string, dir string) {
	t.Helper()
	if os.Getenv("MESHY_TEST_OS_KEYRING") != "1" {
		t.Skip("set MESHY_TEST_OS_KEYRING=1 to use this machine's key store")
	}
	getenv, dir = testEnv(t, "MESHY_KEYRING", "", "DBUS_SESSION_BUS_ADDRESS", os.Getenv("DBUS_SESSION_BUS_ADDRESS"))
	service := getenv(KeyringServiceEnv)
	t.Cleanup(func() {
		switch PlatformKeyStore(getenv, runtime.GOOS) {
		case StoreKeychain:
			_ = exec.Command(security, "delete-generic-password", "-s", service, "-a", account).Run()
		case StoreSecretService:
			_ = exec.Command("secret-tool", "clear", "service", service, "account", account).Run()
		}
	})
	return getenv, dir
}

func TestOSKeyStoreSealsAndOpens(t *testing.T) {
	getenv, dir := osKeyringEnv(t)
	sealed, err := (&Keyring{Getenv: getenv}).Seal(t.Context(), dir, "msy_os_store")
	if err != nil {
		t.Fatal(err)
	}
	want := PlatformKeyStore(getenv, runtime.GOOS)
	if !strings.HasPrefix(sealed, "v1."+string(want)+".") {
		t.Fatalf("sealed = %q, want the %s store", sealed, want)
	}
	if _, err := os.Stat(fileKeyPath(dir)); err == nil {
		t.Error("master.key was created although the OS store took the key")
	}
	got, err := (&Keyring{Getenv: getenv}).Open(t.Context(), dir, sealed)
	if err != nil || got != "msy_os_store" {
		t.Fatalf("Open = %q, %v", got, err)
	}
}

// Storing a key where another process stored one a moment earlier keeps
// that one, or what the other process sealed could not be opened again.
func TestOSKeyStoreKeepsAKeyStoredMeanwhile(t *testing.T) {
	getenv, dir := osKeyringEnv(t)
	store := PlatformKeyStore(getenv, runtime.GOOS)
	if store == StoreSecretService {
		t.Skip("secret-tool store always replaces the item")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	first := []byte("0123456789abcdef0123456789abcdef")
	second := []byte("fedcba9876543210fedcba9876543210")
	b := backends[store]
	if err := b.set(t.Context(), dir, first, getenv); err != nil {
		t.Fatal(err)
	}
	if err := b.set(t.Context(), dir, second, getenv); err != nil {
		t.Fatalf("second set: %v", err)
	}
	got, err := b.get(t.Context(), dir, getenv)
	if err != nil || string(got) != string(first) {
		t.Fatalf("%s holds %q, %v; want the first key", store, got, err)
	}
}

// The DPAPI blob this CLI writes is the one Windows PowerShell's
// ProtectedData (what the 0.x releases run) writes, both ways.
func TestDPAPIMatchesPowerShell(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows only")
	}
	_, dir := osKeyringEnv(t)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	key := []byte("0123456789abcdef0123456789abcdef")

	// Go protects, PowerShell unprotects.
	if err := (dpapiStore{}).set(t.Context(), dir, key, nil); err != nil {
		t.Fatal(err)
	}
	blob, err := os.ReadFile(dpapiKeyPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if got := powershellDPAPI(t, "Unprotect", string(blob)); got != base64.StdEncoding.EncodeToString(key) {
		t.Fatalf("PowerShell unprotected %q, want the key", got)
	}

	// PowerShell protects, Go unprotects.
	other := filepath.Join(t.TempDir(), "meshy")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dpapiKeyPath(other), []byte(powershellDPAPI(t, "Protect", base64.StdEncoding.EncodeToString(key))), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := (dpapiStore{}).get(t.Context(), other, nil)
	if err != nil || string(got) != string(key) {
		t.Fatalf("get = %q, %v; want the key", got, err)
	}
}

// powershellDPAPI is the 0.x releases' DPAPI call, verbatim.
func powershellDPAPI(t *testing.T, direction, input string) string {
	t.Helper()
	script := strings.Join([]string{
		"$ErrorActionPreference = 'Stop'",
		"Add-Type -AssemblyName System.Security",
		"$bytes = [Convert]::FromBase64String([Console]::In.ReadToEnd().Trim())",
		"$out = [Security.Cryptography.ProtectedData]::" + direction + "($bytes, $null, 'CurrentUser')",
		"[Console]::Out.Write([Convert]::ToBase64String($out))",
	}, "; ")
	var u []byte
	for _, c := range utf16.Encode([]rune(script)) {
		u = binary.LittleEndian.AppendUint16(u, c)
	}
	c := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-EncodedCommand", base64.StdEncoding.EncodeToString(u))
	c.Stdin = strings.NewReader(input)
	out, err := c.Output()
	if err != nil {
		t.Fatalf("powershell %s: %v", direction, err)
	}
	return strings.TrimSpace(string(out))
}
