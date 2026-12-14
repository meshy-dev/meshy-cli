package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/meshy-dev/meshy-cli/apiv2/client"
	"github.com/meshy-dev/meshy-cli/internal/credential"
	"github.com/meshy-dev/meshy-cli/internal/exec"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

var apiMethods = []string{"GET", "POST", "PUT", "PATCH", "DELETE"}

func newAPICommand() *cobra.Command {
	var data string
	cmd := &cobra.Command{
		Use:   "api <method> <path>",
		Short: "Send one request to the v2 API as given",
		Long: "Send one request to the v2 API with the run's credential and print the response body.\n\n" +
			"The path is the one the API reference names, query string included (/v2/tasks?page_size=5);\n" +
			"the /openapi/v2/… form of a Location header works too. The request goes out once, as given:\n" +
			"no validation, no retry and no operations journal. The one exception: a 401 to an OAuth login,\n" +
			"stored or handed over by a host app (DSH_MESHY_CREDENTIAL) of the stored login, is sent again\n" +
			"once with the token another process refreshed meanwhile (a 401 is answered before the API acts\n" +
			"on a request). A POST whose outcome is unknown (no response once it was sent, or a 3xx,\n" +
			"a 5xx, or a 408 or 499, which a proxy in front of the API may answer after passing the\n" +
			"request on) fails with submission_unknown, exit 10: it may have created a task, so check\n" +
			"before sending it again.",
		Example: "  meshy api GET /v2/balance\n" +
			"  meshy api GET '/v2/tasks?page_size=5&sort_by=-created_at'\n" +
			"  meshy api POST /v2/remesh --data '{\"input_task_id\":\"…\",\"target_polycount\":30000}'\n" +
			"  meshy api POST /v2/remesh --data @request.json",
		Args: cobra.ExactArgs(2),
	}
	cmd.Flags().StringVar(&data, "data", "", "JSON request body, or @file to read it from a file")
	cmd.RunE = RunE(func(ctx context.Context, inv *Invocation, args []string) (any, []output.Warning, error) {
		return runAPI(ctx, inv, args[0], args[1], data, cmd.Flags().Changed("data"))
	})
	return cmd
}

// apiResult is the result of meshy api.
type apiResult struct {
	HTTPStatus int    `json:"http_status"`
	Method     string `json:"method"`
	Path       string `json:"path"`
	// Body is the response body: JSON as sent, other text as a string,
	// null when empty.
	Body any `json:"body"`
}

func runAPI(ctx context.Context, inv *Invocation, method, path, data string, hasData bool) (any, []output.Warning, error) {
	method = strings.ToUpper(method)
	if !slices.Contains(apiMethods, method) {
		return nil, nil, output.Errorf(output.CodeUsage, "unsupported method %q: expected %s", method, strings.Join(apiMethods, ", "))
	}
	apiPath, err := apiPathOf(path)
	if err != nil {
		return nil, nil, err
	}
	call := exec.Call{Method: method, Path: apiPath}
	if hasData {
		body, err := readData(data)
		if err != nil {
			return nil, nil, err
		}
		call.Body = body
	}

	x := newExecutor(inv)
	cred, err := x.Credential(ctx)
	if err != nil {
		return nil, nil, err
	}
	resp, err := x.Do(ctx, cred, call)
	if err != nil {
		if se, ok := errors.AsType[*exec.SendError](err); ok && se.Sent && method == "POST" {
			return nil, nil, unknownPost(inv, call, cred, err, 0)
		}
		return nil, nil, exec.Failure(call, err)
	}
	if resp.Status < 200 || resp.Status > 299 {
		// A POST may have created something unless the API refused it,
		// which a create's outcome says (a 408 or 499 does not).
		if method == "POST" && client.ClassifyCreate(resp, nil).Outcome != client.Rejected {
			e := unknownPost(inv, call, cred, nil, resp.Status)
			e.Details = exec.ResponseError(call, resp, cred, exec.TypedRoute).Details
			return nil, nil, e
		}
		return nil, nil, exec.ResponseError(call, resp, cred, exec.TypedRoute)
	}
	var body any
	switch {
	case len(strings.TrimSpace(string(resp.Body))) == 0:
	case json.Valid(resp.Body):
		body = json.RawMessage(resp.Body)
	default:
		body = string(resp.Body)
	}
	return apiResult{HTTPStatus: resp.Status, Method: method, Path: apiPath, Body: body}, nil, nil
}

// unknownPost is the error of a POST sent through meshy api whose outcome is
// not known. The list it points at is read with the run's credential: the
// flags that chose it, and a note when it came from MESHY_API_KEY, which no
// flag carries.
func unknownPost(inv *Invocation, call exec.Call, cred credential.Credential, cause error, status int) *output.Error {
	list := strings.Join(append([]string{"meshy tasks list"}, credentialFlags(inv)...), " ")
	reason := fmt.Sprintf("HTTP %d", status)
	if cause != nil {
		reason = cause.Error()
	}
	e := &output.Error{
		Code:       output.CodeSubmissionUnknown,
		Message:    fmt.Sprintf("%s %s was sent but its outcome is unknown (%s); it may have created a task", call.Method, call.Path, reason),
		HTTPStatus: status,
		Recovery:   &output.Recovery{Action: "reconcile", Command: list},
		Hint: exec.EnvCredentialNote(cred) + "Look for its task in " + list + ", which lists the newest first, 10 to a page: " +
			"page on with --page-num 2, 3, … until the tasks are older than this request. " +
			"A miss right away does not prove the request created nothing: the server may still be finishing it. " +
			"Send it again only if, several minutes after it was sent, a fresh look paged back the same way still shows no such task; " +
			"while you cannot tell, do not send it again.",
		Err: cause,
	}
	if cause != nil && errors.Is(cause, context.Canceled) {
		e.Code = output.CodeInterrupted
		e.Message = fmt.Sprintf("interrupted while %s %s was in flight; it may have created a task", call.Method, call.Path)
	}
	return e
}

// apiPathOf checks a typed path and returns it as the reference writes it,
// /v2/…, query string included.
func apiPathOf(path string) (string, error) {
	p := strings.TrimSpace(path)
	if rest, ok := strings.CutPrefix(p, "/openapi/v2/"); ok {
		p = "/v2/" + rest
	}
	bad := func(why string) error {
		return &output.Error{
			Code:    output.CodeUsage,
			Message: fmt.Sprintf("path %q %s", path, why),
			Hint:    "Give the path as the API reference writes it, such as /v2/balance or /v2/tasks/<id>.",
		}
	}
	if !strings.HasPrefix(p, "/v2/") {
		return "", bad("does not start with /v2/")
	}
	u, err := url.Parse(p)
	if err != nil || u.Scheme != "" || u.Host != "" || u.Fragment != "" {
		return "", bad("is not a path")
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if seg == "." || seg == ".." {
			return "", bad("has a . or .. segment")
		}
	}
	return p, nil
}

// readData reads --data: JSON as given, or from the file after @.
func readData(data string) ([]byte, error) {
	b := []byte(data)
	if name, ok := strings.CutPrefix(data, "@"); ok {
		var err error
		if b, err = os.ReadFile(name); err != nil {
			return nil, output.Errorf(output.CodeLocalIO, "--data: %v", err)
		}
	}
	if !json.Valid(b) {
		return nil, output.Errorf(output.CodeUsage, "--data is not valid JSON")
	}
	return b, nil
}
