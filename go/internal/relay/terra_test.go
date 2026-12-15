package relay

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/browser-use/ui-harness/go/internal/livewire"
	"github.com/coder/websocket/wsjson"
)

func TestTerraEffortOverride(t *testing.T) {
	t.Setenv("UIH_TERRA_EFFORT", "")
	if api := newTerraAPI(Config{}, clientFeatures{}); api.effort != "low" {
		t.Fatalf("default effort = %q, want low", api.effort)
	}
	if api := newTerraAPI(Config{ReasoningEffort: "medium"}, clientFeatures{}); api.effort != "medium" {
		t.Fatalf("config effort = %q, want medium", api.effort)
	}
	t.Setenv("UIH_TERRA_EFFORT", "minimal")
	if api := newTerraAPI(Config{ReasoningEffort: "medium"}, clientFeatures{}); api.effort != "minimal" {
		t.Fatalf("env override effort = %q, want minimal", api.effort)
	}
	t.Setenv("UIH_TERRA_EFFORT", "lowish")
	if api := newTerraAPI(Config{ReasoningEffort: "medium"}, clientFeatures{}); api.effort != "medium" {
		t.Fatalf("invalid env override effort = %q, want the configured medium", api.effort)
	}
}

func TestTerraImageDetail(t *testing.T) {
	for _, tc := range []struct{ env, want string }{
		{"", ""}, {"low", "low"}, {"high", "high"}, {"auto", "auto"}, {"bogus", ""},
	} {
		t.Setenv("UIH_TERRA_IMAGE_DETAIL", tc.env)
		if got := terraImageDetail(); got != tc.want {
			t.Fatalf("detail for %q = %q, want %q", tc.env, got, tc.want)
		}
	}
}

