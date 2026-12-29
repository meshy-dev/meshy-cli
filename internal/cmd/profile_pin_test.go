package cmd

import (
	"bytes"
	"io"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/auth"
	"github.com/meshy-dev/meshy-cli/internal/catalog/live"
	"github.com/meshy-dev/meshy-cli/internal/exec"
)

// The commands a run prints to read its task on (result.next, a wait
// recovery, the list a create whose outcome is unknown is looked for in)
// read it with the profile the run used, also when that was the active
// one and another account's login became active while it ran, and on the
// API base MESHY_BASE_URL_V2 chose: run as printed in a shell without the
// variable, they read the task as the account that created it, on its site.
func TestPrintedCommandsKeepTheRunsProfile(t *testing.T) {
	const (
		mine   = "Bearer at_login-1" // the active login the run starts with
		theirs = "Bearer at_login-3" // another account's, made active during the run
		pinned = " --profile work"
	)
	cases := map[string]struct {
		args []string
		// answer answers the run's requests; the first one also makes
		// another account's profile active.
		answer func(w http.ResponseWriter, r *http.Request)
		code   int
		// printed are the envelope's fields that hold a command.
		printed []string
	}{
		"create --wait --timeout 0, whose one read fails": {
			args: []string{"rigging", "create", "--model-url", "https://assets.test/m.glb", "--wait", "--timeout", "0"},
			answer: func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					w.WriteHeader(http.StatusAccepted)
					io.WriteString(w, task("PENDING", 0, ""))
					return
				}
				w.WriteHeader(http.StatusServiceUnavailable)
				io.WriteString(w, `{"type":"server_error","code":"unavailable","message":"try later"}`)
			},
			code:    1,
			printed: []string{"error.recovery.command", "result.next.get", "result.next.wait", "result.next.stream"},
		},
		"create --wait that times out": {
			args: []string{"rigging", "create", "--model-url", "https://assets.test/m.glb", "--wait", "--timeout", "0"},
			answer: func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					w.WriteHeader(http.StatusAccepted)
				}
				io.WriteString(w, task("PENDING", 0, ""))
			},
			code:    8,
			printed: []string{"error.recovery.command", "result.next.get", "result.next.wait", "result.next.stream"},
		},
		"tasks wait that times out": {
			args:    []string{"tasks", "wait", taskID, "--timeout", "0"},
			answer:  func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, task("IN_PROGRESS", 40, "")) },
			code:    8,
			printed: []string{"error.recovery.command", "result.next.get", "result.next.wait", "result.next.stream"},
		},
		"tasks stream that drops": {
			args: []string{"tasks", "stream", taskID},
			answer: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, sse("message", task("IN_PROGRESS", 40, "")))
			},
			code:    7,
			printed: []string{"error.recovery.command", "result.next.get", "result.next.wait", "result.next.stream"},
		},
		"a create whose outcome is unknown": {
			args: []string{"rigging", "create", "--model-url", "https://assets.test/m.glb"},
			answer: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusBadGateway)
			},
			code:    10,
			printed: []string{"error.recovery.command"},
		},
		"a make whose outcome is unknown": {
			args: []string{"make", "a lovely baby husky"},
			answer: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusBadGateway)
			},
			code:    10,
			printed: []string{"error.recovery.command"},
		},
		"a meshy api POST whose outcome is unknown": {
			args: []string{"api", "POST", "/v2/rigging", "--data", `{"model_url":"https://assets.test/m.glb"}`},
			answer: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusBadGateway)
			},
			code:    10,
			printed: []string{"error.recovery.command"},
		},
		"a download of a task still running": {
			args:    []string{"download", taskID, "-o", "out"},
			answer:  func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, task("IN_PROGRESS", 40, "")) },
			code:    8,
			printed: []string{"error.recovery.command"},
		},
		"a delete of a running task": {
			args: []string{"tasks", "delete", taskID},
			answer: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusConflict)
				io.WriteString(w, `{"type":"conflict","code":"task_running","message":"the task is running"}`)
			},
			code:    14,
			printed: []string{"error.recovery.command"},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			var e authEnv
			var mu sync.Mutex
			var auths []string
			running := true // the run under test; then the printed commands
			var switchOnce sync.Once
			a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				auths = append(auths, r.Header.Get("Authorization"))
				first := running
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				if first {
					// A login of another account, which makes its profile
					// active, while the run's own login stays.
					switchOnce.Do(func() { oauthLogin(r.Context(), t, e, "other", "login-3", "user-2") })
					c.answer(w, r)
					return
				}
				switch {
				case strings.HasSuffix(r.URL.Path, "/stream"):
					w.Header().Set("Content-Type", "text/event-stream")
					io.WriteString(w, sse("message", task("SUCCEEDED", 100, "")))
				case r.URL.Path == "/openapi/v2/tasks":
					io.WriteString(w, `{"data":[],"has_more":false}`)
				default:
					io.WriteString(w, task("SUCCEEDED", 100, ""))
				}
			})
			e = newAuthEnv(t)
			e["MESHY_BASE_URL_V2"] = a.srv.URL + "/openapi/v2"
			oauthLogin(t.Context(), t, e, "work", "login-1", "user-1")
			r, env := e.run(t, c.args...)
			if r.code != c.code {
				t.Fatalf("exit %d, want %d\n%s", r.code, c.code, r.stdout)
			}
			mu.Lock()
			if slices.ContainsFunc(auths, func(s string) bool { return s != mine }) {
				t.Errorf("the run sent %v, want its own login alone", auths)
			}
			running, auths = false, nil
			mu.Unlock()
			// Without the variable, as in another shell: a command that did
			// not name the base would read the production credentials file,
			// which holds no profile 'work', and send nothing.
			elsewhere := maps.Clone(e)
			delete(elsewhere, "MESHY_BASE_URL_V2")
			site := " --base-url-v2 " + e["MESHY_BASE_URL_V2"]
			for _, path := range c.printed {
				command, _ := field(env, path).(string)
				if !strings.HasSuffix(command, pinned) || !strings.Contains(command, site+" ") {
					t.Errorf("%s = %q, want %q in it and %q at its end", path, command, site, pinned)
					continue
				}
				words := strings.Fields(command)
				if words[0] != rootName {
					t.Fatalf("%s = %q is not a meshy command", path, command)
				}
				rerun, _ := elsewhere.run(t, words[1:]...)
				if rerun.code != 0 {
					t.Errorf("%s: exit %d\n%s", command, rerun.code, rerun.stdout)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if len(auths) == 0 || slices.ContainsFunc(auths, func(s string) bool { return s != mine }) {
				t.Errorf("the printed commands sent %v, want the run's login alone (not %s)", auths, theirs)
			}
		})
	}
}

