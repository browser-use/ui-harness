// Package live runs a realtime desktop session through a relay.
package live

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/browser-use/ui-harness/go/internal/livewire"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

type options struct {
	url, token, proxyToken, text string
	saveName, saveFolder         string
	fps                          float64
	speech                       []utterance
	timeline, frameStream        io.Writer
	browser                      []string
	chromePID                    int32
	mic, voice, privacyCheck     bool
	preflightOnly, captureFrame  bool
}

type timeline struct {
	mu     sync.Mutex
	start  time.Time
	enc    *json.Encoder
	tokens []string
}

type timelineEvent struct {
	Event     string             `json:"event"`
	AtMS      int64              `json:"at_ms"`
	UnixMS    int64              `json:"unix_ms"`
	Input     string             `json:"input,omitempty"`
	Tool      string             `json:"tool,omitempty"`
	LatencyMS *int64             `json:"latency_ms,omitempty"`
	OK        *bool              `json:"ok,omitempty"`
	Summary   string             `json:"summary,omitempty"`
	Error     string             `json:"error,omitempty"`
	Position  *livewire.Position `json:"position,omitempty"`
}

func (t *timeline) record(event timelineEvent) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	event.AtMS = now.Sub(t.start).Milliseconds()
	event.UnixMS = now.UnixMilli()
	if err := t.enc.Encode(event); err != nil {
		return errors.New("cannot write timeline")
	}
	return nil
}

type work struct {
	call      livewire.Call
	ctx       context.Context
	cancel    context.CancelFunc
	output    *livewire.Output
	deferDone bool
}

type session struct {
	mac         *desktop
	control     *controls
	voice       *voiceOutput
	browser     []string
	conn        *websocket.Conn
	frameStream io.Writer
	timeline    *timeline
	replies     io.Writer
	frames      sync.Mutex
	screen      geometry
	captured    time.Time
	refreshed   chan struct{}
	pending     sync.Mutex
	calls       map[string]context.CancelFunc
	recordFront bool       // record the working app after each action, for the keep-front worker
	frontMu     sync.Mutex // held across a focus-changing action and across a keep-front raise, so the two never interleave
}

func runSession(ctx context.Context, mac *desktop, opts options, control *controls, replies io.Writer) error {
	header := opts.relayHeaders()
	if len(opts.browser) != 0 {
		header.Set(livewire.BrowserHeader, "1")
	}
	if control != nil {
		header.Set(livewire.HighlightHeader, "1")
	}
	if opts.voice {
		header.Set(livewire.VoiceHeader, "1")
	}
	if mac.canSave {
		header.Set(livewire.SaveHeader, "1")
	}
	conn, err := livewire.Dial(ctx, opts.url, header)
	if err != nil {
		return err
	}
	defer func() { _ = conn.CloseNow() }()
	if err := awaitReady(ctx, conn); err != nil {
		return err
	}
	s := &session{
		mac: mac, control: control, browser: opts.browser, conn: conn, calls: map[string]context.CancelFunc{}, refreshed: make(chan struct{}),
		frameStream: opts.frameStream,
		timeline:    &timeline{start: time.Now(), enc: json.NewEncoder(opts.timeline), tokens: []string{opts.token, opts.proxyToken}},
		replies:     replies,
		recordFront: keepFrontInterval() > 0,
	}
	if opts.voice {
		s.voice = &voiceOutput{mac: mac}
	}
	if err := s.frame(ctx); err != nil {
		return err
	}
	start := time.Now()
	workersCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	batches := make(chan []work, 8)
	workers := []func() error{
		func() error { return s.receive(workersCtx, batches) },
		func() error { return s.actions(workersCtx, batches) },
		func() error { return s.inputs(workersCtx, opts, start) },
		func() error {
			interval := time.Duration(float64(time.Second) / opts.fps)
			for {
				if err := waitUntil(workersCtx, time.Now().Add(interval)); err != nil {
					return err
				}
				if err := s.frame(workersCtx); err != nil {
					return err
				}
			}
		},
		func() error { return s.keepFront(workersCtx) },
	}
	results := make(chan error, len(workers))
	for _, worker := range workers {
		go func() { results <- worker() }()
	}
	err = <-results
	cancel()
	for range len(workers) - 1 {
		// The relay can disconnect as soon as it receives the final tool result.
		if workerErr := <-results; workerErr == nil {
			err = nil
		}
	}
	if err == nil && s.voice != nil {
		return s.voice.drain(ctx)
	}
	return err
}

