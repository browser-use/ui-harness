package relay

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/browser-use/ui-harness/go/internal/livewire"
)

type chatGPTToken struct {
	path  string
	mu    sync.Mutex
	value string
	seen  []string // every token read, so session logs redact rotated ones too
}

// redact replaces every token read so far; a nil holder returns s unchanged.
func (t *chatGPTToken) redact(s string) string {
	if t == nil {
		return s
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, token := range t.seen {
		s = strings.ReplaceAll(s, token, "[redacted]")
	}
	return s
}

func (t *chatGPTToken) current() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.value
}

func (t *chatGPTToken) reload() (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	value, err := livewire.ReadSecretFileLimit(t.path, "UIH_MODEL_KEY_FILE", "Sign in with ChatGPT access token", 16<<10)
	if err == nil {
		t.value = value
		if !slices.Contains(t.seen, value) {
			t.seen = append(t.seen, value)
		}
	}
	return value, err
}

func terraReplayInput(history []any, inputs []object) []any {
	items := make([]any, 0, len(history)+len(inputs))
	items = append(items, history...)
	for _, input := range inputs {
		items = append(items, input)
	}
	// Output items are raw JSON. Only user input can carry a screenshot.
	latestImage := false
	for i := len(items) - 1; i >= 0; i-- {
		item, _ := items[i].(object)
		parts, _ := item["content"].([]object)
		copied := false
		for j := len(parts) - 1; j >= 0; j-- {
			if parts[j]["type"] != "input_image" {
				continue
			}
			if !latestImage {
				latestImage = true
				continue
			}
			if !copied {
				parts = slices.Clone(parts)
				item = maps.Clone(item)
				item["content"] = parts
				items[i] = item
				copied = true
			}
			parts[j] = object{"type": "input_text", "text": "[Earlier screenshot omitted]"}
		}
	}
	return items
}

func readTerraStream(reader io.Reader) (terraResponse, error) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), terraResponseLimit)
	var data bytes.Buffer
	var eventName string
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) != 0 {
			field, value, _ := bytes.Cut(line, []byte(":"))
			value = bytes.TrimPrefix(value, []byte(" "))
			switch string(field) {
			case "event":
				eventName = string(value)
			case "data":
				data.Write(value)
				data.WriteByte('\n')
			}
			continue
		}
		if data.Len() != 0 {
			var event struct {
				Type     string
				Response terraResponse
			}
			if err := json.Unmarshal(data.Bytes(), &event); err != nil {
				return terraResponse{}, errors.New("invalid Responses API stream event")
			}
			if event.Type != "" {
				eventName = event.Type
			}
			switch eventName {
			case "response.completed":
				return event.Response, nil
			case "response.failed", "response.incomplete", "error":
				return terraResponse{}, fmt.Errorf("Responses API stream ended with %s", eventName)
			}
		}
		data.Reset()
		eventName = ""
	}
	return terraResponse{}, errors.New("Responses API stream ended without response.completed")
}

func terraChatGPTHTTPError(status int, body io.Reader) error {
	switch status {
	case http.StatusUnauthorized:
		return errors.New("Responses API HTTP 401: Sign in with ChatGPT authentication failed")
	case http.StatusForbidden, http.StatusTooManyRequests, http.StatusServiceUnavailable:
		var payload struct {
			Error struct{ Code string }
		}
		if err := json.NewDecoder(body).Decode(&payload); err == nil {
			code := payload.Error.Code
			if documentedChatGPTCode(code) {
				return fmt.Errorf("Responses API HTTP %d: %s", status, code)
			}
		}
	}
	return fmt.Errorf("Responses API HTTP %d", status)
}

// documentedChatGPTCode reports whether code is one of the error codes OpenAI
// documents for Sign in with ChatGPT, so no other upstream text reaches the
// client.
func documentedChatGPTCode(code string) bool {
	switch code {
	case "subscription_sharing_user_not_eligible",
		"subscription_sharing_usage_limit_exceeded",
		"subscription_sharing_usage_unavailable",
		"subscription_sharing_unsupported_capability",
		"subscription_sharing_route_not_supported",
		"subscription_sharing_invalid_user",
		"subscription_sharing_user_unavailable":
		return true
	}
	return false
}
