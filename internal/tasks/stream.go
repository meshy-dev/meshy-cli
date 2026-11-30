package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// Open starts the task's event stream: it sends the request with ctx and
// returns the response with its body unread. A response that is not a 200 is
// an error, like any other failed request.
type Open func(ctx context.Context) (*http.Response, error)

// FollowOptions configure Follow.
type FollowOptions struct {
	// Timeout bounds the whole stream.
	Timeout time.Duration
	// IdleTimeout ends the stream when no bytes arrive for this long. Any
	// bytes count, so the server's keep-alive events reset it.
	IdleTimeout time.Duration
	// MaxEventBytes bounds one event; zero means DefaultMaxEventBytes.
	MaxEventBytes int
	// OnTask is called with each task event, in order. An error it returns
	// ends Follow with that error.
	OnTask func(*Task) error
	// OnUnknownEvent is called with the name of an event that is neither a
	// task nor an error; the event is skipped.
	OnUnknownEvent func(name string)
	// ErrorEvent maps an error event to the envelope error: status is the
	// event's status_code, the HTTP status the same problem gets on a JSON
	// route, and body is its data, a v2 error body. Nil uses a plain
	// mapping by status.
	ErrorEvent func(status int, body []byte) *output.Error
}

// End says how a stream ended.
type End string

// How a stream ends.
const (
	// EndTerminal: a task event with a final status arrived.
	EndTerminal End = "terminal"
	// EndTimeout: the Timeout passed first.
	EndTimeout End = "timeout"
	// EndIdleTimeout: no bytes arrived for IdleTimeout.
	EndIdleTimeout End = "idle_timeout"
	// EndDisconnected: the connection dropped or closed before a final status.
	EndDisconnected End = "disconnected"
	// EndError: the server sent an error event.
	EndError End = "error"
	// EndInterrupted: ctx was canceled.
	EndInterrupted End = "interrupted"
	// EndProtocol: the response was not an event stream of tasks.
	EndProtocol End = "protocol"
)

// FollowResult is how a stream ended. Task is the last task event, nil when
// none arrived.
type FollowResult struct {
	End    End
	Task   *Task
	Events int
	// Err describes an EndDisconnected, EndError or EndProtocol end.
	Err *output.Error
}

var errIdle = errors.New("idle timeout")

// Follow opens the task's stream and reads it until a task with a final
// status, an error event, the timeout, the idle timeout, a disconnect or the
// cancellation of ctx. It does not reconnect. The returned error is the
// failure to open the stream (a 401 before the stream starts, say), or an
// OnTask error; every other end is in the result.
func Follow(ctx context.Context, open Open, opts FollowOptions) (FollowResult, error) {
	totalCtx, cancelTotal := context.WithTimeout(ctx, opts.Timeout)
	defer cancelTotal()
	streamCtx, cancelStream := context.WithCancelCause(totalCtx)
	defer cancelStream(nil)
	idle := time.AfterFunc(opts.IdleTimeout, func() { cancelStream(errIdle) })
	defer idle.Stop()

	var res FollowResult
	// cut names the deadline or signal that ended the stream, "" when none
	// did.
	cut := func() End {
		switch {
		case ctx.Err() != nil:
			return EndInterrupted
		case totalCtx.Err() != nil:
			return EndTimeout
		case errors.Is(context.Cause(streamCtx), errIdle):
			return EndIdleTimeout
		}
		return ""
	}
	finish := func(end End, err *output.Error) (FollowResult, error) {
		res.End, res.Err = end, err
		return res, nil
	}

	resp, err := open(streamCtx)
	if err != nil {
		if end := cut(); end != "" {
			return finish(end, nil)
		}
		return res, err
	}
	defer resp.Body.Close()
	if mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); mt != "text/event-stream" {
		return finish(EndProtocol, output.Errorf(output.CodeProtocol,
			"the stream answered with content type %q instead of text/event-stream", resp.Header.Get("Content-Type")))
	}

	parser := newSSEParser(opts.MaxEventBytes)
	// handle processes one event; done reports whether the stream is over.
	handle := func(ev Event) (done bool, err error) {
		switch ev.Name {
		case "message":
			task, perr := ParseTask([]byte(ev.Data))
			if perr != nil {
				res.End, res.Err = EndProtocol, output.Errorf(output.CodeProtocol, "the stream sent %v", perr)
				return true, nil
			}
			res.Task = task
			res.Events++
			if opts.OnTask != nil {
				if err := opts.OnTask(task); err != nil {
					return true, err
				}
			}
			if task.Terminal() {
				res.End = EndTerminal
				return true, nil
			}
		case "error":
			res.End, res.Err = EndError, errorEvent([]byte(ev.Data), opts.ErrorEvent)
			return true, nil
		default:
			if opts.OnUnknownEvent != nil {
				opts.OnUnknownEvent(ev.Name)
			}
		}
		return false, nil
	}
	handleAll := func(events []Event) (bool, error) {
		for _, ev := range events {
			if done, err := handle(ev); done || err != nil {
				return true, err
			}
		}
		return false, nil
	}

	buf := make([]byte, 32<<10)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			idle.Reset(opts.IdleTimeout)
			events, perr := parser.feed(buf[:n])
			if done, err := handleAll(events); done || err != nil {
				return res, err
			}
			if perr != nil {
				return finish(EndProtocol, output.Errorf(output.CodeProtocol, "%v", perr))
			}
		}
		if rerr == nil {
			continue
		}
		if end := cut(); end != "" {
			return finish(end, nil)
		}
		if !errors.Is(rerr, io.EOF) {
			return finish(EndDisconnected, &output.Error{
				Code: output.CodeNetwork, Message: "the stream disconnected: " + rerr.Error(), Err: rerr,
			})
		}
		events, perr := parser.end()
		if done, err := handleAll(events); done || err != nil {
			return res, err
		}
		if perr != nil {
			return finish(EndProtocol, output.Errorf(output.CodeProtocol, "%v", perr))
		}
		if res.Task == nil {
			return finish(EndProtocol, output.Errorf(output.CodeProtocol, "the stream ended without a task event"))
		}
		return finish(EndDisconnected, output.Errorf(output.CodeNetwork,
			"the stream closed before the task reached a final status (last status %s)", res.Task.Status))
	}
}

// errorEvent maps an error event's data with mapErr, or by its status when
// mapErr is nil.
func errorEvent(data []byte, mapErr func(int, []byte) *output.Error) *output.Error {
	var body struct {
		Message    string `json:"message"`
		StatusCode int    `json:"status_code"`
	}
	if json.Unmarshal(data, &body) != nil {
		return output.Errorf(output.CodeProtocol, "a stream error event is not a JSON object: %s", excerpt(data))
	}
	if mapErr != nil {
		return mapErr(body.StatusCode, data)
	}
	code := output.CodeServer
	if body.StatusCode > 0 {
		code = output.CodeForHTTPStatus(body.StatusCode)
	}
	return &output.Error{Code: code, HTTPStatus: body.StatusCode, Message: "the stream sent an error: " + body.Message}
}