func awaitReady(ctx context.Context, conn *websocket.Conn) error {
	ready, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var msg livewire.Message
	if err := wsjson.Read(ready, conn, &msg); err != nil {
		return errors.New("relay did not open a model session")
	}
	if msg.Type == "error" {
		return errors.New(msg.Text)
	}
	if msg.Type != "ready" {
		return errors.New("unexpected relay setup response")
	}
	return nil
}

func (s *session) send(ctx context.Context, msg livewire.Message) error {
	return livewire.Write(ctx, s.conn, msg)
}

func (s *session) frame(ctx context.Context) error {
	started := time.Now()
	data, screen, err := s.mac.capture(ctx)
	if err != nil {
		return err
	}
	s.frames.Lock()
	defer s.frames.Unlock()
	if err := s.send(ctx, livewire.Message{Type: "frame", Data: data}); err != nil {
		return err
	}
	s.screen, s.captured = screen, started
	close(s.refreshed)
	s.refreshed = make(chan struct{})
	if s.frameStream != nil {
		if _, err := s.frameStream.Write(data); err != nil {
			return errors.New("cannot write the shared frame stream")
		}
	}
	return nil
}

// Wait for a frame captured after the action, without exceeding the normal frame rate.
func (s *session) refreshAfter(ctx context.Context, action time.Time) error {
	for {
		s.frames.Lock()
		fresh := s.captured.After(action)
		refreshed := s.refreshed
		s.frames.Unlock()
		if fresh {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-refreshed:
		}
	}
}

func (s *session) inputs(ctx context.Context, opts options, start time.Time) error {
	if opts.text != "" {
		if err := s.timeline.record(timelineEvent{Event: "request_end", Input: "text"}); err != nil {
			return err
		}
		if err := s.send(ctx, livewire.Message{Type: "text", Text: opts.text}); err != nil {
			return err
		}
	}
	if opts.mic {
		return s.microphone(ctx, opts.speech, start)
	}
	for _, request := range opts.speech {
		if err := waitUntil(ctx, start.Add(request.at)); err != nil {
			return err
		}
		if err := s.sendSpeech(ctx, request); err != nil {
			return err
		}
	}
	<-ctx.Done()
	return ctx.Err()
}

func (s *session) sendSpeech(ctx context.Context, request utterance) error {
	if err := streamSpeech(ctx, request.pcm, func(msg livewire.Message) error { return s.send(ctx, msg) }); err != nil {
		return err
	}
	return s.endSpeech(ctx, "speech", request.text)
}

func (s *session) endSpeech(ctx context.Context, input, transcript string) error {
	if err := s.timeline.record(timelineEvent{Event: "request_end", Input: input}); err != nil {
		return err
	}
	return s.send(ctx, livewire.Message{Type: "activity_end", Text: transcript})
}

func (s *session) receive(ctx context.Context, batches chan<- []work) error {
	first := true
	for {
		var msg livewire.Message
		if err := wsjson.Read(ctx, s.conn, &msg); err != nil {
			return errors.New("relay connection closed")
		}
		switch msg.Type {
		case "tool_calls":
			if len(msg.Calls) == 0 {
				continue
			}
			if first {
				if err := s.timeline.record(timelineEvent{Event: "first_tool_call", Tool: toolName(msg.Calls[0].Name)}); err != nil {
					return err
				}
				first = false
			}
			s.pending.Lock()
			batch := make([]work, 0, len(msg.Calls))
			for _, call := range msg.Calls {
				if s.calls[call.ID] != nil {
					continue
				}
				task, cancel := context.WithCancel(ctx)
				s.calls[call.ID] = cancel
				batch = append(batch, work{call: call, ctx: task, cancel: cancel, deferDone: msg.DeferDone})
			}
			s.pending.Unlock()
			select {
			case batches <- batch:
			default:
				return errors.New("too many pending model tool calls")
			}
		case "tool_cancel":
			s.pending.Lock()
			for _, id := range msg.IDs {
				if cancel := s.calls[id]; cancel != nil {
					cancel()
				}
			}
			s.pending.Unlock()
		case "error":
			return errors.New(msg.Text)
		case "task_report":
			// A delegated desktop task finished mid-session (realtime voice
			// path). Record its end on the timeline so the UI resolves now,
			// without ending the session. Summary = done; Text = error reason.
			if msg.Summary != "" {
				if err := s.timeline.record(timelineEvent{Event: "done", Summary: redact(msg.Summary, s.timeline.tokens...)}); err != nil {
					return err
				}
			} else if msg.Text != "" {
				if err := s.timeline.record(timelineEvent{Event: "error", Error: redact(msg.Text, s.timeline.tokens...)}); err != nil {
					return err
				}
			}
		case "model_audio", "model_interrupted", "model_turn_complete":
			if msg.Type == "model_turn_complete" && msg.Text != "" {
				_, _ = fmt.Fprintln(s.replies, redact(msg.Text, s.timeline.tokens...))
			}
			if s.voice != nil {
				if err := s.voice.receive(ctx, msg); err != nil {
					return err
				}
			}
			if msg.Type == "model_turn_complete" && msg.Summary != "" {
				return s.recordDone(msg.Summary)
			}
		default:
			return errors.New("unexpected relay message")
		}
	}
}

