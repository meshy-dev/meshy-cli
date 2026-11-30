package auth

import (
	"crypto/rand"
	"encoding/hex"
	"maps"
	"path/filepath"
	"testing"
)

// testEnv is a getenv for one test: its own configuration directory, the
// file key (never this machine's key store) and a throwaway key store
// service name, plus kv.
func testEnv(t *testing.T, kv ...string) (getenv func(string) string, dir string) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "meshy")
	env := map[string]string{
		"MESHY_CONFIG_DIR":      dir,
		"MESHY_KEYRING":         "file",
		"MESHY_KEYRING_SERVICE": testService(t),
	}
	for i := 0; i+1 < len(kv); i += 2 {
		env[kv[i]] = kv[i+1]
	}
	return mapEnv(env), dir
}

func mapEnv(env map[string]string) func(string) string {
	env = maps.Clone(env)
	return func(k string) string { return env[k] }
}

func testService(t *testing.T) string {
	t.Helper()
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return "meshy-cli-test-" + hex.EncodeToString(b)
}

func testStore(t *testing.T, getenv func(string) string, baseURL string) *Store {
	t.Helper()
	path, err := CredentialsPath(getenv, baseURL)
	if err != nil {
		t.Fatal(err)
	}
	return &Store{Path: path, Keyring: &Keyring{Getenv: getenv}}
}
