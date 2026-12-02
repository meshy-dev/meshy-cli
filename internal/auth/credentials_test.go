package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

func TestCredentialsPath(t *testing.T) {
	getenv, dir := testEnv(t)
	cases := map[string]struct {
		baseURL string
		want    string
	}{
		"default is production":        {"", "credentials.v2.json"},
		"global host":                  {"https://api.meshy.ai/openapi/v2", "credentials.v2.json"},
		"China host is production too": {"https://api.meshy.cn/openapi/v2", "credentials.v2.json"},
		"default port and case":        {"https://API.meshy.ai:443/openapi/v2", "credentials.v2.json"},
		"staging":                      {"https://api-staging.example.com/openapi/v2", "credentials.v2.dev.json"},
		"other port":                   {"https://api.meshy.ai:8443/openapi/v2", "credentials.v2.dev.json"},
		"unparseable":                  {"http://[::1", "credentials.v2.dev.json"},
		"no scheme":                    {"api.meshy.ai", "credentials.v2.dev.json"},
		"scheme-relative":              {"//api.meshy.ai/openapi/v2", "credentials.v2.dev.json"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := CredentialsPath(getenv, c.baseURL)
			if err != nil || got != filepath.Join(dir, c.want) {
				t.Errorf("CredentialsPath(%q) = %q, %v; want %s", c.baseURL, got, err, c.want)
			}
		})
	}
	explicit := filepath.Join(t.TempDir(), "mine.json")
	getenv, _ = testEnv(t, CredentialsPathEnv, explicit)
	if got, _ := CredentialsPath(getenv, "https://api-staging.example.com"); got != explicit {
		t.Errorf("with %s, CredentialsPath = %q, want %q", CredentialsPathEnv, got, explicit)
	}
}

func TestReadMissingIsNotLoggedIn(t *testing.T) {
	getenv, _ := testEnv(t)
	f, err := testStore(t, getenv, "").Read()
	if f != nil || err != nil {
		t.Fatalf("Read = %v, %v; want nil, nil", f, err)
	}
}

func TestReadInvalidFileIsLocalIO(t *testing.T) {
	cases := map[string]string{
		"not JSON":           "{",
		"not an object":      "[]",
		"no profiles":        `{"auth_version": 2}`,
		"profiles not a map": `{"profiles": []}`,
		"profile not a map":  `{"profiles": {"default": "msy_x"}}`,
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			getenv, _ := testEnv(t)
			s := testStore(t, getenv, "")
			writeFile(t, s.Path, content)
			_, err := s.Read()
			if e, ok := errors.AsType[*output.Error](err); !ok || e.Code != output.CodeLocalIO || !strings.Contains(e.Message, s.Path) {
				t.Fatalf("Read = %v; want a local_io error naming the file", err)
			}
		})
	}
}

func TestSaveSealsSecretsAndReadsBack(t *testing.T) {
	getenv, _ := testEnv(t)
	s := testStore(t, getenv, "")
	_, err := s.SaveProfile(t.Context(), "work", Profile{Kind: KindOAuth, AccessToken: "eyJ.access.token", RefreshToken: "msy_rt_refresh", ExpiresAt: 1764464400000})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(s.Path)
	if err != nil {
		t.Fatal(err)
	}
	var version struct {
		AuthVersion int `json:"auth_version"`
	}
	if err := json.Unmarshal(raw, &version); err != nil || version.AuthVersion != 2 {
		t.Errorf("auth_version on disk = %d (%v), want 2", version.AuthVersion, err)
	}
	for _, secret := range []string{"eyJ.access.token", "msy_rt_refresh", "access_token", "refresh_token"} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("the file holds %q in the clear:\n%s", secret, raw)
		}
	}
	if runtime.GOOS != "windows" {
		if info, _ := os.Stat(s.Path); info.Mode().Perm() != 0o600 {
			t.Errorf("credentials file mode = %v, want 0600", info.Mode().Perm())
		}
	}
	f, err := (&Store{Path: s.Path, Keyring: &Keyring{Getenv: getenv}}).Read()
	if err != nil {
		t.Fatal(err)
	}
	p := f.Profiles["work"]
	if f.ActiveProfile != "work" || p.Hint != "eyJ.acce…oken" || p.CreatedAt == 0 || p.ExpiresAt != 1764464400000 {
		t.Errorf("read back active=%q profile=%+v", f.ActiveProfile, p)
	}
	secrets, err := s.Secrets(t.Context(), p)
	if err != nil || secrets != (Secrets{AccessToken: "eyJ.access.token", RefreshToken: "msy_rt_refresh"}) {
		t.Errorf("Secrets = %+v, %v", secrets, err)
	}
}