// The commands a run prints carry the API base a variable or --base-url-v2
// chose (MESHY_BASE_URL_V2, MESHY_REGION): run in a shell without the
// variable, they read the task on its own site, not another site's 404. A
// base the stored login's region, a host app or the default chose needs no
// flag: the printed command chooses it again.
func TestPrintedCommandsKeepTheSiteAVariableChose(t *testing.T) {
	const (
		key     = "msy_test_key"
		cn      = "https://api.meshy.cn/openapi/v2"
		staging = "https://api.staging.test/openapi/v2"
	)
	cases := map[string]struct {
		env   map[string]string
		args  []string
		unset string // the variable the printed command runs without
		// stored is a key of the China site stored as profile work, the
		// active one.
		stored  bool
		host    string // where the task is
		printed string // what the wait command adds to "meshy tasks wait <id>"
	}{
		"MESHY_REGION": {env: map[string]string{"MESHY_API_KEY": key, "MESHY_REGION": "cn"}, unset: "MESHY_REGION",
			host: "api.meshy.cn", printed: " --base-url-v2 " + cn},
		"MESHY_BASE_URL_V2": {env: map[string]string{"MESHY_API_KEY": key, "MESHY_BASE_URL_V2": staging}, unset: "MESHY_BASE_URL_V2",
			host: "api.staging.test", printed: " --base-url-v2 " + staging},
		"--base-url-v2, over MESHY_BASE_URL_V2": {env: map[string]string{"MESHY_API_KEY": key, "MESHY_BASE_URL_V2": staging}, args: []string{"--base-url-v2", cn},
			unset: "MESHY_BASE_URL_V2", host: "api.meshy.cn", printed: " --base-url-v2 " + cn},
		"the stored login's region": {stored: true, host: "api.meshy.cn", printed: " --profile work"},
		"a host app's region":       {env: map[string]string{"DSH_MESHY_CREDENTIAL": key, "DSH_MESHY_REGION": "cn"}, host: "api.meshy.cn"},
		"the default":               {env: map[string]string{"MESHY_API_KEY": key}, host: "api.meshy.ai"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex
			var hosts []string
			saved := newExecutor
			t.Cleanup(func() { newExecutor = saved })
			newExecutor = func(inv *Invocation) *exec.Executor {
				x := saved(inv)
				x.Transport = handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					hosts = append(hosts, r.URL.Host)
					first := len(hosts) == 1
					mu.Unlock()
					w.Header().Set("Content-Type", "application/json")
					switch {
					case r.URL.Host != c.host:
						w.WriteHeader(http.StatusNotFound) // another site has no such task
						io.WriteString(w, `{"message":"Not Found"}`)
					case first:
						io.WriteString(w, task("IN_PROGRESS", 40, ""))
					default:
						io.WriteString(w, task("SUCCEEDED", 100, ""))
					}
				})}
				return x
			}
			e := newAuthEnv(t)
			maps.Copy(e, c.env)
			if c.stored {
				if _, err := e.store(t).SaveProfile(t.Context(), "work", auth.Profile{Kind: auth.KindAPIKey, APIKey: key, Region: "cn"}); err != nil {
					t.Fatal(err)
				}
			}
			r, env := e.run(t, append([]string{"tasks", "wait", taskID, "--timeout", "0"}, c.args...)...)
			want := "meshy tasks wait " + taskID + c.printed
			if r.code != 8 || field(env, "result.next.wait") != want || field(env, "error.recovery.command") != want {
				t.Fatalf("exit %d, next %v, recovery %v; want 8 and %q", r.code, field(env, "result.next.wait"), field(env, "error.recovery.command"), want)
			}
			delete(e, c.unset)
			if rerun, _ := e.run(t, strings.Fields(want)[1:]...); rerun.code != 0 {
				t.Errorf("%s: exit %d\n%s", want, rerun.code, rerun.stdout)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(hosts) != 2 || slices.ContainsFunc(hosts, func(h string) bool { return h != c.host }) {
				t.Errorf("requests went to %v, want two to %s", hosts, c.host)
			}
		})
	}
}