func (s *session) actions(ctx context.Context, batches <-chan []work) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case batch := <-batches:
			done, err := s.act(ctx, batch)
			if err != nil {
				return err
			}
			if done {
				return nil
			}
		}
	}
}

func (s *session) act(ctx context.Context, batch []work) (bool, error) {
	var completion time.Time
	var done bool
	for i := range batch {
		task := &batch[i]
		if task.ctx.Err() != nil {
			continue
		}
		call := task.call
		s.frames.Lock()
		screen := s.screen
		s.frames.Unlock()
		if s.control != nil {
			if err := s.control.acting(task.ctx, true); err != nil { //nolint:contextcheck // The request context is derived from the session.
				if task.ctx.Err() != nil {
					continue
				}
				return false, err
			}
		}
		// For a focus-changing action, hold frontMu from before the switch until
		// the new working app is recorded, so a keep-front tick can never run
		// mid-switch and raise the app the agent just left. No continue/return
		// sits between Lock and Unlock below.
		recordFocus := s.recordFront && focusChangingAction(call.Name)
		var prevFront int32
		if recordFocus {
			s.frontMu.Lock()
			if openAction(call.Name) {
				prevFront, _ = s.mac.frontmost(task.ctx) // the app we are leaving; an open isn't frontmost yet
			}
		}
		start := time.Now()
		out, err := s.mac.execute(task.ctx, screen, s.browser, call) //nolint:contextcheck // Derived from this session context when the call was received.
		completion = time.Now()
		if err != nil {
			out.Error = redact(err.Error(), s.timeline.tokens...)
		}
		if recordFocus {
			s.noteWorkingApp(task.ctx, call.Name, out.OK, err, prevFront)
			s.frontMu.Unlock()
		}
		latency := completion.Sub(start).Milliseconds()
		event := timelineEvent{
			Event: "tool_call", Tool: toolName(call.Name), LatencyMS: &latency, OK: &out.OK,
			Error: out.Error, Position: out.Position,
		}
		logErr := s.timeline.record(event)
		if s.control != nil {
			if idleErr := s.control.acting(ctx, false); idleErr != nil {
				return false, idleErr
			}
		}
		if logErr != nil {
			return false, logErr
		}
		if task.ctx.Err() == nil {
			task.output = &out
			if call.Name == "done" && out.OK && !task.deferDone {
				done = true
				break
			}
		}
	}
	if !done && !completion.IsZero() {
		if err := s.refreshAfter(ctx, completion); err != nil {
			return false, err
		}
	}

	results := make([]livewire.Result, 0, len(batch))
	var summary string
	s.pending.Lock()
	for _, task := range batch {
		if task.output != nil && task.ctx.Err() == nil {
			results = append(results, livewire.Result{ID: task.call.ID, Name: task.call.Name, Response: *task.output})
			if task.call.Name == "done" && !task.deferDone {
				summary = task.output.Summary
			}
		}
		delete(s.calls, task.call.ID)
		task.cancel()
	}
	s.pending.Unlock()
	if len(results) != 0 {
		if err := s.send(ctx, livewire.Message{Type: "tool_results", Results: results}); err != nil {
			return false, err
		}
	}
	if summary != "" {
		return true, s.recordDone(summary)
	}
	return false, nil
}

func (s *session) recordDone(summary string) error {
	return s.timeline.record(timelineEvent{Event: "done", Summary: redact(summary, s.timeline.tokens...)})
}

