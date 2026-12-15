package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/browser-use/ui-harness/go/internal/livewire"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func TestConfigureOpenAIRealtime(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "openai-key")
	if err := os.WriteFile(keyFile, []byte("private-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var config Config
	if err := config.configureOpenAIRealtime("", "", ""); err == nil {
		t.Fatal("accepted a missing key")
	}
	if err := config.configureOpenAIRealtime("", keyFile, keyFile); err == nil {
		t.Fatal("accepted a token file")
	}
	if err := config.configureOpenAIRealtime("wss://example.test/v1", keyFile, ""); err == nil {
		t.Fatal("accepted a custom origin with a direct key")
	}
	if err := config.configureOpenAIRealtime("", keyFile, ""); err != nil ||
		config.modelKey != "private-key" || config.ModelBase != openAIRealtimeBase {
		t.Fatal("expected the default OpenAI origin and a direct key")
	}
	for _, model := range []string{"gpt-realtime-2.1", "gpt-realtime-test"} {
		t.Setenv("UIH_MODEL", model)
		if !isOpenAIRealtimeModel(selectedModel(DefaultModel)) {
			t.Errorf("did not route %s to OpenAI Realtime", model)
		}
	}
}

func TestOpenAIRealtimeInput(t *testing.T) {
	for _, test := range []struct {
		msg  livewire.Message
		want string
	}{
		{msg: livewire.Message{Type: "audio", Data: []byte{0xfd, 0xff, 3, 0}}, want: `{"audio":"/f8BAAMA","type":"input_audio_buffer.append"}`},
		{msg: livewire.Message{Type: "text", Text: "hello"}, want: `{"item":{"content":[{"text":"hello","type":"input_text"}],"role":"user","type":"message"},"type":"conversation.item.create"}`},
		{msg: livewire.Message{Type: "frame", Data: []byte("desktop")}, want: "null"},
		{msg: livewire.Message{Type: "activity_start"}, want: "null"},
		{msg: livewire.Message{Type: "tool_results"}, want: "null"},
	} {
		input, err := openAIRealtimeInput(test.msg)
		encoded, encodeErr := json.Marshal(input)
		if err != nil || encodeErr != nil || string(encoded) != test.want {
			t.Errorf("%s: input = %s, want %s (%v, %v)", test.msg.Type, encoded, test.want, err, encodeErr)
		}
	}
	input, err := openAIRealtimeInput(livewire.Message{Type: "activity_end", Text: "scripted speech"})
	if err != nil || !bytes.Equal(input["audio"].([]byte), make([]byte, 24960)) {
		t.Fatal("activity_end must leave enough PCM silence for server VAD")
	}
	if _, err := openAIRealtimeInput(livewire.Message{Type: "audio", Data: []byte{1}}); err == nil {
		t.Fatal("accepted half a PCM sample")
	}
}

func TestOpenAIRealtimeOutput(t *testing.T) {
	output := realtimeOutput{voice: true}
	for _, test := range []struct {
		wire, kind, pcm, callID string
	}{
		{wire: `{"type":"response.audio.delta","delta":"AQI="}`, kind: "model_audio", pcm: "\x01\x02"},
		{wire: `{"type":"response.output_audio.delta","delta":"AwQ="}`, kind: "model_audio", pcm: "\x03\x04"},
		{wire: `{"type":"input_audio_buffer.speech_started","item_id":"mic"}`, kind: "model_interrupted"},
		{wire: `{"type":"response.function_call_arguments.delta","call_id":"cancelled","delta":"{"}`},
		{wire: `{"type":"response.function_call_arguments.done","call_id":"cancelled","name":"run_computer_task","arguments":"{}"}`},
		{wire: `{"type":"response.done","response":{"status":"cancelled"}}`, kind: "model_turn_complete"},
		{wire: `{"type":"response.function_call_arguments.done","call_id":"call","arguments":"{\"task\":\"Open Notes\"}"}`},
		{wire: `{"type":"conversation.item.done","item":{"type":"function_call","call_id":"call","name":"run_computer_task"}}`},
		{wire: `{"type":"response.done","response":{"status":"completed","output":[{"type":"function_call","call_id":"call","name":"run_computer_task","arguments":"{\"task\":\"Open Notes\"}"}]}}`, kind: "model_turn_complete", callID: "call"},
		{wire: `{"type":"response.done","response":{"status":"completed"}}`, kind: "model_turn_complete"},
	} {
		var event openAIRealtimeEvent
		if err := json.Unmarshal([]byte(test.wire), &event); err != nil {
			t.Fatal(err)
		}
		msg, calls, err := output.translate(event)
		if err != nil || msg.Type != test.kind || string(msg.Data) != test.pcm {
			t.Fatalf("%s: message = %+v (%v)", test.wire, msg, err)
		}
		if test.callID == "" {
			if len(calls) != 0 {
				t.Fatalf("%s: unexpected calls %+v", test.wire, calls)
			}
		} else if len(calls) != 1 || calls[0].CallID != test.callID ||
			calls[0].Name != runComputerTask || calls[0].Arguments != `{"task":"Open Notes"}` {
			t.Fatalf("%s: invalid or duplicate calls %+v", test.wire, calls)
		}
	}
}

type realtimeTestSession struct {
	t          *testing.T
	ctx        context.Context
	mac, model *websocket.Conn
	setup      json.RawMessage
	done       <-chan error
}

func newRealtimeTestSession(t *testing.T, voice bool, taskLimit time.Duration, run realtimeTerraRunner) realtimeTestSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	upstream := make(chan *websocket.Conn, 1)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/realtime" || r.URL.Query().Get("model") != "gpt-realtime-2.1" ||
			r.Header.Get("Authorization") != "Bearer test-openai-key" || r.Header.Get("OpenAI-Beta") != "" {
			http.Error(w, "incorrect model route", http.StatusBadRequest)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		livewire.SetLimit(conn)
		upstream <- conn
		<-ctx.Done()
	}))
	t.Cleanup(provider.Close)

	events := &eventLog{
		enc: json.NewEncoder(io.Discard), start: time.Now(),
		secrets: strings.NewReplacer("test-openai-key", "[redacted]"),
	}
	bridgeDone := make(chan error, 1)
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mac, err := websocket.Accept(w, r, nil)
		if err != nil {
			bridgeDone <- err
			return
		}
		defer func() { _ = mac.CloseNow() }()
		model, err := dialOpenAIRealtime(ctx, Config{
			Model: "gpt-realtime-2.1", ModelBase: "ws" + strings.TrimPrefix(provider.URL, "http") + "/v1", modelKey: "test-openai-key",
		}, voice)
		if err != nil {
			bridgeDone <- err
			return
		}
		defer func() { _ = model.CloseNow() }()
		bridgeDone <- bridgeOpenAIRealtime(ctx, mac, model, events, voice, taskLimit, run)
	}))
	t.Cleanup(relay.Close)
	mac, err := livewire.Dial(ctx, "ws"+strings.TrimPrefix(relay.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mac.CloseNow() })
	s := realtimeTestSession{t: t, ctx: ctx, mac: mac, done: bridgeDone}
	select {
	case s.model = <-upstream:
	case err := <-bridgeDone:
		t.Fatal("relay did not connect to the provider:", err)
	case <-ctx.Done():
		t.Fatal("relay did not connect to the provider")
	}
	s.setup = s.modelInput(`"type":"session.update"`)
	s.write(s.model, object{"type": "session.created"})
	s.write(s.model, object{"type": "session.updated"})
	s.macOutput("ready")
	return s
}

