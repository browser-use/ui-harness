package daemon

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/browser-use/ui-harness/go/internal/proc"
)

// Several workers share one browser and one screen. Browser tools run in
// parallel, each worker in its own tabs; real keyboard and mouse input holds
// the screen alone. The daemon is the one place that state lives:
//   - a screen lease, granted once other workers' in-flight tool calls end;
//   - the owner of each tab;
//   - an account generation, bumped when a lease holder signs in or switches accounts.
//
// Clients are processes ("pid:<pid>:<start>", from helpers.ClientID); an owner
// that is such a process loses its lease and tabs when the process exits.

const (
	// staleCall drops a tool call whose client never reported its end, so a
	// lease cannot wait on it forever.
	staleCall = 15 * time.Minute
	// pendingTTL keeps a lease request alive between the acquirer's polls.
	pendingTTL = 5 * time.Second
	maxLease   = 10 * time.Minute
)

type toolCall struct {
	client  string
	at      time.Time
	desktop bool   // a desktop action of the holder: the lease lasts until it ends
	token   string // the client's own name for the call, to end it if the reply was lost
	proc    string // the process that made it: a helper joined to the lease, or client itself
}

// maxEnded bounds the tokens of calls ended before their enter arrived.
const maxEnded = 256

type screen struct {
	holder   string // client holding the lease, or waiting for it while calls drain
	granted  bool
	until    time.Time
	ttl      time.Duration // renewed by each of the holder's calls
	calls    map[int64]toolCall
	next     int64
	gen      int
	seen     map[string]int    // client -> account generation it last confirmed
	owners   map[string]string // targetId -> owning agent
	creating int               // Target.createTarget calls awaiting their reply
	openers  map[string]string // targetId -> the tab that opened it, from Target events
	ended    map[string]bool   // tokens ended before their enter arrived: that enter is refused
	key      string            // the granted lease's key: a process presenting it acts as the holder
}

// clientLocked is who a request comes from: the lease holder when it presents
// the lease key (a helper process the holder started), else its own client. Caller holds d.mu.
func (d *Daemon) clientLocked(req map[string]any) string {
	client, _ := req["client"].(string)
	if key, _ := req["lease"].(string); key != "" && key == d.scr.key && d.scr.holder != "" {
		return d.scr.holder
	}
	return client
}

// alive is false only for a "pid:" identity whose process has exited (or whose PID was reused).
func alive(id string) bool {
	rest, ok := strings.CutPrefix(id, "pid:")
	if !ok {
		return true
	}
	pidText, start, _ := strings.Cut(rest, ":")
	pid, err := strconv.Atoi(pidText)
	if err != nil || pid <= 0 {
		return true
	}
	if !proc.Alive(pid) {
		return false
	}
	got := starts.get(pid)
	return start == "" || got == "" || got == start
}

// starts caches process start times: on macOS each lookup runs ps, and
// liveness is checked under d.mu on every tool call.
var starts = startCache{lookup: proc.StartTime, seen: map[int]startSeen{}}

type startSeen struct {
	start string
	at    time.Time
}

type startCache struct {
	mu     sync.Mutex
	lookup func(pid int) string
	seen   map[int]startSeen
}

// get re-reads a start time at most every 30 s: a PID is reused only after its process exits.
func (c *startCache) get(pid int) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if s, ok := c.seen[pid]; ok && time.Since(s.at) < 30*time.Second {
		return s.start
	}
	if len(c.seen) > 1024 {
		clear(c.seen)
	}
	start := c.lookup(pid)
	c.seen[pid] = startSeen{start, time.Now()}
	return start
}

