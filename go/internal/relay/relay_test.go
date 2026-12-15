package relay

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/browser-use/ui-harness/go/internal/livewire"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func TestRelay(t *testing.T) {
	t.Setenv("UIH_MODEL", "")
	t.Setenv("UIH_THINKING_LEVEL", "")
	t.Run("integration", func(t *testing.T) {
		testRelay(t, Config{}, false, "gemini-3.8-live", "")
	})
	t.Run("API key", func(t *testing.T) {
		testRelay(t, Config{Model: "gemini-test", modelKey: "test-gemini-key"}, true, "gemini-test", "")
	})
	t.Run("ephemeral token", func(t *testing.T) {
		t.Setenv("UIH_MODEL", "models/gemini-3.8-live-extended-thinking")
		t.Setenv("UIH_THINKING_LEVEL", "lOw")
		testRelay(t, Config{Model: "gemini-test", modelToken: "auth_tokens/test+token&more=1"}, true, "gemini-3.8-live-extended-thinking", "LOW")
	})
}

func testRelay(t *testing.T, config Config, browser bool, wantModel, wantLevel string) {
	t.Helper()
	config.Model = selectedModel(config.Model)
	if err := config.configureGemini(); err != nil {
		t.Fatal(err)
	}
	const token = "test-relay-token"
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	directions := make(chan json.RawMessage, 8)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := geminiPath
		query := ""
		if config.modelToken != "" {
			path += "Constrained"
			query = "access_token=auth_tokens%2Ftest%2Btoken%26more%3D1"
		}
		if r.URL.Path != path || r.URL.RawQuery != query || r.Header.Get("Authorization") != "" || r.Header.Get("X-Goog-Api-Key") != config.modelKey {
			http.Error(w, "incorrect model route", http.StatusBadRequest)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		var raw json.RawMessage
		if wsjson.Read(ctx, conn, &raw) != nil {
			return
		}
		directions <- raw
		if livewire.Write(ctx, conn, object{"setupComplete": object{}}) != nil {
			return
		}
		for range 4 {
			raw = nil
			if wsjson.Read(ctx, conn, &raw) != nil {
				return
			}
			directions <- raw
		}
		call := livewire.Call{ID: "model-call", Name: "type_text", Args: json.RawMessage(`{"text":"hello test-relay-token ` + config.modelKey + " " + config.modelToken + " " + r.URL.RequestURI() + `","audio":"DO_NOT_LOG"}`)}
		event := object{"toolCall": object{"functionCalls": []livewire.Call{call}}}
		if livewire.Write(ctx, conn, event) != nil {
			return
		}
		raw = nil
		if wsjson.Read(ctx, conn, &raw) != nil {
			return
		}
		directions <- raw
		_ = livewire.Write(ctx, conn, object{"serverContent": object{"modelTurn": object{
			"parts": []object{{"inlineData": object{"mimeType": "audio/pcm;rate=24000", "data": []byte("model sound")}}},
		}}})
		_ = livewire.Write(ctx, conn, object{"serverContent": object{"interrupted": true, "turnComplete": true}})
		_ = livewire.Write(ctx, conn, object{"toolCallCancellation": object{"ids": []string{"model-call"}}})
		_ = livewire.Write(ctx, conn, object{"error": object{"message": token}})
	}))
	defer provider.Close()

	logs := t.TempDir()
	config.Token = token
	config.ModelBase = "ws" + strings.TrimPrefix(provider.URL, "http")
	config.LogDir = logs
	server := httptest.NewServer(Handler(config))
	defer server.Close()
	endpoint := "ws" + strings.TrimPrefix(server.URL, "http") + livewire.Path
	resp, err := http.Get(server.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || resp.StatusCode != 200 || string(body) != "ok\n" {
		t.Fatalf("healthz: status=%d body=%q err=%v", resp.StatusCode, body, err)
	}
	for _, auth := range []string{"", "Bearer wrong", token} {
		if _, err := livewire.Dial(ctx, endpoint, http.Header{"Authorization": {auth}}); err == nil || !strings.Contains(err.Error(), "401") {
			t.Fatalf("expected 401, got %v", err)
		}
	}

	header := http.Header{
		"Authorization":          {"Bearer " + token},
		livewire.VoiceHeader:     {"1"},
		livewire.HighlightHeader: {"1"},
	}
	if browser {
		header.Set(livewire.BrowserHeader, "1")
	}
	mac, err := livewire.Dial(ctx, endpoint, header)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mac.CloseNow() }()
	receive := func(want string) livewire.Message {
		t.Helper()
		var msg livewire.Message
		if err := wsjson.Read(ctx, mac, &msg); err != nil || msg.Type != want {
			t.Fatalf("want %s, got %s (%v)", want, msg.Type, err)
		}
		return msg
	}
	receive("ready")
	if _, err := livewire.Dial(ctx, endpoint, header); err == nil || !strings.Contains(err.Error(), "409") {
		t.Fatalf("expected 409, got %v", err)
	}
	for _, msg := range []livewire.Message{
		{Type: "activity_start"},
		{Type: "frame", Data: []byte("mac desktop")},
		{Type: "audio", Data: []byte("mac speech")},
		{Type: "activity_end"},
	} {
		if err := livewire.Write(ctx, mac, msg); err != nil {
			t.Fatal(err)
		}
	}
	request := receive("tool_calls")
	if len(request.Calls) != 1 || request.Calls[0].ID != "model-call" || request.Calls[0].Name != "type_text" {
		t.Fatalf("tool request: %+v", request)
	}
	reply := livewire.Message{Type: "tool_results", Results: []livewire.Result{
		{ID: request.Calls[0].ID, Name: request.Calls[0].Name, Response: livewire.Output{OK: true}},
		{ID: "click", Name: "click", Response: livewire.Output{
			Error:    "Mac Tools click: input failed (" + token + ")",
			Position: &livewire.Position{X: 1512, Y: 982, Unit: "display_pixel"},
		}},
	}}
	if err := livewire.Write(ctx, mac, reply); err != nil {
		t.Fatal(err)
	}
	if audio := receive("model_audio"); string(audio.Data) != "model sound" {
		t.Fatal("model audio did not round trip")
	}
	receive("model_interrupted")
	receive("model_turn_complete")
	if cancellation := receive("tool_cancel"); len(cancellation.IDs) != 1 || cancellation.IDs[0] != "model-call" {
		t.Fatalf("cancellation: %+v", cancellation)
	}
	if failure := receive("error"); strings.Contains(failure.Text, token) {
		t.Fatal("relay forwarded sensitive upstream error")
	}
	for i, want := range []string{
		`"model":"models/` + wantModel + `"`, `"activityStart":{}`, `"mimeType":"image/jpeg"`,
		`"mimeType":"audio/pcm;rate=16000"`, `"activityEnd":{}`,
		`"functionResponses":[{"id":"model-call","name":"type_text","response":{"ok":true}},{"id":"click","name":"click","response":{"ok":false,`,
	} {
		select {
		case raw := <-directions:
			if !strings.Contains(string(raw), want) {
				t.Errorf("expected %s in model message %s", want, raw)
			}
			if strings.Contains(string(raw), `"position"`) {
				t.Error("relay sent diagnostic coordinates to the model")
			}
			if i == 0 {
				wantConfig := `"generationConfig":{"responseModalities":["AUDIO"]`
				if wantLevel != "" {
					wantConfig += `,"thinkingConfig":{"thinkingLevel":"` + wantLevel + `"}`
				}
				if !strings.Contains(string(raw), wantConfig+`}`) {
					t.Errorf("unexpected generation config in setup %s", raw)
				}
				if !strings.Contains(string(raw), `"name":"draw_highlight"`) {
					t.Errorf("highlight tool missing from setup %s", raw)
				}
				for _, marker := range []string{`"name":"open_in_browser"`, `"path_or_url"`, "Never click Chrome in the Dock"} {
					if strings.Contains(string(raw), marker) != browser {
						t.Errorf("unexpected presence of %q in setup %s", marker, raw)
					}
				}
			}
		case <-ctx.Done():
			t.Fatal("timed out reading model messages")
		}
	}
	files, err := filepath.Glob(filepath.Join(logs, "*.jsonl"))
	if err != nil || len(files) != 1 {
		t.Fatalf("want one session log, got %v (%v)", files, err)
	}
	log, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{token, config.modelKey, config.modelToken, url.QueryEscape(config.modelToken), "DO_NOT_LOG", "bWFjIGRlc2t0b3A=", "bWFjIHNwZWVjaA==", "bW9kZWwgc291bmQ="} {
		if forbidden != "" && strings.Contains(string(log), forbidden) {
			t.Fatalf("found private content in session log")
		}
	}
	for _, want := range []string{`"event":"frame"`, `"event":"tool_calls"`, `"text":"hello [redacted] `, `"event":"model_error"`,
		`"failures":[{"error":"Mac Tools click: input failed ([redacted])","name":"click","ok":false,"position":{"x":1512,"y":982,"unit":"display_pixel"}}]`,
	} {
		if !strings.Contains(string(log), want) {
			t.Errorf("missing log field %s", want)
		}
	}
}