func (s realtimeTestSession) write(conn *websocket.Conn, msg any) {
	s.t.Helper()
	if err := livewire.Write(s.ctx, conn, msg); err != nil {
		s.t.Fatal(err)
	}
}

func (s realtimeTestSession) modelInput(want string) json.RawMessage {
	s.t.Helper()
	var raw json.RawMessage
	if err := wsjson.Read(s.ctx, s.model, &raw); err != nil || !bytes.Contains(raw, []byte(want)) {
		s.t.Fatalf("want %s in model input, got %s (%v)", want, raw, err)
	}
	return raw
}

func (s realtimeTestSession) macOutput(want string) livewire.Message {
	s.t.Helper()
	var msg livewire.Message
	if err := wsjson.Read(s.ctx, s.mac, &msg); err != nil || msg.Type != want {
		s.t.Fatalf("want %s on Mac, got %+v (%v)", want, msg, err)
	}
	return msg
}

func (s realtimeTestSession) sendCall() {
	s.t.Helper()
	s.write(s.model, object{"type": "response.created"})
	s.write(s.model, object{"type": "response.done", "response": object{
		"status": "completed", "output": []object{{"type": "function_call", "call_id": "voice-call",
			"name": runComputerTask, "arguments": `{"task":"Open Notes"}`}},
	}})
	s.macOutput("model_turn_complete")
}

