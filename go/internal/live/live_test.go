package live

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/browser-use/ui-harness/go/internal/livewire"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type fakeMac struct {
	jpeg        []byte
	legacy      bool
	screenClick bool
	canSave     bool
	clickError  string
	mu          sync.Mutex
	actions     []string
}

func (mac *fakeMac) HasTool(_ context.Context, tool string) (bool, error) {
	return tool == "screen_target" && !mac.legacy || tool == "live_click" && mac.screenClick || tool == "save_file" && mac.canSave, nil
}

func (mac *fakeMac) Call(_ context.Context, tool string, args any) (*mcp.CallToolResult, error) {
	mac.mu.Lock()
	defer mac.mu.Unlock()
	switch tool {
	case "screenshot_screen":
		if mac.legacy {
			return &mcp.CallToolResult{
				Content:           []mcp.Content{&mcp.ImageContent{Data: mac.jpeg, MIMEType: "image/jpeg"}},
				StructuredContent: map[string]int{"width_px": 2560, "height_px": 1600},
			}, nil
		}
		return &mcp.CallToolResult{
			Content:           []mcp.Content{&mcp.ImageContent{Data: mac.jpeg, MIMEType: "image/jpeg"}},
			StructuredContent: map[string]float64{"x_points": 12, "y_points": 8, "width_points": 1440, "height_points": 900, "display_width_px": 2880, "display_height_px": 1800},
		}, nil
	case "screen_target":
		if mac.legacy {
			return nil, fmt.Errorf("unknown tool: %s", tool)
		}
		return &mcp.CallToolResult{StructuredContent: map[string]int{"pid": 123}}, nil
	case "list_windows":
		if !mac.legacy {
			return nil, fmt.Errorf("unexpected tool: %s", tool)
		}
		return &mcp.CallToolResult{StructuredContent: json.RawMessage(`{"windows":[
			{"pid":456,"bounds":{"X":600,"Y":400,"Width":250,"Height":200}},
			{"pid":789,"bounds":{"X":10,"Y":30,"Width":1000,"Height":700}}
		],"total":2}`)}, nil
	default:
		encoded, _ := json.Marshal(args)
		mac.actions = append(mac.actions, tool+" "+string(encoded))
		if tool == "live_click" && mac.clickError != "" {
			return nil, fmt.Errorf("%s", mac.clickError)
		}
		return &mcp.CallToolResult{}, nil
	}
}