// --base-url-v2 given empty, or not an http(s) URL, is a usage error before
// anything is sent: read as unset, it would send to production instead. The
// error names the flag, not the variable, and not the value.
func TestABadBaseURLFlagSendsNothing(t *testing.T) {
	for name, arg := range map[string]string{
		"empty":        "--base-url-v2=",
		"not http(s)":  "--base-url-v2=ftp://api.staging.test/openapi/v2",
		"a credential": "--base-url-v2=https://user:secret@api.staging.test/openapi/v2",
		"a bare ?":     "--base-url-v2=https://api.staging.test/openapi/v2?",
		"a bare #":     "--base-url-v2=https://api.staging.test/openapi/v2#",
		"spaces only":  "--base-url-v2=  ",
	} {
		t.Run(name, func(t *testing.T) {
			a := newAPI(t, func(w http.ResponseWriter, r *http.Request) { t.Errorf("%s %s sent", r.Method, r.URL) })
			e := newAuthEnv(t)
			e["MESHY_API_KEY"] = "msy_test_key"
			e["MESHY_BASE_URL_V2"] = a.srv.URL + "/openapi/v2" // the flag overrides it
			r, env := e.run(t, "tasks", "get", taskID, arg)
			msg, _ := field(env, "error.message").(string)
			if r.code != 2 || !strings.HasPrefix(msg, "--base-url-v2 ") || strings.Contains(msg, "secret") {
				t.Errorf("exit %d, error %q; want 2 and a message about --base-url-v2 alone", r.code, msg)
			}
		})
	}
}

