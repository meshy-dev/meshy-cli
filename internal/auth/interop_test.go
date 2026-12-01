package auth

// Interoperability with the credential store of the 0.x releases.
//
// testdata/ts-0.8.8 holds files written by meshy-cli 0.8.8's own store
// (testdata/ts/write.mjs, with MESHY_KEYRING=file) from the fake values in
// testdata/ts/profiles.json. To regenerate them:
//
//	npm install --prefix "$TMP/ts" --ignore-scripts meshy-cli@0.8.8
//	cd internal/auth/testdata/ts
//	for f in credentials.v2.json credentials.v2.dev.json; do
//	  MESHY_KEYRING=file node write.mjs "$TMP/ts/node_modules/meshy-cli" ../ts-0.8.8/$f
//	done
//	rm -r ../ts-0.8.8/locks
//
// The tests that run 0.8.8 itself need Node and MESHY_TEST_TS_CLI set to an
// installed meshy-cli package directory; with MESHY_TEST_OS_KEYRING=1 they
// also go through this machine's key store (Keychain, DPAPI).

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

type specFile struct {
	ActiveProfile string                    `json:"active_profile"`
	Profiles      map[string]map[string]any `json:"profiles"`
}

func loadSpec(t *testing.T) map[string]specFile {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "ts", "profiles.json"))
	if err != nil {
		t.Fatal(err)
	}
	var spec map[string]specFile
	if err := json.Unmarshal(b, &spec); err != nil {
		t.Fatal(err)
	}
	return spec
}

// asSpec is a credentials file as this CLI reads it, in the shape of
// profiles.json: every profile with its secrets opened, without the sealed
// value and its hint.
func asSpec(t *testing.T, s *Store) specFile {
	t.Helper()
	f, err := s.Read()
	if err != nil || f == nil {
		t.Fatalf("Read %s = %v, %v", s.Path, f, err)
	}
	out := specFile{ActiveProfile: f.ActiveProfile, Profiles: map[string]map[string]any{}}
	for name, p := range f.Profiles {
		secrets, err := s.Secrets(t.Context(), p)
		if err != nil {
			t.Fatalf("Secrets(%s): %v", name, err)
		}
		opened := *p
		opened.Secret, opened.Hint = "", ""
		opened.APIKey, opened.AccessToken, opened.RefreshToken = secrets.APIKey, secrets.AccessToken, secrets.RefreshToken
		out.Profiles[name] = normalize(t, opened)
	}
	return out
}

func normalize(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func sameSpec(t *testing.T, what string, got, want specFile) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		g, _ := json.MarshalIndent(got, "", "  ")
		w, _ := json.MarshalIndent(want, "", "  ")
		t.Errorf("%s:\ngot  %s\nwant %s", what, g, w)
	}
}

