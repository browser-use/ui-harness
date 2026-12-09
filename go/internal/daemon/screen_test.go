package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/browser-use/ui-harness/go/internal/cdp"
	"github.com/browser-use/ui-harness/go/internal/proc"
)

func screenReq(d *Daemon, meta, client string, extra ...any) map[string]any {
	req := map[string]any{"meta": meta, "client": client}
	for i := 0; i+1 < len(extra); i += 2 {
		req[extra[i].(string)] = extra[i+1]
	}
	return d.Handle(context.Background(), req, "").(map[string]any)
}

func self() string { return fmt.Sprintf("pid:%d:%s", os.Getpid(), proc.StartTime(os.Getpid())) }

// A lease waits for other workers' running calls, holds back new ones, and frees them on release.
func TestScreenLeaseDrainsAndBlocks(t *testing.T) {
	d := New(Config{Name: "t"}, func(string) {})
	call := screenReq(d, "screen_enter", "a")["call"]
	if call == nil {
		t.Fatal("first call not registered")
	}
	if r := screenReq(d, "screen_acquire", "hid"); r["granted"] != false || r["busy"] != 1 {
		t.Fatalf("lease granted over a running call: %v", r)
	}
	if r := screenReq(d, "screen_enter", "a"); r["screen_leased"] != true {
		t.Fatalf("new call started while a lease waits: %v", r)
	}
	if r := screenReq(d, "screen_acquire", "other"); r["granted"] != false || r["holder"] != "hid" {
		t.Fatalf("second acquirer: %v", r)
	}
	screenReq(d, "screen_exit", "a", "call", call)
	if r := screenReq(d, "screen_acquire", "hid"); r["granted"] != true {
		t.Fatalf("lease not granted after the call ended: %v", r)
	}
	// The holder's own calls and reads by anyone still run; other workers' browser calls do not.
	if r := screenReq(d, "screen_enter", "hid"); r["call"] == nil {
		t.Fatalf("holder refused: %v", r)
	}
	if r := d.Handle(t.Context(), map[string]any{"method": "Runtime.evaluate", "client": "a"}, ""); r.(map[string]any)["screen_leased"] != true {
		t.Fatalf("CDP request ran during another worker's lease: %v", r)
	}
	screenReq(d, "screen_release", "hid")
	if r := screenReq(d, "screen_enter", "a"); r["call"] == nil {
		t.Fatalf("call still refused after release: %v", r)
	}
}

func TestScreenLeaseEndsWithItsHolder(t *testing.T) {
	d := New(Config{Name: "t"}, func(string) {})
	dead := "pid:999999999:gone"
	if r := screenReq(d, "screen_acquire", dead); r["granted"] != true {
		t.Fatalf("acquire: %v", r)
	}
	r := screenReq(d, "screen_enter", "a")
	if r["call"] == nil {
		t.Fatalf("lease of an exited process still blocks: %v", r)
	}
	screenReq(d, "screen_exit", "a", "call", r["call"])
	if r := screenReq(d, "screen_acquire", self(), "ttl_ms", 50); r["granted"] != true {
		t.Fatalf("acquire: %v", r)
	}
	if r := screenReq(d, "screen_enter", "a"); r["screen_leased"] != true {
		t.Fatalf("live lease does not block: %v", r)
	}
	time.Sleep(100 * time.Millisecond)
	if r := screenReq(d, "screen_enter", "a"); r["call"] == nil {
		t.Fatalf("expired lease still blocks: %v", r)
	}
}

// A call of an exited worker never holds up a lease.
func TestScreenLeaseSkipsCallsOfExitedWorkers(t *testing.T) {
	d := New(Config{Name: "t"}, func(string) {})
	screenReq(d, "screen_enter", "pid:999999999:gone")
	if r := screenReq(d, "screen_acquire", "hid"); r["granted"] != true {
		t.Fatalf("lease waits on an exited worker: %v", r)
	}
}

