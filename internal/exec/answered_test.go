package exec

import (
	"io"
	"net/http"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/catalog"
	"github.com/meshy-dev/meshy-cli/internal/credential"
)

// AnsweredBy is the credential of the run's latest 2xx response: the token
// a 401 swapped in, never one a refused response came back to, and the one
// a stream was opened with.
func TestAnsweredBy(t *testing.T) {
	ok := func(w http.ResponseWriter) { io.WriteString(w, `{"balance":1}`) }

	f := newFake(t, acceptOnly("at_2", ok))
	x, _ := f.executor(t, nil)
	if _, answered := x.AnsweredBy(); answered {
		t.Error("answered before any request")
	}
	x.Credentials = &storedLogin{kind: credential.OAuth, next: []string{"at_2"}}
	if _, _, err := x.Run(t.Context(), command(t, "balance", "get"), catalog.Request{}, Options{}); err != nil {
		t.Fatal(err)
	}
	if c, answered := x.AnsweredBy(); !answered || c.Secret != "at_2" || c.Profile != "default" {
		t.Errorf("after a swapped token: %+v, %v; want at_2", c, answered)
	}

	// A response to the first attempt records the token it was sent with.
	first, _ := newFake(t, acceptOnly("at_1", ok)).executor(t, nil)
	first.Credentials = &storedLogin{kind: credential.OAuth}
	if _, _, err := first.Run(t.Context(), command(t, "balance", "get"), catalog.Request{}, Options{}); err != nil {
		t.Fatal(err)
	}
	if c, answered := first.AnsweredBy(); !answered || c.Secret != "at_1" {
		t.Errorf("after a first attempt: %+v, %v; want at_1", c, answered)
	}

	// A response that is not a 2xx records nothing: a 401, or an error.
	for name, handle := range map[string]func(w http.ResponseWriter, r *http.Request, n int){
		"401": acceptOnly("at_9", ok),
		"404": func(w http.ResponseWriter, _ *http.Request, _ int) {
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"type":"not_found","code":"route_not_found","message":"no"}`)
		},
	} {
		y, _ := newFake(t, handle).executor(t, nil)
		y.Credentials = &storedLogin{kind: credential.OAuth}
		if _, _, err := y.Run(t.Context(), command(t, "balance", "get"), catalog.Request{}, Options{}); err == nil {
			t.Fatalf("%s: the request succeeded", name)
		}
		if c, answered := y.AnsweredBy(); answered {
			t.Errorf("after a %s: %+v", name, c)
		}
	}

	// A stream records the credential it was opened with.
	stream := newFake(t, acceptOnly("at_1", func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "event: message\ndata: {}\n\n")
	}))
	z, _ := stream.executor(t, nil)
	resp, err := z.Open(t.Context(), credential.Credential{Secret: "at_1", Kind: credential.OAuth}, Call{Method: http.MethodGet, Path: "/v2/tasks/t-1/stream"})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if c, answered := z.AnsweredBy(); !answered || c.Secret != "at_1" {
		t.Errorf("after a stream: %+v, %v; want at_1", c, answered)
	}
}