func TestConfigureGeminiThinkingLevel(t *testing.T) {
	for _, tc := range []struct {
		model, level, wantError string
	}{
		{"gemini-3.8-live-extended-thinking", "invalid", "UIH_THINKING_LEVEL must be HIGH, MEDIUM, or LOW"},
		{"gemini-3.8-live", "HIGH", "UIH_THINKING_LEVEL requires the gemini-3.8-live-extended-thinking model"},
	} {
		t.Run(tc.level, func(t *testing.T) {
			t.Setenv("UIH_MODEL", tc.model)
			t.Setenv("UIH_THINKING_LEVEL", tc.level)
			config := Config{Model: selectedModel("")}
			if err := config.configureGemini(); err == nil || err.Error() != tc.wantError {
				t.Fatalf("want %q, got %v", tc.wantError, err)
			}
		})
	}
}

func TestModelTokenDialError(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, r.URL.String(), http.StatusForbidden)
	}))
	defer provider.Close()
	config := Config{ModelBase: "ws" + strings.TrimPrefix(provider.URL, "http"), modelToken: "auth_tokens/test+token"}
	conn, err := dialGemini(t.Context(), config, clientFeatures{})
	if conn != nil {
		_ = conn.CloseNow()
	}
	if err == nil || err.Error() != "WebSocket upgrade HTTP 403" {
		t.Fatal("expected a sanitized handshake error")
	}
}

