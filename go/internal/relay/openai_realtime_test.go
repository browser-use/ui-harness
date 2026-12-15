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
	var output realtimeOutput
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

func TestOpenAIRealtimeDelegation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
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
		upstream <- conn
		<-ctx.Done()
	}))
	defer provider.Close()

	const callID = "voice-call"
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
		})
		if err != nil {
			bridgeDone <- err
			return
		}
		defer func() { _ = model.CloseNow() }()
		run := func(ctx context.Context, input *terraInput, messages <-chan livewire.Message) (string, error) {
			if string(input.frame) != "initial desktop" || len(input.utterances) != 1 || input.utterances[0] != "Open Notes" {
				return "", errors.New("incorrect initial desktop or task")
			}
			err := livewire.Write(ctx, mac, livewire.Message{Type: "tool_calls", DeferDone: true,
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
		bridgeDone <- bridgeOpenAIRealtime(ctx, mac, model, events, run)
	}))
	defer relay.Close()
	mac, err := livewire.Dial(ctx, "ws"+strings.TrimPrefix(relay.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mac.CloseNow() }()
	var model *websocket.Conn
	select {
	case model = <-upstream:
	case <-ctx.Done():
		t.Fatal("relay did not connect to the provider")
	}

	write := func(conn *websocket.Conn, msg any) {
		t.Helper()
		if err := livewire.Write(ctx, conn, msg); err != nil {
			t.Fatal(err)
		}
	}
	modelInput := func(want string) json.RawMessage {
		t.Helper()
		var raw json.RawMessage
		if err := wsjson.Read(ctx, model, &raw); err != nil || !bytes.Contains(raw, []byte(want)) {
			t.Fatalf("want %s in model input, got %s (%v)", want, raw, err)
		}
		return raw
	}
	macOutput := func(want string) livewire.Message {
		t.Helper()
		var msg livewire.Message
		if err := wsjson.Read(ctx, mac, &msg); err != nil || msg.Type != want {
			t.Fatalf("want %s on Mac, got %+v (%v)", want, msg, err)
		}
		return msg
	}
	setup := modelInput(`"type":"session.update"`)
	for _, want := range []string{
		`"type":"realtime"`, `"output_modalities":["audio"]`, `"format":{"rate":24000,"type":"audio/pcm"}`,
		`"create_response":true`, `"interrupt_response":true`, `"type":"server_vad"`, `"voice":"marin"`,
		`"model":"gpt-4o-mini-transcribe"`, `"name":"run_computer_task"`, `"required":["task"]`,
	} {
		if !bytes.Contains(setup, []byte(want)) {
			t.Errorf("Realtime setup lacks %s: %s", want, setup)
		}
	}
	if bytes.Count(setup, []byte(`"type":"function"`)) != 1 {
		t.Errorf("Realtime should expose one function: %s", setup)
	}

	write(model, object{"type": "session.created"})
	write(model, object{"type": "session.updated"})
	macOutput("ready")
	write(mac, livewire.Message{Type: "frame", Data: []byte("initial desktop")})
	write(mac, livewire.Message{Type: "audio", Data: []byte{1, 0}})
	modelInput(`"type":"input_audio_buffer.append"`)
	write(model, object{"type": "input_audio_buffer.speech_started"})
	macOutput("model_interrupted")
	write(model, object{"type": "response.created"})
	write(model, object{"type": "response.done", "response": object{
		"status": "completed", "output": []object{{"type": "function_call", "call_id": callID,
			"name": runComputerTask, "arguments": `{"task":"Open Notes"}`}},
	}})
	macOutput("model_turn_complete")
	tool := macOutput("tool_calls")
	if !tool.DeferDone || len(tool.Calls) != 1 || tool.Calls[0].ID != "terra-call" {
		t.Fatalf("expected delegated Mac call, got %+v", tool)
	}
	write(mac, livewire.Message{Type: "activity_start"})
	write(mac, livewire.Message{Type: "audio", Data: []byte{5, 0}})
	write(mac, livewire.Message{Type: "frame", Data: []byte("updated desktop")})
	write(mac, livewire.Message{Type: "tool_results", Results: []livewire.Result{
		{ID: "terra-call", Name: "open_app", Response: livewire.Output{OK: true}},
	}})
	modelInput(`"item":{"call_id":"voice-call","output":"Opened Notes.","type":"function_call_output"}`)
	write(mac, livewire.Message{Type: "audio", Data: []byte{6, 0}})
	write(mac, livewire.Message{Type: "activity_end"})
	modelInput(`"type":"response.create"`)
	write(model, object{"type": "response.created"})
	write(model, object{"type": "response.output_audio.delta", "delta": []byte{7, 0}})
	if msg := macOutput("model_audio"); !bytes.Equal(msg.Data, []byte{7, 0}) {
		t.Fatalf("incorrect model audio: %+v", msg)
	}
	write(model, object{"type": "response.done", "response": object{"status": "completed"}})
	if msg := macOutput("model_turn_complete"); msg.Summary != "" {
		t.Fatalf("delegation should leave the Mac session open: %+v", msg)
	}
	write(mac, livewire.Message{Type: "audio", Data: []byte{8, 0}})
	modelInput(`"type":"input_audio_buffer.append"`)
	_ = mac.CloseNow()
	select {
	case err := <-bridgeDone:
		if err != nil {
			t.Fatal("bridge:", err)
		}
	case <-ctx.Done():
		t.Fatal("bridge did not stop after the Mac disconnected")
	}
}

func TestRealtimeTaskFailures(t *testing.T) {
	run := func(_ context.Context, input *terraInput, _ <-chan livewire.Message) (string, error) {
		if len(input.utterances) != 1 || input.utterances[0] != "Open Notes" {
			t.Fatalf("invalid call reached Terra: %+v", input.utterances)
		}
		return "", errors.New("Responses API HTTP 429")
	}
	result := runRealtimeTasks(t.Context(), run, nil, []realtimeFunctionCall{
		{Name: "click", CallID: "raw", Arguments: `{"x":10,"y":10}`},
		{Name: runComputerTask, CallID: "empty", Arguments: `{"task":" "}`},
		{Name: runComputerTask, CallID: "failed", Arguments: `{"task":"Open Notes"}`},
	}, realtimeTaskResult{})
	if len(result.outputs) != 3 {
		t.Fatalf("expected an output for each failed call, got %+v", result.outputs)
	}
	for i, want := range []string{
		"Unsupported function.", "The computer task needs a non-empty task description.", "The computer task failed: Responses API HTTP 429",
	} {
		item := result.outputs[i]["item"].(object)
		if text, _ := item["output"].(string); !strings.HasPrefix(text, want) {
			t.Errorf("want %q, got %+v", want, item)
		}
	}
}
