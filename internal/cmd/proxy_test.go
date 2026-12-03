package cmd

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/proxy/proxytest"
)

// A run's requests go through the proxy its environment names (D-099), the
// API's and the file downloads' alike. Neither host resolves, so the API
// answers only through the proxy, and the proxy refusing CONNECT shows the
// file's https: request went there too, by way of HTTP_PROXY.
func TestARunGoesThroughTheProxyOfItsEnvironment(t *testing.T) {
	task := `{"id":"` + fileTaskID + `","type":"image-to-3d","status":"SUCCEEDED","progress":100,` +
		`"output":{"model_urls":{"glb":"https://files.example.invalid/f/model.glb"}}}`
	a := taskAPI(t, &task)
	p := proxytest.Start(t, a.srv.Listener.Addr().String(), proxytest.Options{Connect: http.StatusForbidden})
	env := a.env(t)
	env["MESHY_BASE_URL_V2"] = "http://api.example.invalid/openapi/v2"
	env["HTTP_PROXY"] = p.URL

	r := runEnv(t, env, "tasks", "get", fileTaskID, "-o", outDir(t), "--format", "json")
	if r.code != 7 {
		t.Fatalf("exit %d, want 7 (network)\n%s", r.code, r.stdout)
	}
	out := r.envelope(t)
	msg, _ := field(out, "error.message").(string)
	if field(out, "result.task.status") != "SUCCEEDED" || !strings.Contains(msg, "the proxy refused the request: CONNECT answered HTTP 403") {
		t.Errorf("envelope = %v", out)
	}
	if got := p.Forwarded(); !slices.Equal(got, []string{"api.example.invalid"}) {
		t.Errorf("forwarded %q", got)
	}
	if got := p.Connects(); !slices.Equal(got, []string{"files.example.invalid:443"}) {
		t.Errorf("CONNECTs %q", got)
	}
}