// keepFront re-raises the app the agent is working in so a stray window,
// banner or app switch cannot leave the working window behind. It is off
// unless UIH_KEEP_FRONT is set to a positive number of seconds, and it never
// raises while the user has taken over input (the helper's focus verb is a
// no-op then) nor when the frontmost app is already the target or our own app.
func (s *session) keepFront(ctx context.Context) error {
	interval := keepFrontInterval()
	if interval <= 0 {
		<-ctx.Done()
		return ctx.Err()
	}
	if ok, err := s.mac.HasTool(ctx, "focus"); err != nil || !ok {
		<-ctx.Done()
		return ctx.Err()
	}
	ignore := map[int32]bool{int32(os.Getpid()): true}
	if ppid := os.Getppid(); ppid > 1 {
		ignore[int32(ppid)] = true // the UI Harness Live app that launched us
	}
	for {
		if err := waitUntil(ctx, time.Now().Add(interval)); err != nil {
			return err
		}
		s.keepFrontTick(ctx, ignore)
	}
}

func (s *session) keepFrontTick(ctx context.Context, ignore map[int32]bool) {
	// Hold frontMu for the whole decide-and-raise, so no focus-changing action
	// runs between reading the target and raising it. act() holds the same lock
	// across a focus action until it has recorded the new working app.
	s.frontMu.Lock()
	defer s.frontMu.Unlock()
	target := s.mac.lastFront.Load()
	if target <= 0 || ignore[target] {
		return // nothing recorded yet, or the working app is one we never raise
	}
	front, err := s.mac.frontmost(ctx)
	if err != nil || front == target || ignore[front] {
		return
	}
	// Bring the working window back in front. The helper's focus verb respects
	// live user control and recent user input, and no-ops then, so a best-effort
	// call is safe; ignore its error (a stale helper simply has no focus verb).
	_, _ = callMac(ctx, s.mac, "focus", map[string]any{"pid": target})
}

// noteWorkingApp records the app a just-completed action left in front as the
// working app, so keep-front raises the right window. Only for keep-front
// sessions, only after a successful focus-changing action, and it reads the
// frontmost app AFTER the action so it covers every path (click, type, key,
// scroll, app/browser open), not just the ones that call target().
func (s *session) noteWorkingApp(ctx context.Context, name string, ok bool, execErr error, prevFront int32) {
	if !s.recordFront || execErr != nil || !ok || !focusChangingAction(name) {
		return
	}
	if openAction(name) {
		// `open` returns before the launched app is frontmost, so the frontmost
		// right now is still the app we left. Wait for it to change to the new
		// app, then record that. Any other outcome — we never learned the app we
		// were leaving (prevFront unknown), the new app never came forward, or
		// the call was cancelled mid-wait — clears the working app, so keep-front
		// idles (an unknown target raises nothing) rather than raising the old
		// app over the new one.
		if prevFront > 0 {
			deadline := time.Now().Add(openFrontSettle)
			for time.Now().Before(deadline) {
				if pid, err := s.mac.frontmost(ctx); err == nil && pid > 0 && pid != prevFront {
					s.mac.lastFront.Store(pid)
					return
				}
				if waitUntil(ctx, time.Now().Add(100*time.Millisecond)) != nil {
					break
				}
			}
		}
		s.mac.lastFront.Store(0)
		return
	}
	if pid, err := s.mac.frontmost(ctx); err == nil && pid > 0 {
		s.mac.lastFront.Store(pid)
	}
}

// openFrontSettle is how long noteWorkingApp waits for a newly opened app to
// come to the front before giving up and clearing the working app. A var so
// tests can shorten it.
var openFrontSettle = 2 * time.Second

// openAction reports whether a tool action launches an app, which does not
// become frontmost until after the action returns.
func openAction(name string) bool {
	return name == "open_app" || name == "open_in_browser"
}

// focusChangingAction reports whether a tool action can change which app is in
// front, so keep-front re-records the working app only after those.
func focusChangingAction(name string) bool {
	switch name {
	case "click", "type_text", "press_keys", "scroll", "open_app", "open_in_browser":
		return true
	default:
		return false
	}
}

// keepFrontInterval reads UIH_KEEP_FRONT (seconds). Unset, non-numeric or
// non-positive turns keep-front off.
func keepFrontInterval() time.Duration {
	secs, err := strconv.ParseFloat(os.Getenv("UIH_KEEP_FRONT"), 64)
	if err != nil || secs <= 0 {
		return 0
	}
	return time.Duration(secs * float64(time.Second))
}

func toolName(name string) string {
	switch name {
	case "open_app", "open_in_browser", "save_file", "click", "type_text", "press_keys", "scroll", "draw_highlight", "wait", "done":
		return name
	default:
		return "unknown"
	}
}