func TestTerraRequestModel(t *testing.T) {
	for _, tc := range []struct{ name, override, want string }{
		{"override", "public-computer-use-id", "public-computer-use-id"},
		{"empty", "", "gpt-6.1-terra"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("UIH_TERRA_MODEL", tc.override)
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct{ Model string }
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					http.Error(w, "invalid request", http.StatusBadRequest)
					return
				}
				if body.Model != tc.want {
					t.Errorf("request model = %q, want %q", body.Model, tc.want)
				}
				_, _ = w.Write([]byte(`{"id":"response-1","status":"completed"}`))
			}))
			defer provider.Close()
			config := Config{Model: terraModel}
			if err := config.configureTerra(provider.URL, "", "", false); err != nil {
				t.Fatal(err)
			}
			api := newTerraAPI(config, clientFeatures{})
			if _, err := api.respond(t.Context(), "", nil, false); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestTerraConversation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	type request struct {
		body  json.RawMessage
		reply chan object
	}
	upstream := make(chan request)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/responses" ||
			r.Header.Get("Authorization") != "Bearer test-openai-key" {
			http.Error(w, "incorrect model route", http.StatusBadRequest)
			return
		}
		req := request{reply: make(chan object, 1)}
		if err := json.NewDecoder(r.Body).Decode(&req.body); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		select {
		case upstream <- req:
		case <-r.Context().Done():
			return
		}
		select {
		case body := <-req.reply:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(body)
		case <-r.Context().Done():
		}
	}))
	defer provider.Close()
	relay := httptest.NewServer(Handler(Config{
		Token: "relay-token", Model: terraModel, ModelBase: provider.URL + "/v1",
		LogDir: t.TempDir(), modelKey: "test-openai-key",
	}))
	defer relay.Close()
	client, err := livewire.Dial(ctx, "ws"+strings.TrimPrefix(relay.URL, "http")+livewire.Path, http.Header{
		"Authorization":          {"Bearer relay-token"},
		livewire.BrowserHeader:   {"1"},
		livewire.HighlightHeader: {"1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.CloseNow() }()
	send := func(msg livewire.Message) {
		t.Helper()
		if err := livewire.Write(ctx, client, msg); err != nil {
			t.Fatal(err)
		}
	}
	receive := func(kind string) livewire.Message {
		t.Helper()
		var msg livewire.Message
		if err := wsjson.Read(ctx, client, &msg); err != nil || msg.Type != kind {
			t.Fatalf("want %s, got %+v (%v)", kind, msg, err)
		}
		return msg
	}
	checkRequest := func(markers ...string) request {
		t.Helper()
		select {
		case req := <-upstream:
			for _, marker := range markers {
				if !strings.Contains(string(req.body), marker) {
					t.Errorf("request missing %s: %s", marker, req.body)
				}
			}
			return req
		case <-ctx.Done():
			t.Fatal("did not receive Responses request")
			return request{}
		}
	}
	response := func(id string, output ...object) object {
		return object{"id": id, "status": "completed", "output": output}
	}
	message := func(reply string) object {
		return object{"type": "message", "content": []object{{"type": "output_text", "text": reply}}}
	}

	receive("ready")
	send(livewire.Message{Type: "frame", Data: []byte("old")})
	send(livewire.Message{Type: "frame", Data: []byte("first")})
	send(livewire.Message{Type: "text", Text: "First request"})
	first := checkRequest(
		`"model":"gpt-6.1-terra"`, `"reasoning":{"effort":"low"}`, `"store":true`,
		`"parallel_tool_calls":false`, `"type":"function"`, `"strict":true`, `"additionalProperties":false`,
		`"name":"open_in_browser"`, `"name":"draw_highlight"`, `"text":"First request"`,
		`"type":"input_image"`, "data:image/jpeg;base64,Zmlyc3Q=",
	)
	if strings.Contains(string(first.body), "previous_response_id") || strings.Contains(string(first.body), "b2xk") {
		t.Error("initial request included stale state")
	}
	send(livewire.Message{Type: "activity_start"})
	send(livewire.Message{Type: "audio", Data: []byte("scripted audio")})
	send(livewire.Message{Type: "activity_end", Text: "Queued transcript"})
	first.reply <- response("response-1", object{"type": "reasoning"}, object{
		"type": "function_call", "id": "item-1", "call_id": "call-1",
		"name": "click", "arguments": `{"x":10,"y":20}`,
	})
	calls := receive("tool_calls").Calls
	if len(calls) != 1 || calls[0].ID != "call-1" || calls[0].Name != "click" || string(calls[0].Args) != `{"x":10,"y":20}` {
		t.Fatalf("unexpected client calls: %+v", calls)
	}
	send(livewire.Message{Type: "tool_results", Results: []livewire.Result{
		{ID: "call-1", Name: "click", Response: livewire.Output{OK: true}},
	}})
	send(livewire.Message{Type: "frame", Data: []byte("refreshed")})
	second := checkRequest(`"previous_response_id":"response-1"`, `"type":"function_call_output"`,
		`"call_id":"call-1"`, `"output":"{\"ok\":true}"`, "data:image/jpeg;base64,cmVmcmVzaGVk")
	if strings.Contains(string(second.body), "Queued transcript") || strings.Contains(string(second.body), "First request") {
		t.Error("tool continuation included user text")
	}
	second.reply <- response("response-2", object{
		"type": "function_call", "call_id": "done-1", "name": "done", "arguments": `{"summary":"First task done"}`,
	})
	finish := func(id, summary string) {
		t.Helper()
		msg := receive("tool_calls")
		if len(msg.Calls) != 1 || msg.Calls[0].ID != id || !msg.DeferDone {
			t.Fatalf("expected deferred done call, got %+v", msg)
		}
		send(livewire.Message{Type: "frame", Data: []byte("refreshed")})
		send(livewire.Message{Type: "tool_results", Results: []livewire.Result{
			{ID: id, Name: "done", Response: livewire.Output{OK: true, Summary: summary}},
		}})
	}
	finish("done-1", "First task done")
	third := checkRequest(`"previous_response_id":"response-2"`, `"call_id":"done-1"`, `"tool_choice":"none"`)
	third.reply <- response("response-3", message("First turn complete"))
	if msg := receive("model_turn_complete"); msg.Text != "First turn complete" || msg.Summary != "" {
		t.Fatalf("unexpected first reply: %+v", msg)
	}
	fourth := checkRequest(`"previous_response_id":"response-3"`, `"text":"Queued transcript"`, "data:image/jpeg;base64,cmVmcmVzaGVk")
	fourth.reply <- response("response-4", object{
		"type": "function_call", "call_id": "done-2", "name": "done", "arguments": `{"summary":"Both tasks done"}`,
	})
	finish("done-2", "Both tasks done")
	fifth := checkRequest(`"previous_response_id":"response-4"`, `"call_id":"done-2"`, `"tool_choice":"none"`)
	fifth.reply <- response("response-5", message("Second turn complete"))
	if msg := receive("model_turn_complete"); msg.Text != "Second turn complete" || msg.Summary != "Both tasks done" {
		t.Fatalf("unexpected second reply: %+v", msg)
	}
}

func TestTerraResponseError(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "private upstream error", http.StatusTooManyRequests)
	}))
	defer provider.Close()
	relay := httptest.NewServer(Handler(Config{Token: "relay-token", LogDir: t.TempDir(), Model: terraModel, ModelBase: provider.URL}))
	defer relay.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	client, err := livewire.Dial(ctx, "ws"+strings.TrimPrefix(relay.URL, "http")+livewire.Path, http.Header{
		"Authorization": {"Bearer relay-token"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.CloseNow() }()
	var msg livewire.Message
	if err := wsjson.Read(ctx, client, &msg); err != nil || msg.Type != "ready" {
		t.Fatalf("want ready, got %+v (%v)", msg, err)
	}
	for _, input := range []livewire.Message{{Type: "frame", Data: []byte("frame")}, {Type: "text", Text: "request"}} {
		if err := livewire.Write(ctx, client, input); err != nil {
			t.Fatal(err)
		}
	}
	if err := wsjson.Read(ctx, client, &msg); err != nil || msg.Type != "error" || msg.Text != "Responses API HTTP 429" {
		t.Fatalf("want sanitized HTTP error, got %+v (%v)", msg, err)
	}
}

func TestTerraAPIKeyRequestBytes(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const want = `{"input":[{"role":"user"}],"instructions":"test","model":"gpt-6.1-terra","parallel_tool_calls":false,"previous_response_id":"prior","reasoning":{"effort":"low"},"store":true,"tool_choice":"none","tools":[]}`
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != want || r.Header.Get("Authorization") != "Bearer api-key" {
			t.Errorf("unexpected API-key request body %s, err = %v", body, err)
		}
		_, _ = io.WriteString(w, `{"id":"reply","status":"completed"}`)
	}))
	defer provider.Close()
	api := newTerraAPI(Config{ModelBase: provider.URL, modelKey: "api-key"}, clientFeatures{})
	api.instructions, api.effort, api.tools = "test", "low", []object{}
	if _, err := api.respond(t.Context(), "prior", []object{{"role": "user"}}, true); err != nil {
		t.Fatal(err)
	}
}