func TestOpenAIRealtimeDelegation(t *testing.T) {
	run := func(ctx context.Context, input *terraInput, messages <-chan livewire.Message, send func(livewire.Message) error) (string, error) {
		if string(input.frame) != "initial desktop" || len(input.utterances) != 1 || input.utterances[0] != "Open Notes" {
			return "", errors.New("incorrect initial desktop or task")
		}
		err := send(livewire.Message{Type: "tool_calls", DeferDone: true,
			Calls: []livewire.Call{{ID: "terra-call", Name: "open_app", Args: json.RawMessage(`{"name":"Notes"}`)}},
		})
		if err != nil {
			return "", err
		}
		for {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case msg := <-messages:
				if err := input.receive(msg); err != nil {
					return "", err
				}
				if msg.Type == "tool_results" {
					if string(input.frame) != "updated desktop" || len(msg.Results) != 1 || msg.Results[0].ID != "terra-call" {
						return "", errors.New("incorrect desktop or tool result")
					}
					return "Opened Notes.", nil
				}
			}
		}
	}
	s := newRealtimeTestSession(t, true, realtimeTaskLimit, run)
	for _, want := range []string{
		`"type":"realtime"`, `"output_modalities":["audio"]`, `"format":{"rate":24000,"type":"audio/pcm"}`,
		`"create_response":false`, `"interrupt_response":true`, `"type":"server_vad"`, `"voice":"marin"`,
		`"model":"gpt-4o-mini-transcribe"`, `"name":"run_computer_task"`, `"required":["task"]`,
		`first tell the user in one short sentence what you are about to do`,
	} {
		if !bytes.Contains(s.setup, []byte(want)) {
			t.Errorf("Realtime setup lacks %s: %s", want, s.setup)
		}
	}
	if bytes.Count(s.setup, []byte(`"type":"function"`)) != 1 {
		t.Errorf("Realtime should expose one function: %s", s.setup)
	}

	s.write(s.mac, livewire.Message{Type: "frame", Data: []byte("initial desktop")})
	s.write(s.mac, livewire.Message{Type: "audio", Data: []byte{1, 0}})
	s.modelInput(`"type":"input_audio_buffer.append"`)
	s.write(s.model, object{"type": "input_audio_buffer.speech_started"})
	s.macOutput("model_interrupted")
	s.write(s.model, object{"type": "input_audio_buffer.committed"})
	s.modelInput(`"type":"response.create"`)
	s.sendCall()
	tool := s.macOutput("tool_calls")
	if !tool.DeferDone || len(tool.Calls) != 1 || tool.Calls[0].ID != "terra-call" {
		t.Fatalf("expected delegated Mac call, got %+v", tool)
	}
	s.write(s.mac, livewire.Message{Type: "frame", Data: []byte("updated desktop")})
	s.write(s.mac, livewire.Message{Type: "tool_results", Results: []livewire.Result{
		{ID: "terra-call", Name: "open_app", Response: livewire.Output{OK: true}},
	}})
	if msg := s.macOutput("task_report"); msg.Summary != "Opened Notes." {
		t.Fatalf("want a done task_report on the timeline, got %+v", msg)
	}
	s.modelInput(`"item":{"call_id":"voice-call","output":"Opened Notes.","type":"function_call_output"}`)
	s.modelInput(`"type":"response.create"`)
	s.write(s.model, object{"type": "response.created"})
	s.write(s.model, object{"type": "response.output_audio.delta", "delta": []byte{7, 0}})
	if msg := s.macOutput("model_audio"); !bytes.Equal(msg.Data, []byte{7, 0}) {
		t.Fatalf("incorrect model audio: %+v", msg)
	}
	s.write(s.model, object{"type": "response.output_audio_transcript.delta", "delta": "Opened Notes."})
	s.write(s.model, object{"type": "response.done", "response": object{"status": "completed"}})
	if msg := s.macOutput("model_turn_complete"); msg.Summary != "" || msg.Text != "" {
		t.Fatalf("delegation should leave the Mac session open: %+v", msg)
	}
	s.write(s.mac, livewire.Message{Type: "audio", Data: []byte{8, 0}})
	s.modelInput(`"type":"input_audio_buffer.append"`)
	_ = s.mac.CloseNow()
	select {
	case err := <-s.done:
		if err != nil {
			t.Fatal("bridge:", err)
		}
	case <-s.ctx.Done():
		t.Fatal("bridge did not stop after the Mac disconnected")
	}
}

