package e2e

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func lease(ctx context.Context, s *mcp.ClientSession, input args) error {
	res, err := s.CallTool(ctx, &mcp.CallToolParams{Name: "screen_lease", Arguments: input})
	if err == nil && res.IsError {
		err = &toolErr{res}
	}
	return err
}

type toolErr struct{ res *mcp.CallToolResult }

func (e *toolErr) Error() string {
	if len(e.res.Content) > 0 {
		if text, ok := e.res.Content[0].(*mcp.TextContent); ok {
			return text.Text
		}
	}
	return "tool error"
}

// session opens a long-lived MCP session for agent, as a worker keeps one.
func (e *env) session(agent string) *mcp.ClientSession {
	s, err := e.open(agent)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { _ = s.Close() })
	return s
}

// Two workers each drive their own tab at once, and neither can drive the other's.
func TestWorkersDriveOnlyTheirOwnTabs(t *testing.T) {
	e := setup(t)
	a, b := e.session("worker-a"), e.session("worker-b")
	tabs := map[*mcp.ClientSession]string{}
	for _, s := range []*mcp.ClientSession{a, b} {
		out, err := tool(t.Context(), s, "new_tab", args{"url": e.url})
		if err != nil {
			t.Fatal(err)
		}
		tabs[s], _ = out["targetId"].(string)
	}
	parallel(t, 2, func(i int) error {
		s := []*mcp.ClientSession{a, b}[i]
		for k := range 5 {
			text := strings.Repeat("x", k+i)
			if _, err := tool(t.Context(), s, "fill", args{"selector": "#name", "text": text}); err != nil {
				return err
			}
			if out, err := tool(t.Context(), s, "js", args{"expression": "document.querySelector('#name').value"}); err != nil || out["value"] != text {
				return err
			}
		}
		return nil
	})
	if _, err := tool(t.Context(), b, "js", args{"expression": "1", "tab": tabs[a]}); err == nil || !strings.Contains(err.Error(), "tab_owned") {
		t.Fatalf("worker b drove worker a's tab: %v", err)
	}
	if _, err := tool(t.Context(), b, "close_tab", args{"target": tabs[a]}); err == nil || !strings.Contains(err.Error(), "tab_owned") {
		t.Fatalf("worker b closed worker a's tab: %v", err)
	}
	for s, tab := range tabs {
		if _, err := tool(t.Context(), s, "close_tab", args{"target": tab}); err != nil {
			t.Fatal(err)
		}
	}
}

// One worker takes the screen: the other's running call finishes first, its next
// call waits for the release and then completes.
func TestScreenLeaseHoldsOtherWorkersCalls(t *testing.T) {
	e := setup(t)
	hid, cdp := e.session("hid"), e.session("cdp")
	if _, err := tool(t.Context(), cdp, "new_tab", args{"url": e.url}); err != nil {
		t.Fatal(err)
	}
	running := make(chan error, 1)
	go func() {
		_, err := tool(t.Context(), cdp, "wait", args{"seconds": 1.5})
		running <- err
	}()
	time.Sleep(300 * time.Millisecond) // the wait is in flight
	start := time.Now()
	if err := lease(t.Context(), hid, args{"action": "acquire", "seconds": 30}); err != nil {
		t.Fatal(err)
	}
	if err := <-running; err != nil {
		t.Fatal(err)
	}
	if waited := time.Since(start); waited < time.Second {
		t.Fatalf("lease granted after %s, before the running call ended", waited)
	}
	held := make(chan error, 1)
	go func() {
		_, err := tool(t.Context(), cdp, "fill", args{"selector": "#name", "text": "after"})
		held <- err
	}()
	select {
	case err := <-held:
		t.Fatalf("browser call ran during another worker's lease: %v", err)
	case <-time.After(1500 * time.Millisecond):
	}
	// The holder's own browser calls still run.
	if _, err := tool(t.Context(), hid, "current_tab", nil); err != nil {
		t.Fatal(err)
	}
	if err := lease(t.Context(), hid, args{"action": "release"}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-held:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("browser call did not resume after the release")
	}
	if out, err := tool(t.Context(), cdp, "js", args{"expression": "document.querySelector('#name').value"}); err != nil || out["value"] != "after" {
		t.Fatalf("resumed call: %v (%v)", out, err)
	}
	_, _ = tool(t.Context(), cdp, "close_tab", nil)
}