func TestLegacyMacTools(t *testing.T) {
	var frame bytes.Buffer
	if err := jpeg.Encode(&frame, image.NewGray(image.Rect(0, 0, 2560, 1600)), nil); err != nil {
		t.Fatal(err)
	}
	backend := &fakeMac{jpeg: frame.Bytes(), legacy: true}
	ctx := t.Context()
	sizeQueries := 0
	mac, err := newDesktop(ctx, backend, func(_ context.Context, script string) ([]byte, error) {
		switch {
		case strings.HasSuffix(script, onScreenWindows):
			return []byte(finderWindows), nil
		case script == displaySize:
			sizeQueries++
			return []byte(`{"width_points":1440,"height_points":900,"display_width_px":2880,"display_height_px":1800}`), nil
		case script == frontmostPID:
			return []byte("789\n"), nil
		default:
			return nil, fmt.Errorf("unexpected AppKit query")
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	var screen geometry
	for range 2 {
		_, screen, err = mac.capture(ctx)
		if err != nil {
			t.Fatal(err)
		}
	}
	if sizeQueries != 2 || screen.pixelsX != 1280 || screen.pixelsY != 800 {
		t.Fatalf("display size queries = %d, frame geometry = %+v", sizeQueries, screen)
	}
	for _, action := range []struct{ name, args, want string }{
		{"click", `{"x":640,"y":400}`, `click {"pid":456,"x":720,"y":450}`},
		{"click", `{"x":1280,"y":800}`, `click {"pid":789,"x":1440,"y":900}`},
		{"scroll", `{"x":0,"y":0,"dx":0,"dy":3}`, `scroll {"dx":0,"dy":3,"pid":789,"x":0,"y":0}`},
		{"type_text", `{"text":"fish"}`, `type_text {"pid":789,"text":"fish"}`},
		{"press_keys", `{"keys":"cmd+s"}`, `press_key {"key":"cmd+s","pid":789}`},
	} {
		out, err := mac.execute(ctx, screen, nil, livewire.Call{Name: action.name, Args: json.RawMessage(action.args)})
		if err != nil || !out.OK || len(backend.actions) == 0 || backend.actions[len(backend.actions)-1] != action.want {
			t.Fatalf("%s: got %v, %v, actions %v; want %s", action.name, out, err, backend.actions, action.want)
		}
	}
}

func TestRetinaClick(t *testing.T) {
	t.Setenv(noPrivacyMaskEnv, "1")
	// The helper capped a 3024x1964 capture at 2560px before returning it.
	var frame bytes.Buffer
	if err := jpeg.Encode(&frame, image.NewGray(image.Rect(0, 0, 2560, 1663)), nil); err != nil {
		t.Fatal(err)
	}
	backend := &fakeMac{jpeg: frame.Bytes(), legacy: true, screenClick: true}
	mac, err := newDesktop(t.Context(), backend, func(_ context.Context, script string) ([]byte, error) {
		if strings.HasSuffix(script, onScreenWindows) {
			return []byte(finderWindows), nil
		}
		if script != displaySize {
			t.Fatalf("unexpected query: %s", script)
		}
		return []byte(`{"width_points":1512,"height_points":982,"display_width_px":3024,"display_height_px":1964}`), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	data, screen, err := mac.capture(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	config, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || config.Width != 1280 || config.Height != 831 {
		t.Fatalf("frame geometry: %+v, %v", config, err)
	}
	for _, tc := range []struct{ args, action string }{
		{`{"x":640,"y":831}`, `live_click {"x":1512,"y":1964}`},
		{`{"x":640,"y":277}`, `live_click {"x":1512,"y":654.6666666666666}`},
		{`{"x":-640,"y":0}`, `live_click {"x":-1512,"y":0}`},
	} {
		out, err := mac.execute(t.Context(), screen, nil, livewire.Call{Name: "click", Args: json.RawMessage(tc.args)})
		if err != nil || !out.OK || len(backend.actions) == 0 || backend.actions[len(backend.actions)-1] != tc.action {
			t.Fatalf("%s: result %+v, error %v, actions %v", tc.args, out, err, backend.actions)
		}
	}
}

func TestFailedClickTimeline(t *testing.T) {
	var data bytes.Buffer
	backend := &fakeMac{clickError: "event rejected: test-relay-secret"}
	s := &session{
		mac:      &desktop{backend: backend, screenClick: true},
		screen:   geometry{DisplayWidth: 3024, DisplayHeight: 1964, pixelsX: 1280, pixelsY: 832},
		timeline: &timeline{start: time.Now(), enc: json.NewEncoder(&data), tokens: []string{"test-relay-secret"}},
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	// The call executes, then the canceled session skips the frame refresh.
	_, _ = s.act(ctx, []work{{
		ctx: t.Context(), call: livewire.Call{Name: "click", Args: json.RawMessage(`{"x":640,"y":416}`)},
	}})
	var event timelineEvent
	if err := json.NewDecoder(&data).Decode(&event); err != nil {
		t.Fatal(err)
	}
	if event.OK == nil || *event.OK || event.Error != "Mac Tools live_click: event rejected: [redacted]" ||
		event.Position == nil || *event.Position != (livewire.Position{X: 1512, Y: 982, Unit: "display_pixel"}) {
		t.Fatalf("failed click timeline: %+v", event)
	}
}

func TestProxyCredential(t *testing.T) {
	t.Setenv(proxyTokenFileEnv, "")
	if token, err := proxyCredential(); token != "" || err != nil {
		t.Fatal("expected no proxy credential with the environment variable unset")
	}
	dir := t.TempDir()
	for _, tc := range []struct {
		name, content string
		mode          os.FileMode
	}{
		{name: "insecure mode", content: "fake-token", mode: 0o644},
		{name: "multiple tokens", content: "first\nsecond\n", mode: 0o600},
		{name: "empty", mode: 0o600},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(dir, tc.name)
			if err := os.WriteFile(file, []byte(tc.content), tc.mode); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(file, tc.mode); err != nil {
				t.Fatal(err)
			}
			t.Setenv(proxyTokenFileEnv, file)
			if token, err := proxyCredential(); token != "" || err == nil {
				t.Fatal("accepted an invalid proxy token file")
			}
		})
	}
	t.Setenv(proxyTokenFileEnv, dir)
	if token, err := proxyCredential(); token != "" || err == nil {
		t.Fatal("accepted a directory as a proxy token file")
	}
}

func TestLiveLoop(t *testing.T) {
	browserArgs := filepath.Join(t.TempDir(), "browser-args")
	t.Setenv("UIH_TEST_BROWSER_ARGS", browserArgs)
	const proxyToken = "fake-proxy-token"
	proxyFile := filepath.Join(t.TempDir(), "proxy-token")
	if err := os.WriteFile(proxyFile, []byte(proxyToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(proxyTokenFileEnv, proxyFile)
	var frame, timeline bytes.Buffer
	if err := jpeg.Encode(&frame, image.NewGray(image.Rect(0, 0, 2560, 1600)), nil); err != nil {
		t.Fatal(err)
	}
	backend := &fakeMac{jpeg: frame.Bytes()}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	mac, err := newDesktop(ctx, backend, func(_ context.Context, script string) ([]byte, error) {
		if strings.HasSuffix(script, onScreenWindows) {
			return []byte(finderWindows), nil
		}
		return nil, fmt.Errorf("unexpected AppKit query")
	})
	if err != nil {
		t.Fatal(err)
	}
	secondUtterance := make(chan time.Duration, 1)
	serverErrors := make(chan error, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !slices.Equal(r.Header.Values("Authorization"), []string{"Bearer test"}) ||
			!slices.Equal(r.Header.Values("X-Exedev-Authorization"), []string{"Bearer " + proxyToken}) {
			http.Error(w, "missing or incorrect credentials", http.StatusUnauthorized)
			return
		}
		if r.Header.Get(livewire.BrowserHeader) != "1" {
			serverErrors <- fmt.Errorf("live did not advertise its dedicated browser")
			return
		}
		if r.Header.Get(livewire.VoiceHeader) != "" || r.Header.Get(livewire.HighlightHeader) != "" {
			serverErrors <- fmt.Errorf("live advertised unavailable voice or highlight")
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			serverErrors <- err
			return
		}
		defer func() { _ = conn.CloseNow() }()
		serverErrors <- exerciseLive(ctx, conn, secondUtterance)
	}))
	defer server.Close()
	t.Setenv(livewire.TokenEnv, "test")
	t.Setenv("UIH_LIVE_BROWSER", `["/bin/sh","-c","printf '%s\\n' \"$@\" > \"$UIH_TEST_BROWSER_ARGS\"","mock-chrome","--user-data-dir=/tmp/demo profile"]`)
	opts, path, err := parse([]string{
		"--relay-url", server.URL, "--mic", "--voice", "--speak", "first", "--speak-at", "1.5", "second",
		"--speak-at", "20", "should not play", "--timeline", "result.jsonl",
	})
	if err != nil || path != "result.jsonl" || len(opts.speech) != 3 || opts.fps != 1 {
		t.Fatalf("unexpected parse result for timeline %q: %v", path, err)
	}
	for i := range opts.speech {
		opts.speech[i].pcm = bytes.Repeat([]byte{byte(i + 1), 0}, livewire.Rate/8)
	}
	opts.timeline = &timeline
	var stderr bytes.Buffer
	clientErr := run(ctx, mac, opts, &stderr)
	select {
	case err := <-serverErrors:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if clientErr != nil {
		t.Fatal(clientErr)
	}
	if output := stderr.String(); strings.Count(output, "\n") != 2 ||
		!strings.Contains(output, "live controls, microphone input, voice playback, and highlights") ||
		!strings.HasSuffix(output, "\nModel reply\n") {
		t.Fatalf("expected the missing-features notice and model reply, got %q", output)
	}
	args, err := os.ReadFile(browserArgs)
	if want := "--user-data-dir=/tmp/demo profile\nfile:///tmp/fish%20%231.html\n"; string(args) != want || err != nil {
		t.Fatalf("browser arguments %q (%v), want %q", args, err, want)
	}
	if delay := <-secondUtterance; delay < 1400*time.Millisecond || delay > 2500*time.Millisecond {
		t.Errorf("--speak-at reached the relay at %s from first utterance start", delay)
	}
	wantActions := []string{
		`click {"pid":123,"x":732,"y":458}`,
		`scroll {"dx":-3,"dy":4,"pid":123,"x":12,"y":8}`,
		`launch_app {"app":"TextEdit"}`,
		`type_text {"pid":123,"text":"fish"}`,
		`press_key {"key":"cmd+s","pid":123}`,
	}
	if !slices.Equal(backend.actions, wantActions) {
		t.Fatalf("Mac actions: %v; want %v", backend.actions, wantActions)
	}
	dec := json.NewDecoder(&timeline)
	var events []string
	lastTime := int64(0)
	for {
		var e timelineEvent
		if err := dec.Decode(&e); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if e.AtMS < lastTime || (e.Event == "tool_call" && (e.LatencyMS == nil || e.OK == nil || !*e.OK)) {
			t.Fatalf("bad timeline entry %+v", e)
		}
		lastTime = e.AtMS
		events = append(events, e.Event)
		if e.Event == "done" && e.Summary != "Finished" {
			t.Fatalf("done was missing its summary: %+v", e)
		}
	}
	if want := "request_end first_tool_call tool_call tool_call tool_call tool_call tool_call tool_call request_end tool_call done"; strings.Join(events, " ") != want {
		t.Fatalf("timeline events %v, want %s", events, want)
	}
}

func exerciseLive(ctx context.Context, conn *websocket.Conn, delay chan<- time.Duration) error {
	if err := livewire.Write(ctx, conn, livewire.Message{Type: "ready"}); err != nil {
		return err
	}
	var frames int
	var firstSpeech time.Time
	queued := map[string][]livewire.Message{}
	read := func(want string) (livewire.Message, error) {
		if items := queued[want]; len(items) > 0 {
			queued[want] = items[1:]
			return items[0], nil
		}
		for {
			var m livewire.Message
			if err := wsjson.Read(ctx, conn, &m); err != nil {
				return m, err
			}
			switch m.Type {
			case "frame":
				frames++
				if want != "frame" {
					continue
				}
			case "activity_start":
				if firstSpeech.IsZero() {
					firstSpeech = time.Now()
				} else {
					delay <- time.Since(firstSpeech)
				}
			}
			if m.Type == want {
				return m, nil
			}
			queued[m.Type] = append(queued[m.Type], m)
		}
	}
	frame, err := read("frame")
	if err != nil {
		return err
	}
	size, err := jpeg.DecodeConfig(bytes.NewReader(frame.Data))
	if err != nil || size.Width != 1280 || size.Height != 800 {
		return fmt.Errorf("frame dimensions %v (%v)", size, err)
	}
	for turn := 1; turn <= 2; turn++ {
		if _, err := read("activity_start"); err != nil {
			return err
		}
		for _, length := range []int{3200, 800} {
			audio, err := read("audio")
			if err != nil {
				return err
			}
			if len(audio.Data) != length || audio.Data[0] != byte(turn) {
				return fmt.Errorf("wrong speech chunk on turn %d", turn)
			}
		}
		end, err := read("activity_end")
		if err != nil {
			return err
		}
		if want := []string{"first", "second"}[turn-1]; end.Text != want {
			return fmt.Errorf("speech transcript %q, want %q", end.Text, want)
		}
		calls := []livewire.Call{{ID: "6", Name: "done", Args: json.RawMessage(`{"summary":"Finished"}`)}}
		if turn == 1 {
			calls = []livewire.Call{
				{ID: "1", Name: "click", Args: json.RawMessage(`{"x":640,"y":400}`)},
				{ID: "2", Name: "scroll", Args: json.RawMessage(`{"x":0,"y":0,"dx":-3,"dy":4}`)},
				{ID: "3", Name: "open_app", Args: json.RawMessage(`{"name":"TextEdit"}`)},
				{ID: "4", Name: "type_text", Args: json.RawMessage(`{"text":"fish"}`)},
				{ID: "5", Name: "press_keys", Args: json.RawMessage(`{"keys":"cmd+s"}`)},
				{ID: "7", Name: "open_in_browser", Args: json.RawMessage(`{"path_or_url":"/tmp/fish #1.html"}`)},
			}
		}
		if err := livewire.Write(ctx, conn, livewire.Message{Type: "tool_calls", Calls: calls, DeferDone: turn == 2}); err != nil {
			return err
		}
		reply, err := read("tool_results")
		if err != nil {
			return err
		}
		if frames < 2 {
			return fmt.Errorf("tool response preceded the refreshed frame")
		}
		if len(reply.Results) != len(calls) {
			return fmt.Errorf("expected %d results, got %d", len(calls), len(reply.Results))
		}
		for i, result := range reply.Results {
			if result.ID != calls[i].ID || result.Name != calls[i].Name || !result.Response.OK {
				return fmt.Errorf("bad result %+v", result)
			}
		}
	}
	return livewire.Write(ctx, conn, livewire.Message{Type: "model_turn_complete", Text: "Model reply", Summary: "Finished"})
}

func TestDecodeWAV(t *testing.T) {
	var wav bytes.Buffer
	wav.WriteString("RIFF\x00\x00\x00\x00WAVE")
	wav.WriteString("JUNK\x01\x00\x00\x00x\x00")
	wav.WriteString("fmt \x10\x00\x00\x00\x01\x00\x01\x00")
	wav.Write(binary.LittleEndian.AppendUint32(nil, livewire.Rate))
	wav.Write(binary.LittleEndian.AppendUint32(nil, livewire.Rate*2))
	wav.WriteString("\x02\x00\x10\x00data\x02\x00\x00\x00\x01\x00")
	got, err := decodeWAV(wav.Bytes())
	if err != nil || !bytes.Equal(got, []byte{1, 0}) {
		t.Fatalf("decodeWAV = %v, %v", got, err)
	}
	if _, err := decodeWAV(wav.Bytes()[:wav.Len()-1]); err == nil {
		t.Fatal("accepted truncated WAV")
	}
}

func TestKeepFrontInterval(t *testing.T) {
	cases := map[string]time.Duration{
		"":    0,
		"0":   0,
		"-1":  0,
		"x":   0,
		"5":   5 * time.Second,
		"0.5": 500 * time.Millisecond,
	}
	for env, want := range cases {
		t.Setenv("UIH_KEEP_FRONT", env)
		if got := keepFrontInterval(); got != want {
			t.Errorf("UIH_KEEP_FRONT=%q -> %v, want %v", env, got, want)
		}
	}
}

func TestKeepFront(t *testing.T) {
	backend := &fakeMac{}
	mac, err := newDesktop(t.Context(), backend, func(context.Context, string) ([]byte, error) {
		return nil, fmt.Errorf("no AppKit in test")
	})
	if err != nil {
		t.Fatal(err)
	}
	s := &session{mac: mac}
	ctx := t.Context()
	none := map[int32]bool{}

	focusCalls := func() []string {
		backend.mu.Lock()
		defer backend.mu.Unlock()
		var out []string
		for _, a := range backend.actions {
			if strings.HasPrefix(a, "focus ") {
				out = append(out, a)
			}
		}
		return out
	}

	// No recorded target yet: nothing to raise.
	s.keepFrontTick(ctx, none)
	if n := len(focusCalls()); n != 0 {
		t.Fatalf("focus called with no target: %d", n)
	}
	// Target already frontmost (screen_target returns pid 123): no raise.
	mac.lastFront.Store(123)
	s.keepFrontTick(ctx, none)
	if n := len(focusCalls()); n != 0 {
		t.Fatalf("focus called when already frontmost: %d", n)
	}
	// Frontmost (123) is in the ignore set (e.g. our own app): no raise.
	mac.lastFront.Store(456)
	s.keepFrontTick(ctx, map[int32]bool{123: true})
	if n := len(focusCalls()); n != 0 {
		t.Fatalf("focus called when the frontmost app is ignored: %d", n)
	}
	// The working app itself is in the ignore set: never raise it.
	s.keepFrontTick(ctx, map[int32]bool{456: true})
	if n := len(focusCalls()); n != 0 {
		t.Fatalf("focus called when the target app is ignored: %d", n)
	}
	// A different, non-ignored app is in front: raise the working app.
	s.keepFrontTick(ctx, none)
	calls := focusCalls()
	if len(calls) != 1 || !strings.Contains(calls[0], `"pid":456`) {
		t.Fatalf("want one focus for pid 456, got %v", calls)
	}
}

func TestFocusChangingAction(t *testing.T) {
	for _, name := range []string{"click", "type_text", "press_keys", "scroll", "open_app", "open_in_browser"} {
		if !focusChangingAction(name) {
			t.Errorf("%s should be a focus-changing action", name)
		}
	}
	for _, name := range []string{"done", "wait", "save_file", "draw_highlight", "screenshot"} {
		if focusChangingAction(name) {
			t.Errorf("%s should not be a focus-changing action", name)
		}
	}
}

func TestNoteWorkingApp(t *testing.T) {
	newMac := func() *desktop {
		mac, err := newDesktop(t.Context(), &fakeMac{}, func(context.Context, string) ([]byte, error) {
			return nil, fmt.Errorf("no AppKit in test")
		})
		if err != nil {
			t.Fatal(err)
		}
		return mac // non-legacy fake: frontmost via screen_target returns pid 123
	}
	ctx := t.Context()

	// recordFront on + a successful focus-changing action: records the frontmost app.
	mac := newMac()
	on := &session{mac: mac, recordFront: true}
	on.noteWorkingApp(ctx, "type_text", true, nil, 0)
	if got := mac.lastFront.Load(); got != 123 {
		t.Fatalf("focus action not recorded: lastFront=%d, want 123", got)
	}

	// open_app: the settle-poll records the app that comes to front once the
	// frontmost differs from the known prevFront (100); the fake returns 123.
	macOpen := newMac()
	(&session{mac: macOpen, recordFront: true}).noteWorkingApp(ctx, "open_app", true, nil, 100)
	if got := macOpen.lastFront.Load(); got != 123 {
		t.Fatalf("open_app not recorded: lastFront=%d, want 123", got)
	}

	defer func(d time.Duration) { openFrontSettle = d }(openFrontSettle)
	openFrontSettle = 60 * time.Millisecond

	// open_app that never comes forward (frontmost stays == prevFront): CLEAR.
	macMiss := newMac()
	macMiss.lastFront.Store(999) // a stale prior target that must be cleared
	(&session{mac: macMiss, recordFront: true}).noteWorkingApp(ctx, "open_app", true, nil, 123)
	if got := macMiss.lastFront.Load(); got != 0 {
		t.Fatalf("open_app miss did not clear the target: lastFront=%d, want 0", got)
	}

	// open_app with an unknown prevFront (0, i.e. the pre-open lookup failed):
	// we cannot tell the new app from the old, so CLEAR rather than risk the old.
	macUnknown := newMac()
	macUnknown.lastFront.Store(999)
	(&session{mac: macUnknown, recordFront: true}).noteWorkingApp(ctx, "open_app", true, nil, 0)
	if got := macUnknown.lastFront.Load(); got != 0 {
		t.Fatalf("open_app with unknown prevFront did not clear: lastFront=%d, want 0", got)
	}

	// Each case below must leave lastFront untouched (0).
	cases := []struct {
		name    string
		ok      bool
		execErr error
		record  bool
		why     string
	}{
		{"type_text", true, nil, false, "recordFront off"},
		{"done", true, nil, true, "not a focus-changing action"},
		{"wait", true, nil, true, "not a focus-changing action"},
		{"type_text", false, nil, true, "action did not succeed"},
		{"type_text", true, fmt.Errorf("boom"), true, "action errored"},
	}
	for _, c := range cases {
		m := newMac()
		s := &session{mac: m, recordFront: c.record}
		s.noteWorkingApp(ctx, c.name, c.ok, c.execErr, 0)
		if got := m.lastFront.Load(); got != 0 {
			t.Errorf("%s: recorded lastFront=%d, want 0 (%s)", c.name, got, c.why)
		}
	}
}