func TestConfigureModel(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "key")
	if err := os.WriteFile(key, []byte("test-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(dir, "token")
	if err := os.WriteFile(token, []byte("test-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	public := filepath.Join(dir, "public")
	if err := os.WriteFile(public, []byte("test-token\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	multiple := filepath.Join(dir, "multiple")
	if err := os.WriteFile(multiple, []byte("first\nsecond\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, base, keyFile, tokenFile, wantBase, wantKey, wantToken string
	}{
		{name: "default integration", wantBase: DefaultBase},
		{name: "explicit exe.dev integration", base: "wss://gemini-voice.int.exe.xyz", wantBase: "wss://gemini-voice.int.exe.xyz"},
		{name: "custom integration", base: "wss://integration.example", wantBase: "wss://integration.example"},
		{name: "default direct", keyFile: key, wantBase: directBase, wantKey: "test-key"},
		{name: "explicit direct", base: directBase + "/", keyFile: key, wantBase: directBase, wantKey: "test-key"},
		{name: "unsafe key origin", base: DefaultBase, keyFile: key},
		{name: "missing key file", keyFile: key + ".missing"},
		{name: "key directory", keyFile: dir},
		{name: "public key file", keyFile: public},
		{name: "default token", tokenFile: token, wantBase: directBase, wantToken: "test-token"},
		{name: "explicit token", base: directBase + "/", tokenFile: token, wantBase: directBase, wantToken: "test-token"},
		{name: "unsafe token origin", base: DefaultBase, tokenFile: token},
		{name: "both files", keyFile: key, tokenFile: token},
		{name: "missing token file", tokenFile: token + ".missing"},
		{name: "token directory", tokenFile: dir},
		{name: "public token file", tokenFile: public},
		{name: "multiple tokens", tokenFile: multiple},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var config Config
			err := config.configureModel(tc.base, tc.keyFile, tc.tokenFile)
			if config.ModelBase != tc.wantBase || config.modelKey != tc.wantKey || config.modelToken != tc.wantToken || (err != nil) != (tc.wantBase == "") {
				t.Fatalf("unexpected credentials result for %s", tc.name)
			}
		})
	}
}