// number reads an integer request field: json.Number from IPC, or a Go number in tests.
func number(v any) int64 {
	switch n := v.(type) {
	case json.Number:
		i, _ := n.Int64()
		return i
	case int:
		return int64(n)
	case int64:
		return n
	case float64:
		return int64(n)
	}
	return 0
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// holderLocked is the live lease holder (granted or draining), clearing an expired or dead one. Caller holds d.mu.
func (d *Daemon) holderLocked(now time.Time) string {
	s := &d.scr
	if s.holder != "" && (!alive(s.holder) || now.After(s.until) && !d.desktopBusyLocked()) {
		d.logf(fmt.Sprintf("screen lease of %s ended (expired or exited)", s.holder))
		s.holder, s.granted, s.until, s.ttl, s.key = "", false, time.Time{}, 0, ""
	}
	return s.holder
}

// desktopBusyLocked is whether the holder's desktop action is still running. Caller holds d.mu.
func (d *Daemon) desktopBusyLocked() bool {
	for _, c := range d.scr.calls {
		if c.desktop && c.client == d.scr.holder && alive(c.proc) {
			return true
		}
	}
	return false
}

// busyLocked counts live tool calls of clients other than client. Caller holds d.mu.
func (d *Daemon) busyLocked(client string, now time.Time) int {
	n := 0
	for id, c := range d.scr.calls {
		// A desktop action stays while its process lives, however long the native
		// call runs; its process retries a lost end until the daemon has it.
		// A call ends with the process that made it, a helper joined to the lease included.
		if !c.desktop && now.Sub(c.at) > staleCall || !alive(c.client) || !alive(c.proc) {
			delete(d.scr.calls, id)
			continue
		}
		if c.client != client {
			n++
		}
	}
	return n
}

func leasedError(holder string) map[string]any {
	return map[string]any{"error": "screen_leased: another worker (" + holder + ") is using the real keyboard, mouse or screen; " +
		"browser calls wait until it is done", "screen_leased": true, "holder": holder}
}

func (d *Daemon) accountChangedError(gen int) map[string]any {
	return map[string]any{"error": fmt.Sprintf("account_changed: another worker signed in or switched accounts on this browser "+
		"(account generation %d). Check which account each of your tabs now shows (browser_page_info and browser_screenshot still work), "+
		"then call browser_account_ack", gen),
		"account_changed": gen}
}

// leaseGate refuses a CDP request while another client holds the lease. While
// it waits for running tool calls to end, only requests made by those calls get
// through. Caller does not hold d.mu.
func (d *Daemon) leaseGate(client string, call int64, now time.Time) map[string]any {
	d.mu.Lock()
	defer d.mu.Unlock()
	h := d.holderLocked(now)
	if h == "" || h == client {
		return nil
	}
	if c, ok := d.scr.calls[call]; ok && !d.scr.granted && c.client == client {
		return nil
	}
	return leasedError(h)
}

func (d *Daemon) handleScreen(meta string, req map[string]any) map[string]any {
	now := time.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	d.holderLocked(now) // an expired lease's key no longer counts
	client := d.clientLocked(req)
	if client == "" && meta != "screen_status" && meta != "screen_exit" {
		return map[string]any{"error": meta + " needs a client"}
	}
	s := &d.scr
	if s.calls == nil {
		s.calls, s.seen = map[int64]toolCall{}, map[string]int{}
	}
	holder := d.holderLocked(now)
	switch meta {
	case "screen_enter": // a tool call starts
		desktop := req["desktop"] == true
		if holder != "" && holder != client {
			return leasedError(holder)
		}
		if desktop && (holder != client || !s.granted) {
			return map[string]any{"error": "a desktop action needs the screen lease"}
		}
		if seen, ok := s.seen[client]; !ok {
			s.seen[client] = s.gen
		} else if seen < s.gen && req["read"] != true && !desktop { // reads let it re-check
			return d.accountChangedError(s.gen)
		}
		if holder == client && s.granted {
			s.until = later(s.until, now.Add(s.ttl))
		}
		s.next++
		token, _ := req["token"].(string)
		if token != "" && s.ended[client+" "+token] {
			delete(s.ended, client+" "+token)
			return map[string]any{"error": "this call was already ended"}
		}
		proc, _ := req["client"].(string)
		s.calls[s.next] = toolCall{client, now, desktop, token, proc}
		return map[string]any{"call": s.next}
	case "screen_exit": // by call id, or by the client's token when the enter reply was lost
		token, _ := req["token"].(string)
		found := false
		defer func() {
			if token != "" && !found { // the enter may still arrive: refuse it then
				if len(s.ended) >= maxEnded || s.ended == nil {
					s.ended = map[string]bool{}
				}
				s.ended[client+" "+token] = true
			}
		}()
		for id, c := range s.calls {
			if id != number(req["call"]) && (token == "" || c.token != token || c.client != client) {
				continue
			}
			if c.desktop && c.client == holder {
				s.until = later(s.until, now.Add(s.ttl)) // idle time counts from the action's end
			}
			found = true
			delete(s.calls, id)
		}
		return map[string]any{"ok": true}
	case "screen_acquire": // polled until granted
		if holder != "" && holder != client {
			return map[string]any{"granted": false, "holder": holder}
		}
		ttl := maxLease
		if ms := number(req["ttl_ms"]); ms > 0 {
			ttl = min(time.Duration(ms)*time.Millisecond, maxLease)
		}
		if holder == "" {
			d.logf("screen lease requested by " + client)
		}
		s.holder = client
		busy := d.busyLocked(client, now)
		if busy > 0 && !s.granted {
			s.until = now.Add(pendingTTL) // new calls wait; running ones finish
			return map[string]any{"granted": false, "busy": busy}
		}
		if !s.granted {
			d.logf("screen lease granted to " + client)
			s.key = rand.Text()
		}
		if s.granted {
			ttl = max(ttl, s.ttl)
		}
		s.granted, s.ttl = true, ttl
		s.until = later(s.until, now.Add(ttl))
		if _, ok := s.seen[client]; !ok {
			s.seen[client] = s.gen
		}
		return map[string]any{"granted": true, "until_ms": s.until.UnixMilli(), "lease": s.key}
	case "screen_release":
		if holder == client && d.desktopBusyLocked() {
			return map[string]any{"error": "a desktop action of this worker is still running; release after it ends"}
		}
		if holder == client {
			s.holder, s.granted, s.until, s.ttl, s.key = "", false, time.Time{}, 0, ""
			d.logf("screen lease released by " + client)
		}
		return map[string]any{"ok": true}
	case "account_changed": // the holder signed in or switched accounts
		if holder != client || !s.granted {
			return map[string]any{"error": "account_changed needs the screen lease"}
		}
		s.gen++
		s.seen[client] = s.gen
		d.logf(fmt.Sprintf("account generation %d (by %s)", s.gen, client))
		return map[string]any{"generation": s.gen}
	case "account_ack":
		s.seen[client] = s.gen
		return map[string]any{"generation": s.gen}
	case "screen_status":
		return map[string]any{"holder": nullable(holder), "granted": s.granted, "generation": s.gen, "calls": len(s.calls)}
	}
	return map[string]any{"error": "unknown screen request " + meta}
}

// ownerOf is the agent that owns tid ("" if none), forgetting an owner that exited. Caller does not hold d.mu.
func (d *Daemon) ownerOf(tid string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	owner := d.scr.owners[tid]
	if owner != "" && !alive(owner) {
		delete(d.scr.owners, tid)
		owner = ""
	}
	return owner
}

// reserveOwner holds a tab for the daemon itself while it closes or adopts it.
const reserveOwner = "daemon"

// reserve marks an unowned tab as the daemon's, so no worker claims it between
// the check and the daemon's action. Release it with setOwner(tid, "").
func (d *Daemon) reserve(tid, opener string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	// A popup's owner too, by remembered links or by the opener the target list gives.
	for _, t := range []string{tid, opener} {
		if o := d.chainOwnerLocked(t); o != "" && alive(o) {
			return false
		}
	}
	if d.scr.owners == nil {
		d.scr.owners = map[string]string{}
	}
	d.scr.owners[tid] = reserveOwner
	return true
}

// ownerOfSessionLocked is the worker owning the tab session sid shows ("" if
// none); known is false for a session the daemon has not mapped yet, such as
// one whose attach reply has not arrived. Caller holds d.mu.
func (d *Daemon) ownerOfSessionLocked(sid *string) (owner string, known bool) {
	if sid == nil {
		return "", true
	}
	tid, known := d.tabTargets[*sid]
	if *sid == d.session {
		tid, known = d.targetID, true
	}
	return d.chainOwnerLocked(tid), known
}

// eventOwnerLocked is the worker an event belongs to: by its session, or for a
// browser-level Target event (such as a non-flat session's message), by the
// session or tab it names. Caller holds d.mu.
func (d *Daemon) eventOwnerLocked(sid *string, params json.RawMessage) (owner string, known bool) {
	if sid != nil {
		return d.ownerOfSessionLocked(sid)
	}
	var p struct {
		SessionID  string `json:"sessionId"`
		TargetID   string `json:"targetId"`
		TargetInfo struct {
			TargetID string `json:"targetId"`
			OpenerID string `json:"openerId"`
		} `json:"targetInfo"`
	}
	if json.Unmarshal(params, &p) != nil {
		return "", true
	}
	if p.SessionID != "" {
		if o, known := d.ownerOfSessionLocked(&p.SessionID); o != "" || !known {
			return o, known
		}
	}
	if p.TargetID == "" {
		p.TargetID = p.TargetInfo.TargetID
	}
	o := d.chainOwnerLocked(p.TargetID) // a popup belongs to its opener's owner
	// A tab may be named before the reply that gives it to its creator.
	return o, o != "" || p.TargetID == "" || d.scr.creating == 0
}

// noteOpenerLocked remembers which tab opened a tab Chrome reports, so a
// popup's events follow the owner up its opener chain, even an owner assigned
// later. Caller holds d.mu.
func (d *Daemon) noteOpenerLocked(method string, params json.RawMessage) {
	if method != "Target.targetCreated" && method != "Target.targetInfoChanged" {
		return
	}
	var p struct {
		TargetInfo struct {
			TargetID string `json:"targetId"`
			OpenerID string `json:"openerId"`
		} `json:"targetInfo"`
	}
	if json.Unmarshal(params, &p) != nil || p.TargetInfo.OpenerID == "" || p.TargetInfo.TargetID == "" {
		return
	}
	if d.scr.openers == nil {
		d.scr.openers = map[string]string{}
	}
	d.scr.openers[p.TargetInfo.TargetID] = p.TargetInfo.OpenerID
}

// chainOwnerLocked is the owner of tid or of the first owned tab up its opener chain. Caller holds d.mu.
func (d *Daemon) chainOwnerLocked(tid string) string {
	for depth := 0; tid != "" && depth < 16; depth++ {
		if o := d.scr.owners[tid]; o != "" {
			return o
		}
		tid = d.scr.openers[tid]
	}
	return ""
}

// foreign is whether something owned by owner belongs to another live worker than agent.
func foreign(owner, agent string) bool {
	return owner != "" && owner != reserveOwner && owner != agent && alive(owner)
}

func (d *Daemon) setOwner(tid, agent string) {
	if tid == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if agent == "" {
		delete(d.scr.owners, tid)
		return
	}
	if d.scr.owners == nil {
		d.scr.owners = map[string]string{}
	}
	d.scr.owners[tid] = agent
}

func ownedError(tid string) error {
	return fmt.Errorf("tab_owned: tab %s belongs to another worker; open your own with browser_new_tab", tid)
}

// claimTab lets agent drive tid: its own tab, or an unowned one, which becomes
// its own. A popup belongs to its opener's owner. An anonymous agent ("") may
// drive unowned tabs without claiming them.
func (d *Daemon) claimTab(ctx context.Context, agent, tid string) error {
	if tid == "" {
		return nil
	}
	owner := d.ownerOf(tid)
	if owner == agent {
		return nil
	}
	if owner != "" {
		return ownedError(tid)
	}
	if d.cdp != nil {
		// A popup, or a popup of a popup, belongs to the owner of the first owned tab up its opener chain.
		for cur, depth := tid, 0; depth < 16; depth++ {
			info, err := d.targetInfo(ctx, cur)
			if err != nil {
				if strings.Contains(err.Error(), "No target with given id") {
					break // a closed tab: the call fails, or recovers, on its own
				}
				return fmt.Errorf("check tab %s: %w", tid, err) // without the opener, a popup's owner is unknown
			}
			if info.OpenerID == "" {
				break
			}
			if o := d.ownerOf(info.OpenerID); o != "" {
				if o != agent {
					return ownedError(tid)
				}
				break
			}
			cur = info.OpenerID
		}
	}
	if agent == "" {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.scr.owners == nil {
		d.scr.owners = map[string]string{}
	}
	if o := d.scr.owners[tid]; o != "" && o != agent {
		return ownedError(tid)
	}
	d.scr.owners[tid] = agent
	return nil
}

// targetOf is the tab a relayed request acts on; ok is false for a session
// the daemon did not open, whose tab, and so owner, is unknown.
func (d *Daemon) targetOf(method string, params any, sid string) (tid string, ok bool) {
	if strings.HasPrefix(method, "Target.") {
		switch method {
		case "Target.getTargets", "Target.getTargetInfo", "Target.createTarget", "Target.setDiscoverTargets":
			return "", true
		}
		p, _ := params.(map[string]any)
		if tid, _ := p["targetId"].(string); tid != "" {
			return tid, true
		}
		// detachFromTarget and sendMessageToTarget name a session instead.
		sid, _ = p["sessionId"].(string)
	}
	if sid == "" {
		return "", true
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if sid == d.session {
		return d.targetID, true
	}
	tid, ok = d.tabTargets[sid]
	return tid, ok
}

// dialogError reports a native dialog that blocks a call on its tab.
func dialogError(params json.RawMessage) map[string]any {
	var p struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(params, &p)
	return map[string]any{"error": fmt.Sprintf("dialog_open: the page opened a JavaScript %s dialog (%q) and is frozen until it is answered; "+
		"accept or dismiss it with browser_cdp Page.handleJavaScriptDialog", p.Type, p.Message), "dialog": params}
}

// watchDialog delivers the next dialog that opens on sid.
func (d *Daemon) watchDialog(sid string) (chan json.RawMessage, func()) {
	ch := make(chan json.RawMessage, 1)
	d.mu.Lock()
	if d.dialogWatch == nil {
		d.dialogWatch = map[chan json.RawMessage]string{}
	}
	d.dialogWatch[ch] = sid
	d.mu.Unlock()
	return ch, func() {
		d.mu.Lock()
		delete(d.dialogWatch, ch)
		d.mu.Unlock()
	}
}
