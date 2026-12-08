package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/browser-use/ui-harness/go/internal/ipc"
	"github.com/browser-use/ui-harness/go/internal/jsrun"
)

const (
	defaultScriptTimeout = 60.0 // seconds
	maxScriptTimeout     = 900.0
)

type scriptInput struct {
	Code    string         `json:"code" jsonschema:"JavaScript using UI Harness helpers. The last expression is returned."`
	Args    map[string]any `json:"args,omitempty" jsonschema:"Values available to the script as args."`
	Timeout *float64       `json:"timeout,omitempty" jsonschema:"Seconds the script may run. Default 60, maximum 900. Other browser tools wait until it ends."`
}

type scriptOutput struct {
	Value           json.RawMessage `json:"value"`
	Stdout          string          `json:"stdout"`
	StdoutTruncated bool            `json:"stdout_truncated,omitempty"`
}

type scriptOutputBuffer struct {
	strings.Builder
	truncated bool
}

func (b *scriptOutputBuffer) Write(p []byte) (int, error) {
	const limit = 256 * 1024
	size := min(len(p), limit-b.Len())
	_, _ = b.Builder.Write(p[:size])
	b.truncated = b.truncated || size < len(p)
	return len(p), nil
}

func registerScripts(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "browser_run_script",
		Description: "Run a JavaScript workflow with UI Harness browser helpers, loops and branching. " +
			"Runs as the local server user and loads workspace agent_helpers.js if present. Returns the last JSON value and captured stdout. " +
			"Inputs are in args; print, console.log and console.error write to stdout. Synchronous helpers:\n" +
			"- Host: read_file and write_file handle local text files; env reads an environment variable; http_get fetches a URL.\n" +
			"- Pages: goto_url navigates; page_info inspects the page; js evaluates in the page; cdp sends a protocol command; drain_events reads queued events.\n" +
			"- Input: click_at_xy clicks coordinates; type_text inserts text; fill_input fills by selector; press_key sends a key; dispatch_key fires a DOM key event; scroll moves the viewport; upload_file sets a file input.\n" +
			"- Tabs: list_tabs enumerates tabs; current_tab reports the selected tab; new_tab opens, name_tab names and close_tab closes a tab; switch_tab changes the selection; activate_tab brings it forward; ensure_real_tab recovers a usable tab; iframe_target finds a frame by URL substring.\n" +
			"- Waiting: wait pauses; wait_for_load, wait_for_element and wait_for_network_idle wait for page readiness, a selector or quiet network activity.\n" +
			"- Capture: capture_screenshot takes a screenshot; start_recording and stop_recording control recording; recording_dir reports its directory.\n" +
			"- Daemons: on selects helpers for a named daemon; browser_connections lists connections; ensure_daemon starts or checks a daemon; require_existing_daemon checks without starting; daemon_alive and daemon_browser_ready report liveness and browser readiness; restart_daemon stops a daemon for restart.\n" +
			"- Cloud: start_remote_daemon and stop_remote_daemon manage cloud browser connections; cleanup_cloud_browsers previews matching browsers by default; list_cloud_profiles and list_local_profiles enumerate profiles; sync_local_profile syncs local cookies to a cloud profile.\n" +
			"Example: const tab = new_tab(args.url); wait_for_load({tab}); page_info({tab}); Use browser_js for code that should run in the webpage.",
		OutputSchema: objectSchema,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input scriptInput) (*mcp.CallToolResult, scriptOutput, error) {
		if strings.TrimSpace(input.Code) == "" {
			return nil, scriptOutput{}, errors.New("code must not be empty")
		}
		seconds := defaultScriptTimeout
		if input.Timeout != nil {
			seconds = *input.Timeout
		}
		if seconds <= 0 || seconds > maxScriptTimeout {
			return nil, scriptOutput{}, fmt.Errorf("timeout must be more than 0 and at most %g seconds: %g", maxScriptTimeout, seconds)
		}
		callMu.Lock()
		defer callMu.Unlock()
		ctx, cancel := context.WithTimeout(ctx, time.Duration(seconds*float64(time.Second)))
		defer cancel()
		exit, err := enterScreen(ctx, ipc.Name(), false)
		if err != nil {
			return nil, scriptOutput{}, err
		}
		defer exit()
		var out scriptOutputBuffer
		enter := func(name string) (func(), error) {
			if name == ipc.Name() {
				return func() {}, nil // registered above
			}
			return enterScreen(ctx, name, false)
		}
		value, err := jsrun.RunScript(ctx, input.Code, input.Args, &out, ensureDaemon, enter)
		if err != nil {
			if out.Len() > 0 {
				err = errors.New(err.Error() + "\nScript output:\n" + out.String())
			}
			return nil, scriptOutput{}, err
		}
		return nil, scriptOutput{value, out.String(), out.truncated}, nil
	})
}