func TestDelegatedTerraReturnsItsReply(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || !strings.Contains(string(body), `"text":"Read the title"`) ||
			!strings.Contains(string(body), "data:image/jpeg;base64,c2NyZWVu") {
			http.Error(w, "incorrect delegated input", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"id":"reply","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"The title is Notes."}]}]}`))
	}))
	defer provider.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	api := newTerraAPI(Config{ModelBase: provider.URL}, clientFeatures{})
	input := terraInput{frame: []byte("screen"), frames: 1, utterances: []string{"Read the title"}}
	events := &eventLog{enc: json.NewEncoder(io.Discard), start: time.Now(), secrets: strings.NewReplacer()}
	summary, err := api.drive(ctx, events, nil, nil, &input, true, nil)
	if err != nil || summary != "The title is Notes." {
		t.Fatalf("delegated Terra reply = %q, err = %v", summary, err)
	}
}

func TestConfigureTerra(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "openai-key")
	if err := os.WriteFile(keyFile, []byte("private-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var config Config
	if err := config.configureTerra("", "", "", false); err != nil || config.ModelBase != terraBase || config.modelKey != "" {
		t.Fatal("expected keyless integration")
	}
	if err := config.configureTerra(terraBase, keyFile, "", false); err == nil {
		t.Fatal("accepted API key for integration origin")
	}
	if err := config.configureTerra("", "", keyFile, false); err == nil {
		t.Fatal("accepted a Gemini token file")
	}
	if err := config.configureTerra("", keyFile, "", false); err != nil || config.ModelBase != openAIBase || config.modelKey != "private-key" {
		t.Fatal("expected direct OpenAI with API key")
	}
}