// A field this version does not know (written by a newer 0.x) survives a
// rewrite of the file.
func TestRewriteKeepsUnknownFields(t *testing.T) {
	getenv, _ := testEnv(t)
	s := testStore(t, getenv, "")
	writeFile(t, s.Path, `{"auth_version":2,"active_profile":"old","profiles":{"old":{"kind":"api_key","api_key":"msy_old_key_0000000000","future":{"a":[1,2]},"hint":"stale"}}}`)
	if _, err := s.SaveProfile(t.Context(), "new", Profile{Kind: KindAPIKey, APIKey: "msy_new_key_0000000000"}); err != nil {
		t.Fatal(err)
	}
	var onDisk struct {
		Profiles map[string]map[string]json.RawMessage `json:"profiles"`
	}
	raw, _ := os.ReadFile(s.Path)
	if err := json.Unmarshal(raw, &onDisk); err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	if err := json.Compact(&got, onDisk.Profiles["old"]["future"]); err != nil || got.String() != `{"a":[1,2]}` {
		t.Errorf("unknown field after rewrite = %s (%v), want {\"a\":[1,2]}", got.String(), err)
	}
	f, _ := s.Read()
	if secrets, err := s.Secrets(t.Context(), f.Profiles["old"]); err != nil || secrets.APIKey != "msy_old_key_0000000000" {
		t.Errorf("old profile Secrets = %+v, %v", secrets, err)
	}
}

// The pre-0.8 plaintext file is read while the v2 file does not exist, and
// the first write moves its profiles into the v2 file, sealed, and deletes it.
func TestLegacyFileMovesOnFirstWrite(t *testing.T) {
	for _, baseURL := range []string{"", "https://api-staging.example.com/openapi/v2"} {
		t.Run(fmt.Sprintf("base %q", baseURL), func(t *testing.T) {
			getenv, _ := testEnv(t)
			s := testStore(t, getenv, baseURL)
			legacy := legacyPath(s.Path)
			writeFile(t, legacy, `{"auth_version":1,"active_profile":"work","profiles":{"work":{"kind":"oauth","access_token":"eyJ.legacy.token","refresh_token":"msy_rt_legacy","expires_at":1}}}`)

			f, err := s.Read()
			if err != nil || f == nil || f.ActiveProfile != "work" {
				t.Fatalf("Read before the move = %+v, %v", f, err)
			}
			if secrets, _ := s.Secrets(t.Context(), f.Profiles["work"]); secrets.RefreshToken != "msy_rt_legacy" {
				t.Fatalf("legacy Secrets = %+v", secrets)
			}

			if _, err := s.SaveProfile(t.Context(), "key", Profile{Kind: KindAPIKey, APIKey: "msy_new_key_0000000000"}); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(legacy); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the legacy file is still there after the first write (err %v)", err)
			}
			raw, _ := os.ReadFile(s.Path)
			if strings.Contains(string(raw), "msy_rt_legacy") {
				t.Errorf("the moved profile is in the clear:\n%s", raw)
			}
			f, _ = s.Read()
			if secrets, err := s.Secrets(t.Context(), f.Profiles["work"]); err != nil || secrets.RefreshToken != "msy_rt_legacy" || secrets.AccessToken != "eyJ.legacy.token" {
				t.Errorf("moved Secrets = %+v, %v", secrets, err)
			}
		})
	}
}

