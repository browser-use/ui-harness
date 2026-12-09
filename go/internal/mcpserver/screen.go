package mcpserver

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/browser-use/ui-harness/go/internal/helpers"
	"github.com/browser-use/ui-harness/go/internal/ipc"
)

// The daemon holds the screen lease (see daemon/screen.go). Browser tool calls
// register with it and wait while another worker holds the screen; desktop
// tools take the lease for themselves.

// leasePoll is how often a waiting call asks again; it waits as long as the
// lease lasts, until its own caller gives up.
const leasePoll = 100 * time.Millisecond

// autoLease is how long a desktop tool keeps the screen after its last call,
// so a worker's next click or keystroke usually finds it still held.
const autoLease = 10 * time.Second

var errNoLease = errors.New("the running daemon has no screen lease; restart it with browser_restart_daemon")

func screenCall(name string, req map[string]any) (map[string]any, error) {
	req["client"] = helpers.ClientID()
	if helpers.LeaseKey != "" {
		req["lease"] = helpers.LeaseKey
	}
	m, err := ipc.Call(name, 5*time.Second, req)
	if err != nil {
		return nil, err
	}
	// A daemon from before the lease passes unknown requests on to the browser.
	if e, _ := m["error"].(string); strings.HasPrefix(e, "request needs a method") {
		return nil, errNoLease
	}
	return m, nil
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// enterScreen registers one browser tool call with daemon name, waiting while
// another worker holds the screen. The returned func ends the call. A daemon
// that cannot be reached is left to the tool itself to report.
//
//nolint:contextcheck // Daemon IPC has its own deadline; waits between calls use ctx.
func enterScreen(ctx context.Context, name string, readOnly bool) (func(), error) {
	for {
		m, err := screenCall(name, map[string]any{"meta": "screen_enter", "read": readOnly})
		if unreachable(err) || errors.Is(err, errNoLease) {
			// Nothing to share, or a daemon from before the lease: the tool runs as it did.
			return func() {}, nil
		}
		if err != nil {
			return nil, err
		}
		if m["screen_leased"] == true {
			if err := sleep(ctx, leasePoll); err != nil {
				return nil, fmt.Errorf("%v (%w)", m["error"], err)
			}
			continue
		}
		if e, ok := m["error"]; ok {
			return nil, fmt.Errorf("%v", e)
		}
		call, _ := m["call"].(float64)
		helpers.SetToolCall(name, int64(call))
		return func() {
			helpers.SetToolCall(name, 0)
			exitCall(name, map[string]any{"call": call})
		}, nil
	}
}

// acquireScreen takes the screen lease of daemon name for ttl, waiting for
// another holder and for other workers' running browser calls to end.
//
//nolint:contextcheck // Daemon IPC has its own deadline; waits between calls use ctx.
func acquireScreen(ctx context.Context, name string, ttl time.Duration) (key string, err error) {
	for {
		m, err := screenCall(name, map[string]any{"meta": "screen_acquire", "ttl_ms": ttl.Milliseconds()})
		if err != nil {
			return "", err
		}
		if m["granted"] == true {
			key, _ := m["lease"].(string)
			return key, nil
		}
		if e, ok := m["error"]; ok {
			return "", fmt.Errorf("%v", e)
		}
		if err := sleep(ctx, leasePoll); err != nil {
			releaseScreen(name) // drop a pending request; a no-op for another holder's lease
			if h, _ := m["holder"].(string); h != "" {
				return "", fmt.Errorf("screen lease not granted: another worker (%s) holds it (%w)", h, err)
			}
			return "", fmt.Errorf("screen lease not granted: %v browser calls of other workers are still running (%w)", m["busy"], err)
		}
	}
}

func releaseScreen(name string) {
	_, _ = screenCall(name, map[string]any{"meta": "screen_release"})
}

// desktopGate runs before each desktop tool: the ones that move the mouse,
// type or change focus take the screen lease first. Without a running browser
// daemon nothing else drives the screen through ui-harness, so they go ahead.
//
//nolint:contextcheck // Daemon IPC has its own deadline; waits between calls use ctx.
func desktopGate(ctx context.Context, tool string, readOnly bool, args json.RawMessage) (func(), error) {
	nothing := func() {}
	if readOnly {
		return nothing, nil
	}
	name := ipc.Name()
	_, err := acquireScreen(ctx, name, autoLease)
	if unreachable(err) {
		return nothing, nil // no daemon, so no browser work through ui-harness to share the screen with
	}
	if errors.Is(err, errNoLease) {
		_, _ = fmt.Fprintln(os.Stderr, "ui-harness mcp:", tool, "runs without a screen lease:", err)
		return nothing, nil
	}
	if err != nil {
		return nil, err
	}
	var input struct {
		Sensitive bool `json:"sensitive"`
	}
	_ = json.Unmarshal(args, &input)
	if input.Sensitive { // a secret goes in: a sign-in
		if _, err := screenCall(name, map[string]any{"meta": "account_changed"}); err != nil {
			return nil, err
		}
	}
	// While the action runs it counts as a call of the holder, which keeps the
	// lease for as long as it runs, or until this process exits.
	token := rand.Text()
	m, err := screenCall(name, map[string]any{"meta": "screen_enter", "desktop": true, "token": token})
	if err != nil {
		// The daemon may have registered it with the reply lost: end it by its token.
		exitCall(name, map[string]any{"token": token})
		return nil, err
	}
	if e, ok := m["error"]; ok {
		return nil, fmt.Errorf("%v", e)
	}
	return func() { exitCall(name, map[string]any{"call": m["call"]}) }, nil
}

// exitCall ends a registered call. Until the daemon has it, the call holds up
// other workers, so a failed end, even a failed dial, is retried in the
// background for as long as this process lives (its exit ends the call anyway).
func exitCall(name string, ref map[string]any) {
	try := func() bool {
		req := map[string]any{"meta": "screen_exit"}
		for k, v := range ref {
			req[k] = v
		}
		_, err := screenCall(name, req)
		return err == nil || errors.Is(err, errNoLease)
	}
	if try() {
		return
	}
	go func() {
		for wait := 200 * time.Millisecond; !try(); wait = min(2*wait, 5*time.Second) {
			time.Sleep(wait)
		}
	}()
}

// unreachable is a daemon that is not running, as opposed to one that failed to answer.
func unreachable(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial" || errors.Is(err, fs.ErrNotExist)
}

type ackInput struct {
	Browser string `json:"browser,omitempty" jsonschema:"Named daemon whose account change you re-checked. Omit for the default daemon."`
}

type leaseInput struct {
	Action         string   `json:"action" jsonschema:"acquire or release"`
	Seconds        *float64 `json:"seconds,omitempty" jsonschema:"acquire: seconds the lease lasts after your last call. Default 120, maximum 600."`
	AccountChanged bool     `json:"account_changed,omitempty" jsonschema:"release: you signed in or switched accounts, so other workers must re-check theirs."`
}

// registerScreenTools adds screen_lease and browser_account_ack.
//
//nolint:contextcheck // Daemon IPC has its own deadline; waits between calls use ctx.
func registerScreenTools(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "screen_lease",
		Description: "Hold the screen alone across several steps that use the real keyboard, mouse, window focus, OS dialogs or secret entry. " +
			"Desktop tools take it on their own for each call; acquire it for a sequence that must not be interleaved. " +
			"Other workers' browser calls wait while you hold it. A helper process you start with BH_SCREEN_LEASE set to the returned lease acts within it. " +
			"Release it when done, with account_changed if you signed in or switched accounts.",
		OutputSchema: objectSchema,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input leaseInput) (*mcp.CallToolResult, map[string]any, error) {
		name := ipc.Name()
		switch input.Action {
		case "acquire":
			seconds := 120.0
			if input.Seconds != nil {
				seconds = *input.Seconds
			}
			if seconds <= 0 || seconds > 600 {
				return nil, nil, fmt.Errorf("seconds must be more than 0 and at most 600: %g", seconds)
			}
			if err := ensureDaemon(); err != nil {
				return nil, nil, err
			}
			key, err := acquireScreen(ctx, name, time.Duration(seconds*float64(time.Second)))
			if err != nil {
				return nil, nil, err
			}
			// A helper started with BH_SCREEN_LEASE=<lease> acts within this lease.
			return nil, map[string]any{"held": true, "lease": key}, nil
		case "release":
			if input.AccountChanged {
				if m, err := screenCall(name, map[string]any{"meta": "account_changed"}); err != nil {
					return nil, nil, err
				} else if e, ok := m["error"]; ok {
					return nil, nil, fmt.Errorf("%v", e)
				}
			}
			if !ipc.Ping(name, time.Second) {
				return nil, map[string]any{"held": false}, nil
			}
			m, err := screenCall(name, map[string]any{"meta": "screen_release"})
			if err != nil {
				return nil, nil, err
			}
			if e, ok := m["error"]; ok {
				return nil, nil, fmt.Errorf("%v", e)
			}
			return nil, map[string]any{"held": false}, nil
		}
		return nil, nil, fmt.Errorf("action must be acquire or release: %q", input.Action)
	})
	mcp.AddTool(s, &mcp.Tool{
		Name: "browser_account_ack",
		Description: "Confirm you re-checked which account your tabs are signed in to after another worker signed in or switched accounts. " +
			"Until you do, only browser_page_info, browser_screenshot, browser_current_tab and browser_list_tabs work; other browser calls fail with account_changed.",
		OutputSchema: objectSchema,
	}, func(_ context.Context, _ *mcp.CallToolRequest, input ackInput) (*mcp.CallToolResult, map[string]any, error) {
		name := input.Browser
		if name == "" {
			if err := ensureDaemon(); err != nil {
				return nil, nil, err
			}
			name = ipc.Name()
		}
		m, err := screenCall(name, map[string]any{"meta": "account_ack"})
		if err != nil {
			return nil, nil, err
		}
		return nil, map[string]any{"generation": m["generation"]}, nil
	})
}