func TestAccountChangeMakesOthersRecheck(t *testing.T) {
	d := New(Config{Name: "t"}, func(string) {})
	screenReq(d, "screen_enter", "a")
	if r := screenReq(d, "account_changed", "hid"); r["error"] == nil {
		t.Fatalf("account change without the lease: %v", r)
	}
	screenReq(d, "screen_acquire", "hid")
	screenReq(d, "screen_exit", "a", "call", 1)
	screenReq(d, "screen_acquire", "hid")
	if r := screenReq(d, "account_changed", "hid"); r["generation"] != 1 {
		t.Fatalf("account change: %v", r)
	}
	screenReq(d, "screen_release", "hid")
	if r := screenReq(d, "screen_enter", "hid"); r["call"] == nil {
		t.Fatalf("the worker that signed in must not re-check: %v", r)
	}
	r := screenReq(d, "screen_enter", "a")
	if r["account_changed"] != 1 || !strings.Contains(fmt.Sprint(r["error"]), "browser_account_ack") {
		t.Fatalf("other worker not told to re-check: %v", r)
	}
	if r := screenReq(d, "screen_enter", "a", "read", true); r["call"] == nil {
		t.Fatalf("reads must work for the re-check: %v", r)
	}
	screenReq(d, "account_ack", "a")
	if r := screenReq(d, "screen_enter", "a"); r["call"] == nil {
		t.Fatalf("still refused after the ack: %v", r)
	}
	if r := screenReq(d, "screen_enter", "new"); r["call"] == nil {
		t.Fatalf("a worker that starts later has nothing to re-check: %v", r)
	}
}

func TestTabsBelongToOneWorker(t *testing.T) {
	d := New(Config{Name: "t"}, func(string) {})
	ctx := t.Context()
	if err := d.claimTab(ctx, "a", "T1"); err != nil {
		t.Fatal(err)
	}
	if err := d.claimTab(ctx, "a", "T1"); err != nil {
		t.Fatalf("owner refused its own tab: %v", err)
	}
	for _, other := range []string{"b", ""} {
		if err := d.claimTab(ctx, other, "T1"); err == nil || !strings.Contains(err.Error(), "tab_owned") {
			t.Fatalf("%q drove a's tab: %v", other, err)
		}
	}
	if err := d.claimTab(ctx, "", "T2"); err != nil || d.ownerOf("T2") != "" {
		t.Fatalf("anonymous use of an unowned tab: %v owner %q", err, d.ownerOf("T2"))
	}
	d.setOwner("T3", "pid:999999999:gone")
	if err := d.claimTab(ctx, "b", "T3"); err != nil || d.ownerOf("T3") != "b" {
		t.Fatalf("tab of an exited worker not reclaimed: %v owner %q", err, d.ownerOf("T3"))
	}
	if r := d.Handle(ctx, map[string]any{"meta": "attach", "target_id": "T1", "agent": "b"}, "").(map[string]any); !strings.Contains(fmt.Sprint(r["error"]), "tab_owned") {
		t.Fatalf("attach to another worker's tab: %v", r)
	}
	if r := d.Handle(ctx, map[string]any{"meta": "claim_tab", "target_id": "T1", "agent": "b"}, "").(map[string]any); r["ok"] != false {
		t.Fatalf("claimed another worker's blank tab: %v", r)
	}
}

// dialTabs connects d to a browser where POPUP was opened by OWNED, and
// Runtime.evaluate raises an alert instead of answering.
func dialTabs(t *testing.T, d *Daemon) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		ctx := context.Background()
		for {
			_, data, err := ws.Read(ctx)
			if err != nil {
				return
			}
			var m struct {
				ID        int64  `json:"id"`
				Method    string `json:"method"`
				SessionID string `json:"sessionId"`
			}
			_ = json.Unmarshal(data, &m)
			res := `{}`
			switch m.Method {
			case "Target.getTargetInfo":
				if strings.Contains(string(data), `"NESTED"`) {
					res = `{"targetInfo":{"targetId":"NESTED","type":"page","openerId":"POPUP"}}`
					break
				}
				if strings.Contains(string(data), "FLAKY") {
					_ = ws.Write(ctx, websocket.MessageText, []byte(fmt.Sprintf(`{"id":%d,"error":{"code":-32000,"message":"Internal error"}}`, m.ID)))
					continue
				}
				res = `{"targetInfo":{"targetId":"POPUP","type":"page","openerId":"OWNED"}}`
			case "Target.createTarget":
				res = `{"targetId":"NEW"}`
			case "Target.attachToTarget":
				res = `{"sessionId":"RAW"}`
			case "Runtime.evaluate":
				event := `{"method":"Page.javascriptDialogOpening","params":{"type":"alert","message":"hi"},"sessionId":"` + m.SessionID + `"}`
				_ = ws.Write(ctx, websocket.MessageText, []byte(event))
				continue
			}
			_ = ws.Write(ctx, websocket.MessageText, []byte(fmt.Sprintf(`{"id":%d,"result":%s}`, m.ID, res)))
		}
	}))
	t.Cleanup(srv.Close)
	c, err := cdp.Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"), time.Second, d.recordEvent)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	d.cdp = c
}