// A named file has no legacy file.
func TestExplicitPathHasNoLegacyFile(t *testing.T) {
	dir := t.TempDir()
	getenv, _ := testEnv(t, CredentialsPathEnv, filepath.Join(dir, "mine.json"))
	writeFile(t, filepath.Join(dir, "credentials.json"), `{"profiles":{"default":{"kind":"api_key","api_key":"msy_legacy"}}}`)
	if f, err := testStore(t, getenv, "").Read(); f != nil || err != nil {
		t.Fatalf("Read = %+v, %v; want nothing", f, err)
	}
}

func TestRemoveProfile(t *testing.T) {
	getenv, _ := testEnv(t)
	s := testStore(t, getenv, "")

	// Nothing to remove leaves no file behind.
	if removed, _, err := s.RemoveProfile(t.Context(), "default"); removed || err != nil {
		t.Fatalf("RemoveProfile on no file = %v, %v", removed, err)
	}
	if _, err := os.Stat(s.Path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("removing nothing created %s", s.Path)
	}

	for _, name := range []string{"b", "c", "a"} {
		if _, err := s.SaveProfile(t.Context(), name, Profile{Kind: KindAPIKey, APIKey: "msy_" + name + "_000000000000"}); err != nil {
			t.Fatal(err)
		}
	}
	removed, f, err := s.RemoveProfile(t.Context(), "a")
	if !removed || err != nil {
		t.Fatalf("RemoveProfile(active) = %v, %v", removed, err)
	}
	if f.ActiveProfile != "b" || len(f.Profiles) != 2 {
		t.Errorf("after removing the active profile: active=%q profiles=%v; want b and two left", f.ActiveProfile, f.ProfileNames())
	}
	if f, _ := s.Read(); f.ActiveProfile != "b" {
		t.Errorf("on disk active = %q, want b", f.ActiveProfile)
	}
}

func TestDeleteRemovesBothFiles(t *testing.T) {
	getenv, _ := testEnv(t)
	s := testStore(t, getenv, "")
	if deleted, err := s.Delete(t.Context()); deleted || err != nil {
		t.Fatalf("Delete on nothing = %v, %v", deleted, err)
	}
	writeFile(t, s.Path, `{"profiles":{}}`)
	writeFile(t, legacyPath(s.Path), `{"profiles":{}}`)
	if deleted, err := s.Delete(t.Context()); !deleted || err != nil {
		t.Fatalf("Delete = %v, %v", deleted, err)
	}
	for _, f := range []string{s.Path, legacyPath(s.Path)} {
		if _, err := os.Stat(f); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s survived Delete", f)
		}
	}
}