// A bad --base-url-v2, an empty or missing value included, chooses no
// site's catalog: the commands that read or refresh the catalog fail on it
// as the others do, and nothing fetches a spec, which would be another
// site's, or caches one, not even for an unknown command, flag or help.
func TestABadBaseURLFlagFetchesNoSpec(t *testing.T) {
	s := newSpecServer(t, specJSON(t, specDoc(t)))
	env := newAuthEnv(t)
	env[live.URLEnv] = s.srv.URL + "/api/v2/openapi.json"
	const bad = "--base-url-v2=ftp://api.staging.test/openapi/v2"
	for name, c := range map[string]struct {
		args []string
		code int
	}{
		"catalog refresh":                 {[]string{"catalog", "refresh", bad}, 2},
		"catalog status":                  {[]string{"catalog", "status", bad}, 2},
		"schema":                          {[]string{"schema", bad}, 2},
		"an unknown command":              {[]string{"no-such-command", bad}, 2},
		"an unknown command, empty":       {[]string{"no-such-command", "--base-url-v2="}, 2},
		"an unknown command, blank":       {[]string{"no-such-command", "--base-url-v2", "  "}, 2},
		"an unknown flag, empty":          {[]string{"text-to-3d", "create", "--no-such-flag", "--base-url-v2="}, 2},
		"an unknown flag, no value":       {[]string{"text-to-3d", "create", "--no-such-flag", "--base-url-v2"}, 2},
		"an unknown subcommand's help":    {[]string{"text-to-3d", "no-such", "--help", "--base-url-v2="}, 0},
		"an unknown command, value later": {[]string{"--base-url-v2", "", "no-such-command"}, 2},
	} {
		// The format goes first: a --base-url-v2 at the end has no value.
		var out bytes.Buffer
		r := run{code: Execute(t.Context(), Options{
			Args:   append([]string{"--format", "json"}, c.args...),
			Stdout: &out,
			Stderr: io.Discard,
			Getenv: func(k string) string { return env[k] },
		}), stdout: out.String()}
		if r.code != c.code || c.code != 0 && field(r.envelope(t), "error.code") != "usage" {
			t.Errorf("%s: exit %d; want %d and a usage error\n%s", name, r.code, c.code, r.stdout)
		}
	}
	if n := s.hits.Load(); n != 0 {
		t.Errorf("the docs site got %d requests, want none", n)
	}
	if specs, _ := filepath.Glob(filepath.Join(env["MESHY_CONFIG_DIR"], "catalog", "*")); len(specs) != 0 {
		t.Errorf("cached %v", specs)
	}
}

// A run whose credential came from MESHY_API_KEY prints no --profile: no
// stored profile chose it. The site MESHY_BASE_URL_V2 chose is still named.
func TestPrintedCommandsOfAnEnvironmentKeyNameNoProfile(t *testing.T) {
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, task("IN_PROGRESS", 40, ""))
	})
	e := newAuthEnv(t)
	e["MESHY_BASE_URL_V2"] = a.srv.URL + "/openapi/v2"
	oauthLogin(t.Context(), t, e, "work", "login-1", "user-1")
	e["MESHY_API_KEY"] = "msy_test_key"
	r, env := e.run(t, "tasks", "wait", taskID, "--timeout", "0")
	want := "meshy tasks wait " + taskID + " --base-url-v2 " + e["MESHY_BASE_URL_V2"]
	if r.code != 8 || field(env, "error.recovery.command") != want || field(env, "result.next.wait") != want {
		t.Errorf("exit %d, recovery %v, next %v; want 8 and %q", r.code, field(env, "error.recovery"), field(env, "result.next"), want)
	}
}