func TestPopupBelongsToItsOpenersWorker(t *testing.T) {
	d := New(Config{Name: "t"}, func(string) {})
	dialTabs(t, d)
	d.setOwner("OWNED", "a")
	if err := d.claimTab(t.Context(), "b", "POPUP"); err == nil {
		t.Fatal("b took a popup of a's tab")
	}
	if err := d.claimTab(t.Context(), "a", "POPUP"); err != nil || d.ownerOf("POPUP") != "a" {
		t.Fatalf("a's popup: %v owner %q", err, d.ownerOf("POPUP"))
	}
	r := d.Handle(t.Context(), map[string]any{"method": "Target.createTarget", "params": map[string]any{"url": "about:blank"}, "agent": "b"}, "").(map[string]any)
	if r["error"] != nil || d.ownerOf("NEW") != "b" {
		t.Fatalf("new tab not owned by its creator: %v owner %q", r, d.ownerOf("NEW"))
	}
}

// A call that raises a native dialog returns a report instead of waiting for an answer.
func TestDialogIsReportedNotLeftBlocking(t *testing.T) {
	d := New(Config{Name: "t"}, func(string) {})
	dialTabs(t, d)
	d.mu.Lock()
	d.session, d.targetID = "S1", "TAB"
	d.mu.Unlock()
	done := make(chan map[string]any, 1)
	go func() {
		done <- d.Handle(t.Context(), map[string]any{"method": "Runtime.evaluate", "params": map[string]any{"expression": "alert('hi')"}}, "").(map[string]any)
	}()
	select {
	case r := <-done:
		if !strings.Contains(fmt.Sprint(r["error"]), `dialog_open: the page opened a JavaScript alert dialog ("hi")`) {
			t.Fatalf("dialog report: %v", r)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("call still blocked by the dialog")
	}
	// Later calls on that tab are told at once; answering the dialog still goes through.
	r := d.Handle(t.Context(), map[string]any{"method": "DOM.getDocument"}, "").(map[string]any)
	if !strings.Contains(fmt.Sprint(r["error"]), "dialog_open") {
		t.Fatalf("call on a frozen tab: %v", r)
	}
	r = d.Handle(t.Context(), map[string]any{"method": "Page.handleJavaScriptDialog", "params": map[string]any{"accept": true}}, "").(map[string]any)
	if r["error"] != nil {
		t.Fatalf("answering the dialog: %v", r)
	}
}

// A session named in a Target.* call is owned like its tab.
func TestDetachNeedsTheSessionsOwner(t *testing.T) {
	d := New(Config{Name: "t"}, func(string) {})
	dialTabs(t, d)
	d.mu.Lock()
	d.tabs["A_TAB"], d.tabTargets["A_SESSION"] = "A_SESSION", "A_TAB"
	d.mu.Unlock()
	d.setOwner("A_TAB", "a")
	r := d.Handle(t.Context(), map[string]any{"method": "Target.detachFromTarget", "params": map[string]any{"sessionId": "A_SESSION"}, "agent": "b"}, "").(map[string]any)
	if !strings.Contains(fmt.Sprint(r["error"]), "tab_owned") {
		t.Fatalf("b detached a's session: %v", r)
	}
}

// While a lease waits for running calls, only those calls' clients reach the browser.
func TestPendingLeaseAdmitsOnlyRunningCalls(t *testing.T) {
	d := New(Config{Name: "t"}, func(string) {})
	dialTabs(t, d)
	screenReq(d, "screen_enter", "running")
	if r := screenReq(d, "screen_acquire", "hid"); r["granted"] != false {
		t.Fatalf("acquire: %v", r)
	}
	create := func(client string, call int) map[string]any {
		return d.Handle(t.Context(), map[string]any{"method": "Target.createTarget", "params": map[string]any{"url": "about:blank"},
			"client": client, "tool_call": call}, "").(map[string]any)
	}
	if r := create("running", 1); r["error"] != nil {
		t.Fatalf("running call refused while it drains: %v", r)
	}
	if r := create("running", 0); r["screen_leased"] != true {
		t.Fatalf("request outside the draining call passed a pending lease: %v", r)
	}
	if r := create("newcomer", 1); r["screen_leased"] != true {
		t.Fatalf("new CDP request passed a pending lease: %v", r)
	}
}

func TestDialogsAreKeptPerTab(t *testing.T) {
	d := New(Config{Name: "t"}, func(string) {})
	s1, s2 := "S1", "S2"
	d.recordEvent("Page.javascriptDialogOpening", json.RawMessage(`{"type":"alert","message":"one"}`), s1)
	d.recordEvent("Page.javascriptDialogOpening", json.RawMessage(`{"type":"confirm","message":"two"}`), s2)
	d.recordEvent("Page.javascriptDialogClosed", json.RawMessage(`{}`), s2)
	r := d.Handle(t.Context(), map[string]any{"meta": "pending_dialog", "session_id": s1}, "").(map[string]any)
	if p, _ := r["dialog"].(json.RawMessage); !strings.Contains(string(p), `"one"`) {
		t.Fatalf("first tab's dialog lost: %v", r)
	}
	if r := d.Handle(t.Context(), map[string]any{"meta": "pending_dialog", "session_id": s2}, "").(map[string]any); r["dialog"] != nil {
		t.Fatalf("closed dialog still reported: %v", r)
	}
}

// A session from a raw attach is owned like its tab; a session the daemon never opened is refused.
func TestRawSessionsAreOwned(t *testing.T) {
	d := New(Config{Name: "t"}, func(string) {})
	dialTabs(t, d)
	cdpCall := func(agent, method string, params map[string]any, sid string) map[string]any {
		req := map[string]any{"method": method, "params": params, "agent": agent}
		if sid != "" {
			req["session_id"] = sid
		}
		return d.Handle(t.Context(), req, "").(map[string]any)
	}
	if r := cdpCall("a", "Target.attachToTarget", map[string]any{"targetId": "A_TAB", "flatten": true}, ""); r["error"] != nil {
		t.Fatal(r)
	}
	if r := cdpCall("b", "Target.detachFromTarget", map[string]any{"sessionId": "RAW"}, ""); !strings.Contains(fmt.Sprint(r["error"]), "tab_owned") {
		t.Fatalf("b detached a's raw session: %v", r)
	}
	if r := cdpCall("b", "DOM.getDocument", nil, "RAW"); !strings.Contains(fmt.Sprint(r["error"]), "tab_owned") {
		t.Fatalf("b drove a's raw session: %v", r)
	}
	if r := cdpCall("a", "DOM.getDocument", nil, "RAW"); r["error"] != nil {
		t.Fatalf("a's own raw session: %v", r)
	}
	if r := cdpCall("a", "DOM.getDocument", nil, "FOREIGN"); !strings.Contains(fmt.Sprint(r["error"]), sessionNotFound) {
		t.Fatalf("unknown session: %v", r)
	}
}

// A desktop action keeps the lease past its time and cannot be released under it.
func TestDesktopActionHoldsTheLease(t *testing.T) {
	d := New(Config{Name: "t"}, func(string) {})
	holder := self()
	if r := screenReq(d, "screen_enter", "other", "desktop", true); r["error"] == nil {
		t.Fatalf("desktop action without the lease: %v", r)
	}
	screenReq(d, "screen_acquire", holder, "ttl_ms", 50)
	action := screenReq(d, "screen_enter", holder, "desktop", true)["call"]
	time.Sleep(100 * time.Millisecond)
	if r := screenReq(d, "screen_enter", "b"); r["screen_leased"] != true {
		t.Fatalf("lease lapsed during a desktop action: %v", r)
	}
	if r := screenReq(d, "screen_release", holder); r["error"] == nil {
		t.Fatalf("released during a desktop action: %v", r)
	}
	screenReq(d, "screen_exit", holder, "call", action)
	if r := screenReq(d, "screen_enter", "b"); r["screen_leased"] != true {
		t.Fatalf("lease ended with the action instead of after its idle time: %v", r)
	}
	time.Sleep(100 * time.Millisecond)
	if r := screenReq(d, "screen_enter", "b"); r["call"] == nil {
		t.Fatalf("lease outlived its idle time: %v", r)
	}
}

// A worker draining all events never takes events of another worker's tab.
func TestDrainLeavesOtherWorkersEvents(t *testing.T) {
	d := New(Config{Name: "t"}, func(string) {})
	d.mu.Lock()
	d.tabTargets["SA"], d.tabTargets["SB"] = "TA", "TB"
	d.mu.Unlock()
	d.setOwner("TA", "a")
	d.setOwner("TB", "b")
	d.recordEvent("Network.requestWillBeSent", json.RawMessage(`{}`), "SA")
	d.recordEvent("Network.requestWillBeSent", json.RawMessage(`{}`), "SB")
	out := d.Handle(t.Context(), map[string]any{"meta": "drain_events", "agent": "a"}, "").(map[string]any)["events"].([]event)
	if len(out) != 1 || *out[0].SessionID != "SA" {
		t.Fatalf("a drained %v", out)
	}
	if len(d.events) != 1 || *d.events[0].SessionID != "SB" {
		t.Fatalf("b's events: %v", d.events)
	}
}

// The daemon reserves a tab before closing or adopting it, so no worker claims it meanwhile.
func TestReservedTabIsNotClaimed(t *testing.T) {
	d := New(Config{Name: "t"}, func(string) {})
	d.setOwner("OWNED", "a")
	if d.reserve("OWNED", "") {
		t.Fatal("reserved a worker's tab")
	}
	if !d.reserve("INSPECT", "") {
		t.Fatal("could not reserve an unowned tab")
	}
	if err := d.claimTab(t.Context(), "b", "INSPECT"); err == nil {
		t.Fatal("b claimed a tab the daemon is closing")
	}
	d.setOwner("INSPECT", "")
	if err := d.claimTab(t.Context(), "b", "INSPECT"); err != nil {
		t.Fatalf("after the reservation: %v", err)
	}
}

// A desktop action that runs past the stale-call limit still holds the lease.
func TestLongDesktopActionKeepsTheLease(t *testing.T) {
	d := New(Config{Name: "t"}, func(string) {})
	holder := self()
	screenReq(d, "screen_acquire", holder, "ttl_ms", 50)
	id := number(screenReq(d, "screen_enter", holder, "desktop", true)["call"])
	age := func(by time.Duration) {
		d.mu.Lock()
		c := d.scr.calls[id]
		c.at = time.Now().Add(-by)
		d.scr.calls[id] = c
		d.mu.Unlock()
	}
	age(2 * staleCall) // started long ago and still running
	time.Sleep(100 * time.Millisecond)
	if r := screenReq(d, "screen_enter", "b"); r["screen_leased"] != true {
		t.Fatalf("long desktop action lost the lease: %v", r)
	}
	screenReq(d, "screen_exit", holder, "call", id)
	time.Sleep(100 * time.Millisecond)
	if r := screenReq(d, "screen_enter", "b"); r["call"] == nil {
		t.Fatalf("ended desktop action still holds the lease: %v", r)
	}
}

// A browser-level message of a non-flat session belongs to that session's worker.
func TestBrowserLevelSessionEventsAreOwned(t *testing.T) {
	d := New(Config{Name: "t"}, func(string) {})
	d.mu.Lock()
	d.tabTargets["SB"] = "TB"
	d.mu.Unlock()
	d.setOwner("TB", "b")
	d.recordEvent("Target.receivedMessageFromTarget", json.RawMessage(`{"sessionId":"SB","message":"private"}`), "")
	d.recordEvent("Target.targetInfoChanged", json.RawMessage(`{"targetInfo":{"targetId":"TB"}}`), "")
	out := d.Handle(t.Context(), map[string]any{"meta": "drain_events", "agent": "a"}, "").(map[string]any)["events"].([]event)
	if len(out) != 0 {
		t.Fatalf("a drained b's browser-level events: %v", out)
	}
}

// An event keeps the owner its tab had, even after the session detaches.
func TestDrainAfterDetachKeepsOwnership(t *testing.T) {
	d := New(Config{Name: "t"}, func(string) {})
	d.mu.Lock()
	d.tabTargets["SB"] = "TB"
	d.mu.Unlock()
	d.setOwner("TB", "b")
	d.recordEvent("Network.requestWillBeSent", json.RawMessage(`{}`), "SB")
	d.recordEvent("Target.detachedFromTarget", json.RawMessage(`{"sessionId":"SB"}`), "")
	out := d.Handle(t.Context(), map[string]any{"meta": "drain_events", "agent": "a"}, "").(map[string]any)["events"].([]event)
	for _, e := range out {
		if e.SessionID != nil && *e.SessionID == "SB" {
			t.Fatalf("a drained b's event after b's session detached: %v", out)
		}
	}
}

// A Target.* call naming another worker's session is refused even when it also names an own tab.
func TestConflictingTargetAndSession(t *testing.T) {
	d := New(Config{Name: "t"}, func(string) {})
	dialTabs(t, d)
	d.mu.Lock()
	d.tabTargets["VICTIM"] = "TA"
	d.mu.Unlock()
	d.setOwner("TA", "a")
	d.setOwner("TB", "b")
	r := d.Handle(t.Context(), map[string]any{"method": "Target.detachFromTarget",
		"params": map[string]any{"targetId": "TB", "sessionId": "VICTIM"}, "agent": "b"}, "").(map[string]any)
	if !strings.Contains(fmt.Sprint(r["error"]), "tab_owned") {
		t.Fatalf("b reached a's session through its own tab: %v", r)
	}
}

// An event recorded before its session was mapped is owned once the mapping exists.
func TestEventBeforeAttachReplyIsOwned(t *testing.T) {
	d := New(Config{Name: "t"}, func(string) {})
	d.setOwner("TB", "b")
	d.recordEvent("Runtime.consoleAPICalled", json.RawMessage(`{}`), "SB") // before the attach reply
	if out := d.Handle(t.Context(), map[string]any{"meta": "drain_events", "agent": "a"}, "").(map[string]any)["events"].([]event); len(out) != 0 {
		t.Fatalf("a drained an event of a session not mapped yet: %v", out)
	}
	d.mu.Lock()
	d.tabTargets["SB"] = "TB"
	d.mu.Unlock()
	out := d.Handle(t.Context(), map[string]any{"meta": "drain_events", "agent": "a"}, "").(map[string]any)["events"].([]event)
	if len(out) != 0 {
		t.Fatalf("a drained b's early event: %v", out)
	}
}

// A tab whose opener cannot be checked is not claimed.
func TestUncheckedTabIsNotClaimed(t *testing.T) {
	d := New(Config{Name: "t"}, func(string) {})
	dialTabs(t, d)
	if err := d.claimTab(t.Context(), "b", "FLAKY"); err == nil || d.ownerOf("FLAKY") != "" {
		t.Fatalf("claimed a tab whose opener lookup failed: %v owner %q", err, d.ownerOf("FLAKY"))
	}
}

// A target event that arrives before its creation reply goes to its creator, not to whoever drains first.
func TestTargetEventBeforeCreateReply(t *testing.T) {
	d := New(Config{Name: "t"}, func(string) {})
	d.scr.creating = 1 // b's createTarget is in flight
	d.recordEvent("Target.targetCreated", json.RawMessage(`{"targetInfo":{"targetId":"NEWTAB","url":"https://b.example/secret"}}`), "")
	if out := d.Handle(t.Context(), map[string]any{"meta": "drain_events", "agent": "a"}, "").(map[string]any)["events"].([]event); len(out) != 0 {
		t.Fatalf("a drained b's tab event before its creation reply: %v", out)
	}
	d.setOwner("NEWTAB", "b")
	d.scr.creating = 0
	if out := d.Handle(t.Context(), map[string]any{"meta": "drain_events", "agent": "a"}, "").(map[string]any)["events"].([]event); len(out) != 0 {
		t.Fatalf("a drained b's tab event: %v", out)
	}
	if out := d.Handle(t.Context(), map[string]any{"meta": "drain_events", "agent": "b"}, "").(map[string]any)["events"].([]event); len(out) != 1 {
		t.Fatalf("b's own tab event: %v", out)
	}
}

// Target events of a popup, or of a tab already closed, still go only to their worker.
func TestTargetEventsStayWithTheirWorker(t *testing.T) {
	d := New(Config{Name: "t"}, func(string) {})
	dialTabs(t, d)
	d.setOwner("BTAB", "b")
	d.recordEvent("Target.targetCreated", json.RawMessage(`{"targetInfo":{"targetId":"POP","openerId":"BTAB","url":"https://b.example/popup"}}`), "")
	d.scr.creating = 1
	d.recordEvent("Target.targetCreated", json.RawMessage(`{"targetInfo":{"targetId":"MADE","url":"https://b.example/made"}}`), "")
	d.setOwner("MADE", "b")
	d.scr.creating = 0
	if r := d.Handle(t.Context(), map[string]any{"method": "Target.closeTarget", "params": map[string]any{"targetId": "MADE"}, "agent": "b"}, "").(map[string]any); r["error"] != nil {
		t.Fatal(r)
	}
	if out := d.Handle(t.Context(), map[string]any{"meta": "drain_events", "agent": "a"}, "").(map[string]any)["events"].([]event); len(out) != 0 {
		t.Fatalf("a drained b's target events: %v", out)
	}
}

// A popup of a popup belongs to the worker owning the first tab up the chain.
func TestNestedPopupBelongsToTheChainsOwner(t *testing.T) {
	d := New(Config{Name: "t"}, func(string) {})
	dialTabs(t, d) // NESTED was opened by POPUP, which was opened by OWNED
	d.setOwner("OWNED", "a")
	if err := d.claimTab(t.Context(), "b", "NESTED"); err == nil {
		t.Fatal("b claimed a popup of a's popup")
	}
	if err := d.claimTab(t.Context(), "a", "NESTED"); err != nil {
		t.Fatal(err)
	}
}

// Popup events follow the owner up the opener chain, even one assigned after they were recorded.
func TestPopupEventsKeepTheirOwner(t *testing.T) {
	d := New(Config{Name: "t"}, func(string) {})
	d.scr.creating = 1 // b's createTarget for T is in flight
	d.recordEvent("Target.targetCreated", json.RawMessage(`{"targetInfo":{"targetId":"P","openerId":"T"}}`), "")
	d.recordEvent("Target.targetCreated", json.RawMessage(`{"targetInfo":{"targetId":"Q","openerId":"P","url":"https://secret"}}`), "")
	d.setOwner("T", "b")
	d.scr.creating = 0
	d.recordEvent("Target.targetDestroyed", json.RawMessage(`{"targetId":"Q"}`), "")
	if out := d.Handle(t.Context(), map[string]any{"meta": "drain_events", "agent": "a"}, "").(map[string]any)["events"].([]event); len(out) != 0 {
		t.Fatalf("a drained b's popup events: %v", out)
	}
	if out := d.Handle(t.Context(), map[string]any{"meta": "drain_events", "agent": "b"}, "").(map[string]any)["events"].([]event); len(out) != 3 {
		t.Fatalf("b's popup events: %v", out)
	}
}

// A desktop call whose enter reply was lost is ended by the client's token.
func TestLostDesktopEnterReplyEndsByToken(t *testing.T) {
	d := New(Config{Name: "t"}, func(string) {})
	holder := self()
	screenReq(d, "screen_acquire", holder, "ttl_ms", 50)
	screenReq(d, "screen_enter", holder, "desktop", true, "token", "tok") // reply lost
	screenReq(d, "screen_exit", "intruder", "token", "tok")               // not its call
	if r := screenReq(d, "screen_release", holder); r["error"] == nil {
		t.Fatal("another client ended the call")
	}
	screenReq(d, "screen_exit", holder, "token", "tok")
	if r := screenReq(d, "screen_release", holder); r["error"] != nil {
		t.Fatalf("call still held after its token ended it: %v", r)
	}
}

// The daemon never reserves a popup of a live worker's tab.
func TestReserveSkipsPopupsOfOwnedTabs(t *testing.T) {
	d := New(Config{Name: "t"}, func(string) {})
	d.setOwner("BTAB", "b")
	d.recordEvent("Target.targetCreated", json.RawMessage(`{"targetInfo":{"targetId":"POP","openerId":"BTAB"}}`), "")
	if d.reserve("POP", "") {
		t.Fatal("reserved b's popup")
	}
}

// An early popup event, unowned when recorded, goes to its opener's owner claimed since.
func TestEarlyPopupEventFollowsLaterClaim(t *testing.T) {
	d := New(Config{Name: "t"}, func(string) {})
	d.recordEvent("Target.targetCreated", json.RawMessage(`{"targetInfo":{"targetId":"POP","openerId":"OPENER","url":"https://secret"}}`), "")
	d.setOwner("OPENER", "b")
	if out := d.Handle(t.Context(), map[string]any{"meta": "drain_events", "agent": "a"}, "").(map[string]any)["events"].([]event); len(out) != 0 {
		t.Fatalf("a drained b's early popup event: %v", out)
	}
}

// An end by token that overtakes its enter makes the daemon refuse that enter.
func TestTokenEndBeforeEnter(t *testing.T) {
	d := New(Config{Name: "t"}, func(string) {})
	holder := self()
	screenReq(d, "screen_acquire", holder, "ttl_ms", 50)
	screenReq(d, "screen_exit", holder, "token", "late")
	if r := screenReq(d, "screen_enter", holder, "desktop", true, "token", "late"); r["error"] == nil {
		t.Fatalf("late enter registered after its end: %v", r)
	}
	if r := screenReq(d, "screen_release", holder); r["error"] != nil {
		t.Fatalf("lease stuck: %v", r)
	}
}

// Snapshot openers and popup sessions count for ownership too.
func TestPopupOwnershipWithoutDiscovery(t *testing.T) {
	d := New(Config{Name: "t"}, func(string) {})
	d.setOwner("BTAB", "b")
	if d.reserve("POP", "BTAB") {
		t.Fatal("reserved b's popup known only from the target list")
	}
	d.recordEvent("Target.targetCreated", json.RawMessage(`{"targetInfo":{"targetId":"POP2","openerId":"LATER"}}`), "")
	d.mu.Lock()
	d.tabTargets["PS"] = "POP2"
	d.mu.Unlock()
	d.recordEvent("Runtime.consoleAPICalled", json.RawMessage(`{}`), "PS")
	d.setOwner("LATER", "b")
	if out := d.Handle(t.Context(), map[string]any{"meta": "drain_events", "agent": "a"}, "").(map[string]any)["events"].([]event); len(out) != 0 {
		t.Fatalf("a drained b's popup session events: %v", out)
	}
}

// A process presenting the lease key acts as the holder; nobody else does, and the key ends with the lease.
func TestLeaseKeyJoinsTheHolder(t *testing.T) {
	d := New(Config{Name: "t"}, func(string) {})
	dialTabs(t, d)
	holder := self()
	r := screenReq(d, "screen_acquire", holder)
	key, _ := r["lease"].(string)
	if r["granted"] != true || key == "" {
		t.Fatalf("acquire: %v", r)
	}
	if r := screenReq(d, "screen_enter", "helper", "lease", key, "desktop", true); r["call"] == nil {
		t.Fatalf("helper with the key refused: %v", r)
	}
	if r := d.Handle(t.Context(), map[string]any{"method": "Target.createTarget", "client": "helper", "lease": key}, "").(map[string]any); r["screen_leased"] == true {
		t.Fatalf("helper's CDP request refused: %v", r)
	}
	if r := screenReq(d, "screen_enter", "other", "lease", "wrong"); r["screen_leased"] != true {
		t.Fatalf("wrong key admitted: %v", r)
	}
	d.mu.Lock()
	d.scr.calls = map[int64]toolCall{}
	d.mu.Unlock()
	screenReq(d, "screen_release", holder)
	if r := screenReq(d, "screen_acquire", "other"); r["granted"] != true {
		t.Fatalf("acquire after release: %v", r)
	}
	if r := screenReq(d, "screen_enter", "helper", "lease", key); r["screen_leased"] != true {
		t.Fatalf("old key still counts: %v", r)
	}
}

// A joined helper that dies mid-action does not hold the screen.
func TestDeadHelperFreesTheLease(t *testing.T) {
	d := New(Config{Name: "t"}, func(string) {})
	holder := self()
	key, _ := screenReq(d, "screen_acquire", holder, "ttl_ms", 50)["lease"].(string)
	screenReq(d, "screen_enter", "pid:999999999:gone", "lease", key, "desktop", true) // then it dies
	time.Sleep(100 * time.Millisecond)
	if r := screenReq(d, "screen_release", holder); r["error"] != nil {
		t.Fatalf("dead helper's action blocks release: %v", r)
	}
}
