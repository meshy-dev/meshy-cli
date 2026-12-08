package cmd

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/auth"
)

// The commands a run prints to read its task on (result.next, a wait
// recovery, the list a create whose outcome is unknown is looked for in)
// read it with the profile the run used, also when that was the active
// one and another account's login became active while it ran: run as
// printed, they read the task as the account that created it.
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
			args: []string{"make", "a low-poly fox"},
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
			for _, path := range c.printed {
				command, _ := field(env, path).(string)
				if !strings.HasSuffix(command, pinned) {
					t.Errorf("%s = %q, want it to end in %q", path, command, pinned)
					continue
				}
				words := strings.Fields(command)
				if words[0] != rootName {
					t.Fatalf("%s = %q is not a meshy command", path, command)
				}
				rerun, _ := e.run(t, words[1:]...)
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

// A run whose credential came from MESHY_API_KEY prints no --profile: no
// stored profile chose it.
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
	want := "meshy tasks wait " + taskID
	if r.code != 8 || field(env, "error.recovery.command") != want || field(env, "result.next.wait") != want {
		t.Errorf("exit %d, recovery %v, next %v; want 8 and %q", r.code, field(env, "error.recovery"), field(env, "result.next"), want)
	}
}

// A login replaced while the run ran: the hint says what reads the task (the
// account that created it, on the task's own site, under a profile of its
// own, with the kind of credential the run used), signs it in to match and
// waits with that profile (<name>), keeping the wait command's other flags.
func TestLoginChangedHintNamesTheSiteAProfileOfItsOwnAndTheCredential(t *testing.T) {
	const id = "0193d3c0-0000-7000-8000-000000000001"
	for name, c := range map[string]struct {
		base, profile string
		kind          auth.Kind
		wait, want    string
	}{
		"global, a login": {"https://api.meshy.ai/openapi/v2", "work", auth.KindOAuth, "meshy tasks wait " + id + " --profile work",
			"Task " + id + " belongs to the account this command started with, on https://api.meshy.ai/openapi/v2, and profile 'work' no longer holds that login. " +
				"To wait for it, sign that account in on that site, under a profile of its own, with the kind of credential this command used, " +
				"a sign-in through the browser (meshy auth login --profile <name> --region global), then run: meshy tasks wait " + id + " --profile <name>"},
		"China, an API key, -o, a name to quote": {"https://api.meshy.cn/openapi/v2", "my work", auth.KindAPIKey, "meshy tasks wait " + id + " -o /tmp/out/ --profile 'my work'",
			"Task " + id + " belongs to the account this command started with, on https://api.meshy.cn/openapi/v2, and profile 'my work' no longer holds that login. " +
				"To wait for it, sign that account in on that site, under a profile of its own, with the kind of credential this command used, " +
				"its API key (meshy auth login --with-key <msy_...> --profile <name> --region cn), then run: meshy tasks wait " + id + " -o /tmp/out/ --profile <name>"},
		"another site, an API key": {"https://api.staging.test/openapi/v2", "default", auth.KindAPIKey, "meshy creative-lab figure prototype wait " + id + " --profile default",
			"Task " + id + " belongs to the account this command started with, on https://api.staging.test/openapi/v2, and profile 'default' no longer holds that login. " +
				"To wait for it, sign that account in on that site, under a profile of its own, with the kind of credential this command used, " +
				"its API key (with MESHY_BASE_URL_V2 still set to that API base, meshy auth login --with-key <msy_...> --profile <name>), then run: meshy creative-lab figure prototype wait " + id + " --profile <name>"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := loginChangedHint(id, c.base, c.profile, c.kind, c.wait); got != c.want {
				t.Errorf("hint\n got %q\nwant %q", got, c.want)
			}
		})
	}
}

// A stored API key replaced while create --wait ran: the hint's login stores
// an API key, as the run used (the Creative Lab API refuses a login's
// token), and following it reads the task as the account that created it.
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
	login := "meshy auth login --with-key <msy_...> --profile <name>"
	wait := "meshy tasks wait " + taskID + " --profile <name>"
	want := "Task " + taskID + " belongs to the account this command started with, on " + e["MESHY_BASE_URL_V2"] +
		", and profile 'work' no longer holds that login. To wait for it, sign that account in on that site, under a profile of its own, " +
		"with the kind of credential this command used, its API key (with MESHY_BASE_URL_V2 still set to that API base, " + login + "), then run: " + wait
	if r.code != 3 || field(env, "error.hint") != want || field(env, "result.next") != nil {
		t.Fatalf("exit %d, hint %q, next %v; want 3, %q and no next", r.code, field(env, "error.hint"), field(env, "result.next"), want)
	}
	// As the hint says, with <name> a profile of its own and <msy_...> the
	// key the task was created with: the wait reads it (SUCCEEDED, exit 0).
	for _, command := range []string{login, wait} {
		command = strings.NewReplacer("<name>", "keyed", "<msy_...>", mine).Replace(command)
		if rerun, _ := e.run(t, strings.Fields(command)[1:]...); rerun.code != 0 {
			t.Fatalf("%s: exit %d\n%s", command, rerun.code, rerun.stdout)
		}
	}
}