// A login replaced while the run ran: the hint says what reads the task (the
// account that created it, on the task's own site, under a profile of its
// own, with the kind of credential the run used) and waits with that profile
// (<name>), keeping the wait command's other flags.
func TestLoginChangedHintNamesTheSiteAProfileOfItsOwnAndTheCredential(t *testing.T) {
	const id = "0193d3c0-0000-7000-8000-000000000001"
	for name, c := range map[string]struct {
		base, profile string
		kind          auth.Kind
		wait, want    string
	}{
		"a login": {"https://api.meshy.ai/openapi/v2", "work", auth.KindOAuth, "meshy tasks wait " + id + " --profile work",
			"Task " + id + " belongs to the account this command started with, on https://api.meshy.ai/openapi/v2, and profile 'work' no longer holds that login. " +
				"To wait for it, sign that account in on that site, under a profile of its own, with the kind of credential this command used " +
				"(a sign-in through the browser), then run: meshy tasks wait " + id + " --profile <name>"},
		"an API key, -o, a name to quote": {"https://api.meshy.cn/openapi/v2", "my work", auth.KindAPIKey, "meshy creative-lab figure prototype wait " + id + " -o /tmp/out/ --profile 'my work'",
			"Task " + id + " belongs to the account this command started with, on https://api.meshy.cn/openapi/v2, and profile 'my work' no longer holds that login. " +
				"To wait for it, sign that account in on that site, under a profile of its own, with the kind of credential this command used " +
				"(an API key), then run: meshy creative-lab figure prototype wait " + id + " -o /tmp/out/ --profile <name>"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := loginChangedHint(id, c.base, c.profile, c.kind, c.wait); got != c.want {
				t.Errorf("hint\n got %q\nwant %q", got, c.want)
			}
		})
	}
}

// A stored API key replaced while create --wait ran: the hint asks for an
// API key, as the run used (the Creative Lab API refuses a login's token),
// and a profile of its own holding that key reads the task as the account
// that created it.
func TestAReplacedKeysHintWaitsWithAKey(t *testing.T) {
	const mine, theirs = "msy_mine_key_000000000000", "msy_their_key_00000000000"
	var e authEnv
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost:
			// Another terminal stores another key under the run's profile.
			if _, err := e.store(t).SaveProfile(r.Context(), "work", auth.Profile{Kind: auth.KindAPIKey, APIKey: theirs}); err != nil {
				t.Error(err)
			}
			w.WriteHeader(http.StatusAccepted)
			io.WriteString(w, task("PENDING", 0, ""))
		case r.Header.Get("Authorization") != "Bearer "+mine:
			w.WriteHeader(http.StatusNotFound) // the task is another account's
			io.WriteString(w, `{"message":"Not Found"}`)
		default:
			io.WriteString(w, task("SUCCEEDED", 100, ""))
		}
	})
	e = newAuthEnv(t)
	e["MESHY_BASE_URL_V2"] = a.srv.URL + "/openapi/v2"
	if _, err := e.store(t).SaveProfile(t.Context(), "work", auth.Profile{Kind: auth.KindAPIKey, APIKey: mine}); err != nil {
		t.Fatal(err)
	}
	r, env := e.run(t, "rigging", "create", "--model-url", "https://assets.test/m.glb", "--wait")
	wait := "meshy tasks wait " + taskID + " --base-url-v2 " + e["MESHY_BASE_URL_V2"] + " --profile <name>"
	want := "Task " + taskID + " belongs to the account this command started with, on " + e["MESHY_BASE_URL_V2"] +
		", and profile 'work' no longer holds that login. To wait for it, sign that account in on that site, under a profile of its own, " +
		"with the kind of credential this command used (an API key), then run: " + wait
	if r.code != 3 || field(env, "error.hint") != want || field(env, "result.next") != nil {
		t.Fatalf("exit %d, hint %q, next %v; want 3, %q and no next", r.code, field(env, "error.hint"), field(env, "result.next"), want)
	}
	// As the hint says: the key the task was created with, under a profile
	// of its own, then the wait with that profile reads it (SUCCEEDED).
	if _, err := e.store(t).SaveProfile(t.Context(), "keyed", auth.Profile{Kind: auth.KindAPIKey, APIKey: mine}); err != nil {
		t.Fatal(err)
	}
	if rerun, _ := e.run(t, strings.Fields(strings.ReplaceAll(wait, "<name>", "keyed"))[1:]...); rerun.code != 0 {
		t.Errorf("%s: exit %d\n%s", wait, rerun.code, rerun.stdout)
	}
}