// writeWithGo stores the profiles of one spec file with this CLI.
func writeWithGo(t *testing.T, s *Store, spec specFile) {
	t.Helper()
	for name, fields := range spec.Profiles {
		b, _ := json.Marshal(fields)
		var p Profile
		if err := json.Unmarshal(b, &p); err != nil {
			t.Fatal(err)
		}
		if _, err := s.SaveProfile(t.Context(), name, p); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Update(t.Context(), func(f *File) error { f.ActiveProfile = spec.ActiveProfile; return nil }); err != nil {
		t.Fatal(err)
	}
}

// fixtureDir copies testdata/ts-0.8.8 into a configuration directory of its
// own.
func fixtureDir(t *testing.T) (getenv func(string) string, dir string) {
	t.Helper()
	getenv, dir = testEnv(t)
	if err := os.CopyFS(dir, os.DirFS(filepath.Join("testdata", "ts-0.8.8"))); err != nil {
		t.Fatal(err)
	}
	return getenv, dir
}

func TestReadsFilesWrittenBy088(t *testing.T) {
	getenv, dir := fixtureDir(t)
	for file, want := range loadSpec(t) {
		s := &Store{Path: filepath.Join(dir, file), Keyring: &Keyring{Getenv: getenv}}
		sameSpec(t, file, asSpec(t, s), want)
	}

	// The OAuth profile of the production file is on the China site.
	if got, err := NewResolver(getenv, "work", "").BaseURL(); err != nil || got != "https://api.meshy.cn/openapi/v2" {
		t.Errorf("BaseURL of --profile work = %q, %v", got, err)
	}
	cred, err := NewResolver(getenv, "", "").Resolve(t.Context(), "https://api-staging.example.com/openapi/v2")
	if err != nil || cred.Source != SourceFile || cred.Profile != "staging" || cred.Kind != KindOAuth || cred.Subject != "user_fixture_dev" {
		t.Errorf("Resolve against staging = %+v, %v", cred, err)
	}
}

// Writing a 0.8.8 file leaves the profiles it did not touch sealed exactly
// as 0.8.8 sealed them.
func TestWritingKeeps088Profiles(t *testing.T) {
	getenv, dir := fixtureDir(t)
	s := &Store{Path: filepath.Join(dir, "credentials.v2.json"), Keyring: &Keyring{Getenv: getenv}}
	before, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveProfile(t.Context(), "go", Profile{Kind: KindAPIKey, APIKey: "msy_written_by_go_000000"}); err != nil {
		t.Fatal(err)
	}
	after, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	for name, p := range before.Profiles {
		if got := normalize(t, after.Profiles[name]); !reflect.DeepEqual(got, normalize(t, p)) {
			t.Errorf("profile %s changed:\ngot  %v\nwant %v", name, got, normalize(t, p))
		}
	}
}

// tsPackage is the meshy-cli 0.x package MESHY_TEST_TS_CLI names.
func tsPackage(t *testing.T) string {
	t.Helper()
	pkg := os.Getenv("MESHY_TEST_TS_CLI")
	if pkg == "" {
		t.Skip("set MESHY_TEST_TS_CLI to an installed meshy-cli 0.8 package directory to run it against this CLI")
	}
	if _, err := os.Stat(filepath.Join(pkg, "dist", "internal", "credentials.js")); err != nil {
		t.Fatalf("MESHY_TEST_TS_CLI is not a meshy-cli 0.8 package: %v", err)
	}
	return pkg
}

// node runs a script under testdata/ts, or the 0.x CLI itself, with the
// key store settings of getenv and none of this process's MESHY_ or DSH_
// variables.
func node(t *testing.T, getenv func(string) string, extra []string, args ...string) string {
	t.Helper()
	out, err := runNode(getenv, extra, args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func runNode(getenv func(string) string, extra []string, args ...string) (string, error) {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "MESHY_") && !strings.HasPrefix(kv, "DSH_") {
			env = append(env, kv)
		}
	}
	for _, k := range []string{KeyringEnv, KeyringServiceEnv} {
		env = append(env, k+"="+getenv(k))
	}
	c := exec.Command("node", args...)
	c.Env = append(env, extra...)
	var stderr strings.Builder
	c.Stderr = &stderr
	out, err := c.Output()
	if err != nil {
		return "", fmt.Errorf("node %v: %w\n%s%s", args, err, out, stderr.String())
	}
	return string(out), nil
}

func script(name string) string { return filepath.Join("testdata", "ts", name) }

func TestInterop088(t *testing.T) {
	pkg := tsPackage(t)
	spec := loadSpec(t)
	for _, keyStore := range []string{"file key", "OS key store"} {
		t.Run(keyStore, func(t *testing.T) {
			setup := func(t *testing.T) (func(string) string, string, KeyStore) {
				if keyStore == "file key" {
					getenv, dir := testEnv(t)
					return getenv, dir, StoreFile
				}
				getenv, dir := osKeyringEnv(t)
				return getenv, dir, PlatformKeyStore(getenv, runtime.GOOS)
			}

			t.Run("0.8.8 writes, Go reads", func(t *testing.T) {
				getenv, dir, store := setup(t)
				for file, want := range spec {
					path := filepath.Join(dir, file)
					node(t, getenv, nil, script("write.mjs"), pkg, path)
					s := &Store{Path: path, Keyring: &Keyring{Getenv: getenv}}
					sameSpec(t, file, asSpec(t, s), want)
					assertSealedUnder(t, s, store)
				}
			})

			t.Run("Go writes, 0.8.8 reads", func(t *testing.T) {
				getenv, dir, store := setup(t)
				for file, want := range spec {
					s := &Store{Path: filepath.Join(dir, file), Keyring: &Keyring{Getenv: getenv}}
					writeWithGo(t, s, want)
					assertSealedUnder(t, s, store)
					var got specFile
					if err := json.Unmarshal([]byte(node(t, getenv, nil, script("read.mjs"), pkg, s.Path)), &got); err != nil {
						t.Fatal(err)
					}
					sameSpec(t, file, got, want)
				}
			})
		})
	}
}

func assertSealedUnder(t *testing.T, s *Store, want KeyStore) {
	t.Helper()
	f, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	for name, p := range f.Profiles {
		if !strings.HasPrefix(p.Secret, "v1."+string(want)+".") {
			t.Errorf("%s: profile %s is sealed as %.20q, want the %s store", filepath.Base(s.Path), name, p.Secret, want)
		}
	}
}

// 0.8.8's own `auth status` shows the login this CLI stored.
func TestInterop088AuthStatus(t *testing.T) {
	pkg := tsPackage(t)
	getenv, dir := testEnv(t)
	s := testStore(t, getenv, "")
	if _, err := s.SaveProfile(t.Context(), "default", Profile{Kind: KindAPIKey, APIKey: "msy_stored_by_go_0000000"}); err != nil {
		t.Fatal(err)
	}
	out := node(t, getenv, []string{"MESHY_CONFIG_DIR=" + dir},
		filepath.Join(pkg, "dist", "index.js"), "auth", "status", "--offline", "--show-token", "--format", "json", "--no-update-check")
	var env struct {
		Result struct {
			Authenticated bool   `json:"authenticated"`
			Source        string `json:"source"`
			Token         string `json:"token"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !env.Result.Authenticated || env.Result.Source != "file" || env.Result.Token != "msy_stored_by_go_0000000" {
		t.Errorf("0.8.8 auth status = %+v\n%s", env.Result, out)
	}
}

// 0.8.8 and this CLI writing one file at once lose nothing: they take the
// same lock.
func TestInterop088ConcurrentWriters(t *testing.T) {
	pkg := tsPackage(t)
	getenv, dir := testEnv(t)
	path := filepath.Join(dir, "credentials.v2.json")
	// 0.8.8 rewrites the spec's two profiles of the production file, again
	// and again, while Go keeps adding profiles of its own.
	done := make(chan error, 1)
	go func() {
		var err error
		for range 5 {
			if _, err = runNode(getenv, nil, script("write.mjs"), pkg, path); err != nil {
				break
			}
		}
		done <- err
	}()
	var saved []string
	for running := true; running; {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			running = false
		default:
			name := fmt.Sprintf("go%03d", len(saved))
			s := &Store{Path: path, Keyring: &Keyring{Getenv: getenv}}
			if _, err := s.SaveProfile(t.Context(), name, Profile{Kind: KindAPIKey, APIKey: "msy_" + name + "_000000000000000"}); err != nil {
				t.Fatal(err)
			}
			saved = append(saved, name)
			// Leave 0.8.8, which polls a held lock every 25ms, a gap to take it.
			time.Sleep(10 * time.Millisecond)
		}
	}
	got := asSpec(t, &Store{Path: path, Keyring: &Keyring{Getenv: getenv}})
	for _, name := range append(saved, "default", "work") {
		if _, ok := got.Profiles[name]; !ok {
			t.Errorf("profile %s was lost (%d Go writes in all)", name, len(saved))
		}
	}
	t.Logf("%d Go writes ran while 0.8.8 wrote 5 times", len(saved))
}

// holdWithNode runs a testdata/ts script that takes something and prints
// ready once it has; closing its stdin makes it let go and exit.
func holdWithNode(t *testing.T, ready string, args ...string) (letGo func()) {
	t.Helper()
	holder := exec.Command("node", args...)
	stdin, err := holder.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := holder.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	letGo = func() {
		stdin.Close()
		_ = holder.Wait()
	}
	t.Cleanup(letGo)
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != ready+"\n" {
		t.Fatalf("node %v said %q, %v", args, line, err)
	}
	return letGo
}

// A lock 0.8.8 holds makes this CLI wait: both take the same lock file.
func TestInterop088HoldsTheSameLock(t *testing.T) {
	pkg := tsPackage(t)
	getenv, dir := testEnv(t)
	path := filepath.Join(dir, "credentials.v2.json")
	letGo := holdWithNode(t, "locked", script("hold-lock.mjs"), pkg, path)

	done := make(chan error, 1)
	go func() {
		s := &Store{Path: path, Keyring: &Keyring{Getenv: getenv}}
		_, err := s.SaveProfile(t.Context(), "default", Profile{Kind: KindAPIKey, APIKey: "msy_waited_for_088_000000"})
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("Go wrote while 0.8.8 held the lock (err %v)", err)
	case <-time.After(300 * time.Millisecond):
	}
	letGo() // 0.8.8 releases the lock
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// A 0.x process reading the file does not stop this CLI from replacing it
// (on Windows, Node opens files with delete sharing).
func TestInterop088ReaderDoesNotBlockAWrite(t *testing.T) {
	tsPackage(t)
	getenv, _ := testEnv(t)
	s := testStore(t, getenv, "")
	if _, err := s.SaveProfile(t.Context(), "a", Profile{Kind: KindAPIKey, APIKey: "msy_a_0000000000000000"}); err != nil {
		t.Fatal(err)
	}
	holdWithNode(t, "open", script("hold-open.mjs"), s.Path)
	if _, err := s.SaveProfile(t.Context(), "b", Profile{Kind: KindAPIKey, APIKey: "msy_b_0000000000000000"}); err != nil {
		t.Fatalf("writing while Node has the file open: %v", err)
	}
}

// After this CLI moves a pre-0.8 file, 0.8.8 reads the moved login from the
// v2 file.
func TestInterop088ReadsMovedLegacyLogin(t *testing.T) {
	pkg := tsPackage(t)
	getenv, _ := testEnv(t)
	s := testStore(t, getenv, "")
	writeFile(t, legacyPath(s.Path), `{"auth_version":1,"active_profile":"old","profiles":{"old":{"kind":"api_key","api_key":"msy_legacy_plain_0000000"}}}`)
	if _, err := s.SaveProfile(t.Context(), "new", Profile{Kind: KindAPIKey, APIKey: "msy_new_key_000000000000"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(legacyPath(s.Path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the legacy file is still there (err %v)", err)
	}
	var got specFile
	if err := json.Unmarshal([]byte(node(t, getenv, nil, script("read.mjs"), pkg, s.Path)), &got); err != nil {
		t.Fatal(err)
	}
	if got.Profiles["old"]["api_key"] != "msy_legacy_plain_0000000" || got.Profiles["new"]["api_key"] != "msy_new_key_000000000000" {
		t.Errorf("0.8.8 read %+v", got)
	}
}

// 0.8.8's own parser reads the white-space cases as the table says.
func TestInterop088EnvFileParser(t *testing.T) {
	pkg := tsPackage(t)
	texts := make([]string, len(envFileUnicodeCases))
	for i, c := range envFileUnicodeCases {
		texts[i] = c.text
	}
	in, _ := json.Marshal(texts)
	c := exec.Command("node", script("envparse.mjs"), pkg)
	c.Stdin = strings.NewReader(string(in))
	out, err := c.Output()
	if err != nil {
		t.Fatalf("node envparse.mjs: %v", err)
	}
	var got []struct {
		Key  string `json:"key"`
		Code string `json:"code"`
	}
	if err := json.Unmarshal(out, &got); err != nil || len(got) != len(texts) {
		t.Fatalf("0.8.8 answered %s (%v)", out, err)
	}
	for i, want := range envFileUnicodeCases {
		if got[i].Key != want.key || got[i].Code != string(want.code) {
			t.Errorf("%q: 0.8.8 gives key %q code %q; the table says key %q code %q", want.text, got[i].Key, got[i].Code, want.key, want.code)
		}
	}
}

// A login this CLI marked as needing a new one (its refresh refused with
// invalid_grant) has no token left for 0.8.8 either: 0.8.8 reports it as
// not signed in and sends nothing, the token endpoint included, instead of
// retrying the refused refresh token on every command.
func TestInterop088StopsOnAMarkedLogin(t *testing.T) {
	pkg := tsPackage(t)
	fx := newOAuthFixture(t)
	fx.save(t, DefaultProfile, fx.srv.Mint("at_unknown"), "rt_unknown")
	fx.clock.Advance(10 * time.Minute)
	if _, err := fx.resolve(t.Context()); err == nil {
		t.Fatal("the refused refresh did not fail")
	}
	before, _, _, _, _ := fx.srv.Counts()

	env := []string{
		"MESHY_CONFIG_DIR=" + filepath.Dir(fx.store.Path),
		"MESHY_BASE_URL_V1=" + fx.srv.URL + "/openapi/v1",
		"MESHY_BASE_URL_V2=" + fx.srv.BaseURL(),
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"auth", "status", "--offline"}, `"authenticated": false`},
		{[]string{"balance"}, "No credentials found"},
	} {
		// runNode reports a failed run with its output.
		_, err := runNode(fx.getenv, env, append([]string{filepath.Join(pkg, "dist", "index.js")}, append(c.args, "--format", "json", "--no-update-check")...)...)
		if err == nil || !strings.Contains(err.Error(), "exit status 3") || !strings.Contains(err.Error(), c.want) {
			t.Errorf("0.8.8 %v: %v; want exit 3 and %s", c.args, err, c.want)
		}
	}
	if after, _, _, _, calls := fx.srv.Counts(); after != before || calls != 0 {
		t.Errorf("0.8.8 sent %d refresh requests and %d API calls; want none", after-before, calls)
	}
}