func TestOpenAIRealtimeInterruptsDelegation(t *testing.T) {
	for _, interrupt := range []string{"activity_start", "server_vad", "text"} {
		t.Run(interrupt, func(t *testing.T) {
			stopped := make(chan error, 1)
			run := func(ctx context.Context, _ *terraInput, _ <-chan livewire.Message, send func(livewire.Message) error) (string, error) {
				if err := send(livewire.Message{Type: "tool_calls", Calls: []livewire.Call{{ID: "terra-call", Name: "open_app"}}}); err != nil {
					return "", err
				}
				<-ctx.Done()
				stopped <- ctx.Err()
				return "", ctx.Err()
			}
			s := newRealtimeTestSession(t, true, realtimeTaskLimit, run)
			s.sendCall()
			s.macOutput("tool_calls")

			const interruptedOutput = `"output":"The desktop task was interrupted by the user."`
			const firstAudio = `"audio":"BQAFAA=="`
			switch interrupt {
			case "activity_start":
				s.write(s.mac, livewire.Message{Type: "activity_start"})
				s.write(s.mac, livewire.Message{Type: "audio", Data: []byte{5, 0}})
				first, second := s.modelInput(""), s.modelInput("")
				if !bytes.Contains(first, []byte(firstAudio)) {
					first, second = second, first
				}
				if !bytes.Contains(first, []byte(firstAudio)) || !bytes.Contains(second, []byte(interruptedOutput)) {
					t.Fatalf("want the speech onset and interrupted output, got %s and %s", first, second)
				}
			case "server_vad":
				s.write(s.mac, livewire.Message{Type: "audio", Data: []byte{5, 0}})
				s.modelInput(firstAudio)
				s.write(s.model, object{"type": "input_audio_buffer.speech_started"})
				s.macOutput("model_interrupted")
				s.modelInput(interruptedOutput)
			case "text":
				s.write(s.mac, livewire.Message{Type: "text", Text: "Stop and leave Notes closed."})
				s.modelInput(`"text":"Stop and leave Notes closed."`)
				s.modelInput(interruptedOutput)
			}
			if msg := s.macOutput("tool_cancel"); len(msg.IDs) != 1 || msg.IDs[0] != "terra-call" {
				t.Fatalf("want cancellation of the outstanding Mac action, got %+v", msg)
			}
			if msg := s.macOutput("task_report"); msg.Text == "" {
				t.Fatalf("want an error task_report for the interrupted task, got %+v", msg)
			}
			select {
			case err := <-stopped:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("Terra got %v, want cancellation", err)
				}
			case <-s.ctx.Done():
				t.Fatal("Terra did not stop after the interrupt")
			}

			if interrupt != "text" {
				s.write(s.mac, livewire.Message{Type: "audio", Data: []byte{6, 0}})
				s.modelInput(`"audio":"BgAGAA=="`)
				s.write(s.mac, livewire.Message{Type: "activity_end"})
				s.modelInput(`"type":"input_audio_buffer.append"`)
				s.write(s.model, object{"type": "input_audio_buffer.committed"})
			}
			s.modelInput(`"type":"response.create"`)
			s.write(s.model, object{"type": "response.created"})
			s.write(s.model, object{"type": "response.done", "response": object{"status": "completed"}})
			s.macOutput("model_turn_complete")
			s.write(s.mac, livewire.Message{Type: "text", Text: "Next request."})
			s.modelInput(`"text":"Next request."`)
			s.modelInput(`"type":"response.create"`)
		})
	}
}

