package relay

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/browser-use/ui-harness/go/internal/livewire"
)

const (
	testChatGPTToken     = "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ0ZXN0In0.signature"
	completedTerraStream = "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n"
)

func testChatGPTAPI(t *testing.T, handler http.HandlerFunc) (terraAPI, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "access-token")
	if err := os.WriteFile(path, []byte(testChatGPTToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	config := Config{Model: terraModel}
	if err := config.configureProvider(chatGPTAuth, openAIBase+"/v1/", path, ""); err != nil {
		t.Fatal(err)
	}
	if config.ModelBase != openAIBase {
		t.Fatalf("SIWC model base = %q", config.ModelBase)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	config.ModelBase = server.URL
	return newTerraAPI(config, clientFeatures{}), path
}

func TestTerraChatGPTHistory(t *testing.T) {
	reasoning := `{"id":"rs_1","type":"reasoning","encrypted_content":"ciphertext","summary":[]}`
	call := `{"id":"fc_1","type":"function_call","status":"completed","call_id":"call-1","name":"click","arguments":"{\"x\":1}"}`
	message := `{"id":"msg_1","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"Clicked","annotations":[]}]}`
	output := `{"call_id":"call-1","output":"ok","type":"function_call_output"}`
	user := func(text, image string) object {
		return object{"role": "user", "content": []object{
			{"type": "input_text", "text": text},
			{"type": "input_image", "image_url": image},
		}}
	}
	omitted := func(text string) string {
		return fmt.Sprintf(`{"content":[{"text":%q,"type":"input_text"},{"text":"[Earlier screenshot omitted]","type":"input_text"}],"role":"user"}`, text)
	}
	marshal := func(item object) string {
		data, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	first, second, third := user("first", "image-one"), user("second", "image-two"), user("third", "image-three")
	want := [][]string{
		{marshal(first)},
		{omitted("first"), reasoning, call, output, marshal(second)},
		{omitted("first"), reasoning, call, output, omitted("second"), message, marshal(third)},
		{marshal(user("delegated", "data:image/jpeg;base64,c2NyZWVu"))},
		{marshal(user("delegated", "data:image/jpeg;base64,c2NyZWVu"))},
	}
	replies := []string{reasoning + "," + call, message, "", message, message}
	var requests atomic.Int32
	api, _ := testChatGPTAPI(t, func(w http.ResponseWriter, r *http.Request) {
		step := int(requests.Add(1)) - 1
		if step >= len(want) {
			t.Errorf("unexpected request %d", step)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer "+testChatGPTToken {
			t.Error("unexpected HTTP request")
		}
		fields := map[string]string{
			"model": "", "instructions": "", "tools": "", "input": "", "reasoning": "",
			"store": "false", "stream": "true", "parallel_tool_calls": "false", "include": `["reasoning.encrypted_content"]`,
		}
		if step == 1 {
			fields["tool_choice"] = `"none"`
		}
		if len(body) != len(fields) {
			t.Errorf("step %d: request has %d fields, want %d", step, len(body), len(fields))
		}
		for key, value := range fields {
			if raw, ok := body[key]; !ok || value != "" && string(raw) != value {
				t.Errorf("step %d: %s = %s, want %s", step, key, raw, value)
			}
		}
		var tools []struct{ Type string }
		if err := json.Unmarshal(body["tools"], &tools); err != nil || len(tools) == 0 {
			t.Error("expected Terra tools")
		}
		for _, tool := range tools {
			if tool.Type != "function" {
				t.Errorf("unexpected tool type %q", tool.Type)
			}
		}
		var inputs []json.RawMessage
		if err := json.Unmarshal(body["input"], &inputs); err != nil || !slices.EqualFunc(inputs, want[step], func(got json.RawMessage, want string) bool {
			return string(got) == want
		}) {
			t.Errorf("step %d: input = %s, want %v", step, body["input"], want[step])
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"ignored\"}\n\n")
		_, _ = fmt.Fprintf(w, "event: response.completed\r\ndata: {\"type\":\"response.completed\",\r\ndata: \"response\":{\"id\":\"reply\",\"status\":\"completed\",\"output\":[%s]}}\r\n\r\n", replies[step])
	})
	turns := [][]object{{first}, {{"type": "function_call_output", "call_id": "call-1", "output": "ok"}, second}, {third}}
	for i, inputs := range turns {
		reply, err := api.respond(t.Context(), "ignored-previous-id", inputs, i == 1)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 && (len(reply.calls) != 1 || reply.calls[0].ID != "call-1") || i == 1 && reply.text != "Clicked" {
			t.Fatalf("turn %d: unexpected reply %+v", i, reply)
		}
	}
	t.Setenv("UIH_TERRA_IMAGE_DETAIL", "")
	events := &eventLog{enc: json.NewEncoder(io.Discard), start: time.Now(), secrets: strings.NewReplacer()}
	for range 2 {
		input := terraInput{frame: []byte("screen"), frames: 1, utterances: []string{"delegated"}}
		summary, err := api.drive(t.Context(), events, nil, nil, &input, true, nil)
		if err != nil || summary != "Clicked" {
			t.Fatalf("delegated reply = %q, err = %v", summary, err)
		}
	}
}

func TestTerraChatGPTStreamErrors(t *testing.T) {
	for _, tc := range []struct{ name, stream, want string }{
		{"failed", "data: {\"type\":\"response.failed\",\"message\":\"private\"}\n\n", "Responses API stream ended with response.failed"},
		{"incomplete", "event: response.incomplete\ndata: {}\n\n", "Responses API stream ended with response.incomplete"},
		{"error", "data: {\"type\":\"error\",\"message\":\"private\"}\n\n", "Responses API stream ended with error"},
		{"status", strings.Replace(completedTerraStream, `"status":"completed"`, `"status":"failed"`, 1), "Responses API did not complete the turn"},
		{"truncated", strings.TrimSuffix(completedTerraStream, "\n"), "Responses API stream ended without response.completed"},
		{"oversize", ":" + strings.Repeat(" ", terraResponseLimit) + "\n\n" + completedTerraStream, "Responses API stream ended without response.completed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api, _ := testChatGPTAPI(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, tc.stream)
			})
			if _, err := api.respond(t.Context(), "", nil, false); err == nil || err.Error() != tc.want {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestTerraChatGPTTokenRetry(t *testing.T) {
	for _, name := range []string{"rotated", "double-401", "unreadable"} {
		t.Run(name, func(t *testing.T) {
			var requests atomic.Int32
			var firstBody atomic.Value
			newToken := testChatGPTToken + "2"
			api, path := testChatGPTAPI(t, func(w http.ResponseWriter, r *http.Request) {
				attempt := requests.Add(1)
				data, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if attempt == 1 {
					firstBody.Store(string(data))
					if r.Header.Get("Authorization") != "Bearer "+testChatGPTToken || !strings.Contains(string(data), `"input":[]`) {
						t.Error("unexpected initial request")
					}
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				if string(data) != firstBody.Load() || r.Header.Get("Authorization") != "Bearer "+newToken {
					t.Error("unexpected retry request")
				}
				if name == "double-401" {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, completedTerraStream)
			})
			// The API still holds the original token until the first 401.
			if name == "unreadable" {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(path, []byte(newToken), 0o600); err != nil {
				t.Fatal(err)
			}
			copy := api
			_, err := copy.respond(t.Context(), "", nil, false)
			if name == "rotated" {
				if err != nil || api.chatGPT.current() != newToken {
					t.Fatalf("rotated token was not shared, err = %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "Responses API HTTP 401: Sign in with ChatGPT authentication failed") {
				t.Fatalf("unexpected authentication error: %v", err)
			}
			want := int32(2)
			if name == "unreadable" {
				want = 1
			}
			if got := requests.Load(); got != want {
				t.Fatalf("requests = %d, want %d", got, want)
			}
		})
	}
}

func TestTerraChatGPTHTTPErrors(t *testing.T) {
	for _, status := range []int{400, 403, 429, 503} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			api, _ := testChatGPTAPI(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"error":{"code":"subscription_sharing_usage_limit_exceeded","message":"private upstream message"}}`)
			})
			want := fmt.Sprintf("Responses API HTTP %d", status)
			if status != 400 {
				want += ": subscription_sharing_usage_limit_exceeded"
			}
			if _, err := api.respond(t.Context(), "", nil, false); err == nil || err.Error() != want {
				t.Fatalf("err = %v, want %q", err, want)
			}
		})
	}
}

func TestRelayChatGPTConfiguration(t *testing.T) {
	for _, tc := range []struct{ model, auth, want string }{
		{"gpt-realtime-2", chatGPTAuth, "OpenAI Realtime needs an API key; Sign in with ChatGPT supports Terra only"},
		{DefaultModel, chatGPTAuth, "Gemini Live does not support Sign in with ChatGPT"},
		{terraModel, "api-key", "UIH_MODEL_AUTH must be empty or chatgpt"},
		{terraModel, chatGPTAuth, "UIH_MODEL_KEY_FILE is required for Sign in with ChatGPT"},
	} {
		config := Config{Model: tc.model}
		if err := config.configureProvider(tc.auth, "", "", ""); err == nil || err.Error() != tc.want {
			t.Errorf("%s with auth %q: err = %v, want %q", tc.model, tc.auth, err, tc.want)
		}
	}
	config := Config{Model: terraModel}
	path := filepath.Join(t.TempDir(), "access-token")
	token := "header." + strings.Repeat("x", (16<<10)-len("header..signature")) + ".signature"
	if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := config.configureProvider(chatGPTAuth, "", path, ""); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ auth, base, tokenFile string }{
		{"", "", ""},
		{chatGPTAuth, terraBase, ""},
		{chatGPTAuth, "", path},
	} {
		if err := config.configureProvider(tc.auth, tc.base, path, tc.tokenFile); err == nil {
			t.Errorf("accepted invalid credentials with auth %q, base %q, token file %q", tc.auth, tc.base, tc.tokenFile)
		}
	}
	if err := os.WriteFile(path, []byte(token+"x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := config.configureProvider(chatGPTAuth, "", path, ""); err == nil {
		t.Error("accepted an oversized SIWC token")
	}
}

func TestRelayProvidersUsage(t *testing.T) {
	for _, auth := range []string{"", chatGPTAuth} {
		t.Setenv("UIH_MODEL_AUTH", auth)
		out, err := os.CreateTemp(t.TempDir(), "help")
		if err != nil {
			t.Fatal(err)
		}
		func() {
			stderr := os.Stderr
			os.Stderr = out
			defer func() { os.Stderr = stderr }()
			if code := CLI([]string{"--help"}); code != 0 {
				t.Errorf("help exit code = %d", code)
			}
		}()
		_ = out.Close()
		help, err := os.ReadFile(out.Name())
		if err != nil {
			t.Fatal(err)
		}
		want := "providers: gemini-live " + terraModel
		if auth == "" {
			want += " openai-realtime"
		}
		if !strings.Contains(string(help), "\n"+want+"\n") {
			t.Errorf("help for auth %q did not contain %q", auth, want)
		}
	}
}

func TestTerraChatGPTUndocumentedCodeHidden(t *testing.T) {
	api, _ := testChatGPTAPI(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"error":{"code":"subscription_sharing_private_text","message":"private message"}}`)
	})
	if _, err := api.respond(t.Context(), "", nil, false); err == nil || err.Error() != "Responses API HTTP 403" {
		t.Fatalf("err = %v, want the bare status", err)
	}
}

func TestChatGPTTokenLogRedaction(t *testing.T) {
	path := filepath.Join(t.TempDir(), "access-token")
	if err := os.WriteFile(path, []byte(testChatGPTToken), 0o600); err != nil {
		t.Fatal(err)
	}
	token := &chatGPTToken{path: path}
	if _, err := token.reload(); err != nil {
		t.Fatal(err)
	}
	rotated := testChatGPTToken + "2"
	if err := os.WriteFile(path, []byte(rotated), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := token.reload(); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	events := &eventLog{enc: json.NewEncoder(&out), start: time.Now(), secrets: strings.NewReplacer(), chatGPT: token}
	args, _ := json.Marshal(map[string]string{"text": "old " + testChatGPTToken + " new " + rotated})
	events.event("tool_calls", 0, []livewire.Call{{ID: "c", Name: "type_text", Args: args}})
	if strings.Contains(out.String(), "eyJ") || !strings.Contains(out.String(), "[redacted]") {
		t.Fatalf("token reached the session log: %s", out.String())
	}
}

func TestTerraReplyDecodesBeforeStatus(t *testing.T) {
	var response terraResponse
	if err := json.Unmarshal([]byte(`{"id":"r","status":"failed","output":[{"type":"function_call","arguments":1}]}`), &response); err != nil {
		t.Fatal(err)
	}
	if _, err := response.reply(); err == nil || err.Error() != "invalid Responses API response" {
		t.Fatalf("err = %v", err)
	}
}