// A lease ends when its holder's process exits.
func TestScreenLeaseEndsWhenHolderExits(t *testing.T) {
	e := setup(t)
	hid, err := e.open("hid")
	if err != nil {
		t.Fatal(err)
	}
	if err := lease(t.Context(), hid, args{"action": "acquire", "seconds": 300}); err != nil {
		t.Fatal(err)
	}
	cdp := e.session("cdp")
	done := make(chan error, 1)
	go func() {
		_, err := tool(t.Context(), cdp, "current_tab", nil) // reads pass
		if err == nil {
			_, err = tool(t.Context(), cdp, "new_tab", args{"url": e.url})
		}
		done <- err
	}()
	time.Sleep(500 * time.Millisecond)
	_ = hid.Close() // the worker dies
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("lease outlived its holder")
	}
	_, _ = tool(t.Context(), cdp, "close_tab", nil)
}

// After a sign-in under the lease, other workers must re-check before driving their tabs again.
func TestAccountChangeMakesOtherWorkersRecheck(t *testing.T) {
	e := setup(t)
	hid, cdp := e.session("signer"), e.session("reader")
	if _, err := tool(t.Context(), cdp, "new_tab", args{"url": e.url}); err != nil {
		t.Fatal(err)
	}
	if err := lease(t.Context(), hid, args{"action": "acquire"}); err != nil {
		t.Fatal(err)
	}
	if err := lease(t.Context(), hid, args{"action": "release", "account_changed": true}); err != nil {
		t.Fatal(err)
	}
	if _, err := tool(t.Context(), cdp, "js", args{"expression": "1"}); err == nil || !strings.Contains(err.Error(), "account_changed") {
		t.Fatalf("call after another worker's sign-in: %v", err)
	}
	if _, err := tool(t.Context(), cdp, "page_info", nil); err != nil {
		t.Fatalf("re-check read refused: %v", err)
	}
	if _, err := tool(t.Context(), cdp, "account_ack", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := tool(t.Context(), cdp, "js", args{"expression": "1"}); err != nil {
		t.Fatalf("call after the ack: %v", err)
	}
	_, _ = tool(t.Context(), cdp, "close_tab", nil)
}

func TestDialogIsReported(t *testing.T) {
	e := setup(t)
	s := e.session("dialog")
	if _, err := tool(t.Context(), s, "new_tab", args{"url": e.url}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err := tool(t.Context(), s, "js", args{"expression": "alert('hello'), 1"})
	if err == nil || !strings.Contains(err.Error(), `dialog_open`) || !strings.Contains(err.Error(), "hello") || time.Since(start) > 4*time.Second {
		t.Fatalf("dialog: %v after %s", err, time.Since(start))
	}
	if _, err := tool(t.Context(), s, "cdp", args{"method": "Page.handleJavaScriptDialog", "params": args{"accept": true}}); err != nil {
		t.Fatal(err)
	}
	if out, err := tool(t.Context(), s, "js", args{"expression": "2"}); err != nil || out["value"] != float64(2) {
		t.Fatalf("after answering: %v (%v)", out, err)
	}
	_, _ = tool(t.Context(), s, "close_tab", nil)
}

// A helper started with the holder's lease key works inside the lease; other workers still wait.
func TestHelperJoinsTheHoldersLease(t *testing.T) {
	e := setup(t)
	hid, other := e.session("holder"), e.session("other")
	res, err := hid.CallTool(t.Context(), &mcp.CallToolParams{Name: "screen_lease", Arguments: args{"action": "acquire", "seconds": 60}})
	if err != nil || res.IsError {
		t.Fatalf("acquire: %v %v", err, res)
	}
	key, _ := res.StructuredContent.(map[string]any)["lease"].(string)
	if key == "" {
		t.Fatalf("no lease key: %v", res.StructuredContent)
	}
	cmd := e.command(t.Context(), "helper", "mcp")
	cmd.Env = append(cmd.Env, "BH_SCREEN_LEASE="+key)
	helper, err := mcp.NewClient(&mcp.Implementation{Name: "e2e"}, nil).Connect(t.Context(), &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = helper.Close() }()
	waiting := make(chan error, 1)
	go func() { _, err := tool(t.Context(), other, "new_tab", args{"url": e.url}); waiting <- err }()
	start := time.Now()
	if _, err := tool(t.Context(), helper, "new_tab", args{"url": e.url}); err != nil || time.Since(start) > 5*time.Second {
		t.Fatalf("helper inside the lease: %v after %s", err, time.Since(start))
	}
	_, _ = tool(t.Context(), helper, "close_tab", nil)
	_ = helper.Close() // a joined helper's exit leaves the lease to its holder
	select {
	case err := <-waiting:
		t.Fatalf("other worker ran during the lease: %v", err)
	case <-time.After(time.Second):
	}
	if err := lease(t.Context(), hid, args{"action": "release"}); err != nil {
		t.Fatal(err)
	}
	if err := <-waiting; err != nil {
		t.Fatal(err)
	}
	_, _ = tool(t.Context(), other, "close_tab", nil)
}