func TestOpenAIRealtimeDelegationTimeout(t *testing.T) {
	responses := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req object
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req["previous_response_id"] != nil {
			t.Errorf("Terra continued without a fresh frame: %v (%v)", req, err)
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"id":"reply","status":"completed","output":[{"type":"function_call","call_id":"terra-call","name":"open_app","arguments":"{\"name\":\"Notes\"}"}]}`))
	}))
	t.Cleanup(responses.Close)
	api := newTerraAPI(Config{ModelBase: responses.URL}, clientFeatures{})
	events := &eventLog{enc: json.NewEncoder(io.Discard), start: time.Now(), secrets: strings.NewReplacer()}
	run := func(ctx context.Context, input *terraInput, messages <-chan livewire.Message, send func(livewire.Message) error) (string, error) {
		return api.drive(ctx, events, messages, nil, input, true, send)
	}
	s := newRealtimeTestSession(t, false, 500*time.Millisecond, run)
	s.write(s.mac, livewire.Message{Type: "frame", Data: []byte("initial desktop")})
	s.write(s.mac, livewire.Message{Type: "text", Text: "Open Notes"})
	s.modelInput(`"text":"Open Notes"`)
	s.modelInput(`"type":"response.create"`)
	s.sendCall()
	s.macOutput("tool_calls")
	s.write(s.mac, livewire.Message{Type: "tool_results", Results: []livewire.Result{
		{ID: "terra-call", Name: "open_app", Response: livewire.Output{OK: true}},
	}})
	if msg := s.macOutput("task_report"); msg.Text != "The desktop task did not complete in time." {
		t.Fatalf("want a timeout task_report on the timeline, got %+v", msg)
	}
	s.modelInput(`"item":{"call_id":"voice-call","output":"The desktop task did not complete in time.","type":"function_call_output"}`)
	s.modelInput(`"type":"response.create"`)
	s.write(s.model, object{"type": "response.created"})
	s.write(s.model, object{"type": "response.output_text.delta", "delta": "The desktop task timed out."})
	s.write(s.model, object{"type": "response.done", "response": object{"status": "completed"}})
	if msg := s.macOutput("model_turn_complete"); msg.Text != "The desktop task timed out." {
		t.Fatalf("want a visible timeout response, got %+v", msg)
	}
	s.write(s.mac, livewire.Message{Type: "text", Text: "Try again."})
	s.modelInput(`"text":"Try again."`)
	s.modelInput(`"type":"response.create"`)
}

func TestRealtimeTaskDeadline(t *testing.T) {
	t.Setenv("UIH_REALTIME_TASK_LIMIT", "") // hermetic: ignore the caller's value
	if got := realtimeTaskDeadline(); got != realtimeTaskLimit {
		t.Fatalf("default deadline = %v, want %v", got, realtimeTaskLimit)
	}
	t.Setenv("UIH_REALTIME_TASK_LIMIT", "240")
	if got := realtimeTaskDeadline(); got != 240*time.Second {
		t.Fatalf("override deadline = %v, want 240s", got)
	}
	for _, bad := range []string{"nope", "0", "-5", "1.5"} {
		t.Setenv("UIH_REALTIME_TASK_LIMIT", bad)
		if got := realtimeTaskDeadline(); got != realtimeTaskLimit {
			t.Fatalf("override %q = %v, want default %v", bad, got, realtimeTaskLimit)
		}
	}
}

func TestOpenAIRealtimeNarratesThenDelegates(t *testing.T) {
	started := make(chan struct{}, 1)
	run := func(context.Context, *terraInput, <-chan livewire.Message, func(livewire.Message) error) (string, error) {
		started <- struct{}{}
		return "Done.", nil
	}
	s := newRealtimeTestSession(t, true, realtimeTaskLimit, run)
	s.write(s.mac, livewire.Message{Type: "frame", Data: []byte("desk")})

	// A single response narrates (audio) and then issues the function call.
	// The narration must reach the Mac and the call must still be dispatched.
	s.write(s.model, object{"type": "response.created"})
	s.write(s.model, object{"type": "response.output_audio.delta", "delta": []byte{9, 0}})
	if msg := s.macOutput("model_audio"); !bytes.Equal(msg.Data, []byte{9, 0}) {
		t.Fatalf("narration audio not forwarded: %+v", msg)
	}
	s.write(s.model, object{"type": "response.done", "response": object{
		"status": "completed", "output": []object{{"type": "function_call", "call_id": "voice-call",
			"name": runComputerTask, "arguments": `{"task":"Open Notes"}`}},
	}})
	s.macOutput("model_turn_complete")
	select {
	case <-started:
	case <-s.ctx.Done():
		t.Fatal("function call was lost when the response also narrated")
	}
}

func TestOpenAIRealtimeInterruptDiscardsObsoleteCall(t *testing.T) {
	started := make(chan struct{}, 1)
	run := func(context.Context, *terraInput, <-chan livewire.Message, func(livewire.Message) error) (string, error) {
		started <- struct{}{}
		return "Opened Notes.", nil
	}
	s := newRealtimeTestSession(t, true, realtimeTaskLimit, run)

	// A response is generating (and emitting audio) when the user changes their
	// mind. Reading the audio back proves the bridge has processed
	// response.created (so active is true) before the interrupt arrives, which
	// is what makes the obsolete call superseded rather than queued.
	s.write(s.model, object{"type": "response.created"})
	s.write(s.model, object{"type": "response.output_audio.delta", "delta": []byte{7, 0}})
	s.macOutput("model_audio")
	s.write(s.mac, livewire.Message{Type: "text", Text: "Never mind."})
	s.modelInput(`"text":"Never mind."`)

	// The obsolete response then emits its function call. It must be answered
	// as interrupted and must not start a desktop task.
	s.write(s.model, object{"type": "response.done", "response": object{
		"status": "completed", "output": []object{{"type": "function_call", "call_id": "voice-call",
			"name": runComputerTask, "arguments": `{"task":"Open Notes"}`}},
	}})
	s.macOutput("model_turn_complete")
	s.modelInput(`"output":"The desktop task was interrupted by the user."`)
	s.modelInput(`"type":"response.create"`)

	select {
	case <-started:
		t.Fatal("obsolete desktop task started after the user interrupted")
	default:
	}
}

func TestOpenAIRealtimeTextReply(t *testing.T) {
	s := newRealtimeTestSession(t, false, realtimeTaskLimit, nil)
	if !bytes.Contains(s.setup, []byte(`"output_modalities":["text"]`)) {
		t.Fatalf("expected text-only output in Realtime setup: %s", s.setup)
	}
	s.write(s.mac, livewire.Message{Type: "text", Text: "Say hello."})
	s.modelInput(`"text":"Say hello."`)
	s.modelInput(`"type":"response.create"`)
	s.write(s.model, object{"type": "response.created"})
	s.write(s.model, object{"type": "response.output_text.delta", "delta": "Hello"})
	s.write(s.model, object{"type": "response.output_text.delta", "delta": " there."})
	s.write(s.model, object{"type": "response.done", "response": object{
		"status": "completed", "output": []object{{"type": "message", "content": []object{
			{"type": "output_text", "text": "Hello there."},
		}}},
	}})
	if msg := s.macOutput("model_turn_complete"); msg.Text != "Hello there." {
		t.Fatalf("want one copy of the text reply, got %+v", msg)
	}
}

func TestRealtimeTaskFailures(t *testing.T) {
	run := func(_ context.Context, input *terraInput, _ <-chan livewire.Message, _ func(livewire.Message) error) (string, error) {
		if len(input.utterances) != 1 || input.utterances[0] != "Open Notes" {
			t.Fatalf("invalid call reached Terra: %+v", input.utterances)
		}
		return "", errors.New("Responses API HTTP 429")
	}
	task := realtimeTask{ctx: t.Context()}
	for _, test := range []struct {
		call realtimeFunctionCall
		want string
	}{
		{realtimeFunctionCall{Name: "click", CallID: "raw", Arguments: `{"x":10,"y":10}`}, "Unsupported function."},
		{realtimeFunctionCall{Name: runComputerTask, CallID: "empty", Arguments: `{"task":" "}`}, "The computer task needs a non-empty task description."},
		{realtimeFunctionCall{Name: runComputerTask, CallID: "failed", Arguments: `{"task":"Open Notes"}`}, "The computer task failed: Responses API HTTP 429"},
	} {
		result := task.run(run, test.call, nil)
		if !result.failed {
			t.Errorf("want failed outcome for %q", test.want)
		}
		item := result.output["item"].(object)
		if text, _ := item["output"].(string); !strings.HasPrefix(text, test.want) {
			t.Errorf("want %q, got %+v", test.want, item)
		}
	}
}
