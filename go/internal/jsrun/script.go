package jsrun

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/dop251/goja"

	"github.com/browser-use/ui-harness/go/internal/helpers"
	"github.com/browser-use/ui-harness/go/internal/paths"
)

// RunScript evaluates one caller-supplied script on the UI Harness host.
// The daemon is opened lazily when the script first uses its default browser;
// enter, when set, registers the script with each named daemon it uses.
//
//nolint:contextcheck // Browser helpers have their own IPC deadlines; the interpreter uses the caller context.
func RunScript(ctx context.Context, code string, input map[string]any, out io.Writer, connect func() error, enter func(name string) (func(), error)) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if input == nil {
		input = map[string]any{}
	}
	r := newRunner(out)
	r.ctx, r.connect, r.enter = ctx, connect, enter
	defer func() {
		for _, exit := range r.exits {
			exit()
		}
	}()
	r.bindBrowserContext(r.h)
	stop := context.AfterFunc(ctx, func() { r.rt.Interrupt(ctx.Err()) })
	defer stop()

	_ = r.rt.Set("args", input)
	r.bind("read_file", 1, func(a args) (any, error) {
		value, err := os.ReadFile(a.str(0, "path", "")) //nolint:gosec // The caller explicitly requests a local file.
		return string(value), err
	})
	r.bind("write_file", 2, func(a args) (any, error) {
		return none(os.WriteFile(a.str(0, "path", ""), []byte(a.str(1, "data", "")), 0o600)) //nolint:gosec // The caller explicitly names the destination.
	})
	r.bind("env", 1, func(a args) (any, error) {
		if value, ok := os.LookupEnv(a.str(0, "name", "")); ok {
			return value, nil
		}
		return nil, nil
	})

	// Capture the JSON serializer before the caller's script can modify it.
	jsonObject := r.rt.Get("JSON").ToObject(r.rt)
	stringify, _ := goja.AssertFunction(jsonObject.Get("stringify"))

	helper := filepath.Join(paths.WorkspaceDir(), "agent_helpers.js")
	source, err := os.ReadFile(helper) //nolint:gosec // Load the established script helper from the configured workspace.
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err == nil {
		if _, err := r.rt.RunScript(helper, string(source)); err != nil {
			return nil, cleanError(err)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	value, err := r.rt.RunScript("browser_run_script.js", code)
	if err != nil {
		return nil, cleanError(err)
	}
	encoded, err := stringify(jsonObject, value)
	if err != nil {
		return nil, cleanError(err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if goja.IsUndefined(encoded) {
		return json.RawMessage("null"), nil
	}
	return json.RawMessage(encoded.String()), nil
}

// bindBrowserContext stops a multi-command helper from sending any more IPC
// requests after cancellation and bounds each in-flight reply by the deadline.
func (r *runner) bindBrowserContext(h *helpers.H) {
	if r.ctx == nil {
		return
	}
	send := h.Send
	h.Send = func(req helpers.M, timeout time.Duration) (helpers.M, error) {
		if err := r.ctx.Err(); err != nil {
			return nil, err
		}
		if deadline, ok := r.ctx.Deadline(); ok {
			timeout = min(timeout, time.Until(deadline))
			if timeout <= 0 {
				return nil, context.DeadlineExceeded
			}
		}
		result, err := send(req, timeout)
		if canceled := r.ctx.Err(); canceled != nil {
			return nil, canceled
		}
		return result, err
	}
}