// Writers that run at once all land: the lock serializes their
// read-modify-write.
func TestConcurrentSavesAllLand(t *testing.T) {
	getenv, _ := testEnv(t)
	path := testStore(t, getenv, "").Path
	const n = 12
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := range n {
		wg.Go(func() {
			// Each writer is its own store and keyring, as separate
			// processes are.
			s := &Store{Path: path, Keyring: &Keyring{Getenv: getenv}}
			_, err := s.SaveProfile(t.Context(), fmt.Sprintf("p%02d", i), Profile{Kind: KindAPIKey, APIKey: fmt.Sprintf("msy_key_%02d_0000000000", i)})
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	s := testStore(t, getenv, "")
	f, err := s.Read()
	if err != nil || len(f.Profiles) != n {
		t.Fatalf("after %d concurrent saves: %v profiles, %v", n, f.ProfileNames(), err)
	}
	for name, p := range f.Profiles {
		if secrets, err := s.Secrets(t.Context(), p); err != nil || !strings.HasPrefix(secrets.APIKey, "msy_key_"+name[1:]) {
			t.Errorf("profile %s: %+v, %v", name, secrets, err)
		}
	}
}

func TestLockWaitsForItsHolder(t *testing.T) {
	getenv, _ := testEnv(t)
	s := testStore(t, getenv, "")
	release, err := lockFile(t.Context(), s.Path)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := s.SaveProfile(t.Context(), "default", Profile{Kind: KindAPIKey, APIKey: "msy_waited_0000000000"})
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("SaveProfile finished while another holder had the lock (err %v)", err)
	case <-time.After(150 * time.Millisecond):
	}
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(lockPathFor(s.Path)); !errors.Is(err, os.ErrNotExist) {
		t.Error("the lock file is still there after release")
	}
}

func TestStaleLockIsBroken(t *testing.T) {
	getenv, _ := testEnv(t)
	s := testStore(t, getenv, "")
	lock := lockPathFor(s.Path)
	writeFile(t, lock, "")
	old := time.Now().Add(-2 * lockStale)
	if err := os.Chtimes(lock, old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveProfile(t.Context(), "default", Profile{Kind: KindAPIKey, APIKey: "msy_stale_0000000000"}); err != nil {
		t.Fatalf("SaveProfile with a stale lock: %v", err)
	}
}

// A writer replaces the file while a reader has it open. On Windows that
// takes a POSIX-semantics rename and readers that share delete access.
func TestRenameOverAnOpenReader(t *testing.T) {
	getenv, _ := testEnv(t)
	s := testStore(t, getenv, "")
	if _, err := s.SaveProfile(t.Context(), "a", Profile{Kind: KindAPIKey, APIKey: "msy_a_0000000000000000"}); err != nil {
		t.Fatal(err)
	}
	reader, err := openShared(s.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if _, err := s.SaveProfile(t.Context(), "b", Profile{Kind: KindAPIKey, APIKey: "msy_b_0000000000000000"}); err != nil {
		t.Fatalf("writing while a reader has the file open: %v", err)
	}
}

// A command canceled before it changes the file changes nothing: no file
// is created, no profile removed, nothing deleted.
func TestCanceledChangesNothing(t *testing.T) {
	getenv, dir := testEnv(t)
	s := testStore(t, getenv, "")
	canceled, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err := s.SaveProfile(canceled, "default", Profile{Kind: KindAPIKey, APIKey: "msy_canceled_000000000"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("SaveProfile with a canceled context = %v, want context.Canceled", err)
	}
	for _, f := range []string{s.Path, fileKeyPath(dir)} {
		if _, err := os.Stat(f); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("a canceled save created %s", f)
		}
	}

	if _, err := s.SaveProfile(t.Context(), "default", Profile{Kind: KindAPIKey, APIKey: "msy_kept_000000000000"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RemoveProfile(canceled, "default"); !errors.Is(err, context.Canceled) {
		t.Errorf("RemoveProfile with a canceled context = %v, want context.Canceled", err)
	}
	if _, err := s.Delete(canceled); !errors.Is(err, context.Canceled) {
		t.Errorf("Delete with a canceled context = %v, want context.Canceled", err)
	}
	if f, err := s.Read(); err != nil || f.Profiles["default"] == nil {
		t.Errorf("after canceled changes: %v, %v; want the profile still there", f, err)
	}

	// Canceled while the change is being made, after the lock was taken.
	during, cancelDuring := context.WithCancel(t.Context())
	_, err := s.Update(during, func(f *File) error {
		cancelDuring()
		delete(f.Profiles, "default")
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Update canceled midway = %v, want context.Canceled", err)
	}
	if f, err := s.Read(); err != nil || f.Profiles["default"] == nil {
		t.Errorf("after an Update canceled midway: %v, %v; want the profile still there", f, err)
	}
}

// A logout that has removed nothing yet stops on Ctrl-C while it waits for
// the pre-0.8 file's lock, and leaves that file in place.
func TestDeleteOfALegacyFileStopsOnCancel(t *testing.T) {
	getenv, _ := testEnv(t)
	s := testStore(t, getenv, "")
	legacy := legacyPath(s.Path)
	writeFile(t, legacy, `{"profiles":{"old":{"kind":"api_key","api_key":"msy_legacy_0000000000"}}}`)
	release, err := lockFile(t.Context(), legacy)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := s.Delete(ctx)
		done <- err
	}()
	time.Sleep(100 * time.Millisecond) // let Delete reach the held lock
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Delete canceled while waiting = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Delete kept waiting after it was canceled")
	}
	if _, err := os.Stat(legacy); err != nil {
		t.Errorf("the legacy file is gone after a canceled logout: %v", err)
	}
}

// A leftover lock that cannot be removed is waited on like a held one: the
// wait ends on cancellation instead of spinning.
func TestUnremovableStaleLockEndsOnCancel(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory the test user cannot write")
	}
	getenv, _ := testEnv(t)
	s := testStore(t, getenv, "")
	lock := lockPathFor(s.Path)
	writeFile(t, lock, "")
	old := time.Now().Add(-2 * lockStale)
	if err := os.Chtimes(lock, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(lock), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Dir(lock), 0o700) })

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := lockFile(ctx, s.Path)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("lockFile = %v, want the context's deadline", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("lockFile kept spinning on a stale lock it cannot remove")
	}
}

func TestMaskSecret(t *testing.T) {
	cases := map[string]string{
		"msy_abcdefghijklmnop": "msy_abcd…mnop",
		"msy_short":            "ms…",
		"x":                    "x…",
		"":                     "…",
	}
	for in, want := range cases {
		if got := MaskSecret(in); got != want {
			t.Errorf("MaskSecret(%q) = %q, want %q", in, got, want)
		}
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A logout of the whole file removes only the logins it read (and so could
// revoke); a login saved after that read stays, however the read went.
func TestDeleteLoginsKeepsWhatItDidNotRead(t *testing.T) {
	const corrupt = `{"profiles":`
	legacyKey := `{"auth_version":1,"active_profile":"default","profiles":{"default":{"kind":"api_key","api_key":"msy_legacy_key_0000000"}}}`
	cases := map[string]struct {
		before      func(t *testing.T, s *Store) // the file as the logout reads it
		after       func(t *testing.T, s *Store) // what another process does next
		wantDeleted bool
		wantKept    []string
	}{
		"no file, then a new login": {
			func(*testing.T, *Store) {},
			func(t *testing.T, s *Store) { save(t, s, "new", "msy_new_key_000000000") },
			false, []string{"new"},
		},
		"unreadable, then a new login in its place": {
			func(t *testing.T, s *Store) { writeFile(t, s.Path, corrupt) },
			func(t *testing.T, s *Store) {
				if err := os.Remove(s.Path); err != nil {
					t.Fatal(err)
				}
				save(t, s, "new", "msy_new_key_000000000")
			},
			false, []string{"new"},
		},
		"unreadable, and still": {
			func(t *testing.T, s *Store) { writeFile(t, s.Path, corrupt) },
			func(*testing.T, *Store) {},
			true, nil,
		},
		"read from the pre-0.8 file": {
			func(t *testing.T, s *Store) { writeFile(t, legacyPath(s.Path), legacyKey) },
			func(*testing.T, *Store) {},
			true, nil,
		},
		"a pre-0.8 key the first write moved over, and a new login": {
			func(t *testing.T, s *Store) { writeFile(t, legacyPath(s.Path), legacyKey) },
			func(t *testing.T, s *Store) { save(t, s, "fresh", "msy_fresh_key_00000000") },
			false, []string{"fresh"},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			getenv, _ := testEnv(t)
			s := testStore(t, getenv, "")
			c.before(t, s)
			read, readErr := s.Read()
			c.after(t, s)
			deleted, kept, err := s.DeleteLogins(t.Context(), read, readErr != nil)
			if err != nil || deleted != c.wantDeleted || !slices.Equal(kept, c.wantKept) {
				t.Fatalf("DeleteLogins = %v, %v, %v; want deleted %v, kept %v", deleted, kept, err, c.wantDeleted, c.wantKept)
			}
			f, err := s.Read()
			if err != nil {
				t.Fatal(err)
			}
			if got := f.ProfileNames(); !slices.Equal(got, append([]string{}, c.wantKept...)) {
				t.Errorf("profiles left %v, want %v", got, c.wantKept)
			}
			if _, err := os.Stat(legacyPath(s.Path)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the pre-0.8 file is still there (err %v)", err)
			}
		})
	}
}

func save(t *testing.T, s *Store, name, key string) {
	t.Helper()
	if _, err := s.SaveProfile(t.Context(), name, Profile{Kind: KindAPIKey, APIKey: key}); err != nil {
		t.Fatal(err)
	}
}
