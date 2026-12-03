package cmd

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func warningCodes(env map[string]any) []string {
	var codes []string
	for _, w := range field(env, "warnings").([]any) {
		codes = append(codes, field(w, "code").(string))
	}
	return codes
}

// A relief request the API bills but whose result is not what it reads as
// is sent, with a warning; --dry-run shows the same warning.
func TestReliefWarnings(t *testing.T) {
	cases := map[string]struct {
		args []string
		want []string
	}{
		"color with formats that carry none": {[]string{"--color-mapping", "--target-formats", "stl,3mf"}, []string{"color_not_in_formats"}},
		"color with one that carries it":     {[]string{"--color-mapping", "--target-formats", "stl", "--target-formats", "glb"}, nil},
		"color with the default formats":     {[]string{"--color-mapping"}, nil},
		"formats without color":              {[]string{"--target-formats", "stl"}, nil},
		"color, depth map only":              {[]string{"--color-mapping", "--target-formats", "stl", "--should-generate-model=false"}, nil},
		"no base and no depth":               {[]string{"--remove-base", "--carving-depth-mm", "0"}, []string{"empty_model"}},
		"no base and a depth of 0.0":         {[]string{"--remove-base", "--carving-depth-mm", "0.0"}, []string{"empty_model"}},
		"no base, no depth, depth map only":  {[]string{"--remove-base", "--carving-depth-mm", "0", "--should-generate-model=false"}, nil},
		"no base with a depth":               {[]string{"--remove-base", "--carving-depth-mm", "0.5"}, nil},
		"no depth, the base kept":            {[]string{"--carving-depth-mm", "0"}, nil},
		"no depth, --remove-base=false":      {[]string{"--remove-base=false", "--carving-depth-mm", "0"}, nil},
		"both": {
			[]string{"--remove-base", "--carving-depth-mm", "0", "--color-mapping", "--target-formats", "stl"},
			[]string{"color_not_in_formats", "empty_model"},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusAccepted)
				io.WriteString(w, `{"id":"`+fileTaskID+`","status":"PENDING"}`)
			})
			for _, dry := range []bool{true, false} {
				args := append([]string{"relief", "create", "--image-url", "https://h.test/p.png", "--format", "json"}, c.args...)
				if dry {
					args = append(args, "--dry-run")
				}
				r := runEnv(t, a.env(t), args...)
				if r.code != 0 {
					t.Fatalf("dry run %v: exit %d\n%s", dry, r.code, r.stdout)
				}
				if got := warningCodes(r.envelope(t)); !slices.Equal(got, c.want) {
					t.Errorf("dry run %v: warnings %q, want %q", dry, got, c.want)
				}
			}
			if got := a.requests(); len(got) != 1 {
				t.Errorf("requests %q, want the one create", got)
			}
		})
	}
}

// A warning survives the request's error: the envelope of a refused create
// still carries it.
func TestReliefWarningOnARefusedCreate(t *testing.T) {
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"type":"invalid_request","code":"parameter_invalid_value","message":"no","doc_url":null}`)
	})
	r := runEnv(t, a.env(t), "relief", "create", "--image-url", "https://h.test/p.png", "--color-mapping", "--target-formats", "stl", "--format", "json")
	env := r.envelope(t)
	if r.code == 0 || field(env, "ok") != false {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
	if got := warningCodes(env); !slices.Equal(got, []string{"color_not_in_formats"}) {
		t.Errorf("warnings %q", got)
	}
	if msg := field(env, "warnings").([]any)[0]; !strings.Contains(field(msg, "message").(string), "(stl) carries color") {
		t.Errorf("message %v", msg)
	}
}

// An empty target_formats gets the default GLB, which carries color.
func TestReliefWarningsEmptyFormats(t *testing.T) {
	if got := reliefWarnings(map[string]any{"color_mapping": true, "target_formats": []any{}}); got != nil {
		t.Errorf("warnings %v", got)
	}
}
