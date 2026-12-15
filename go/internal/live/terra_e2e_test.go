package live

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/browser-use/ui-harness/go/internal/livewire"
	"github.com/browser-use/ui-harness/go/internal/relay"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const terraModel = "gpt-6.1-terra"

type object = map[string]any

// runTerra drives one live session through an in-process Terra relay whose
// Responses API is modelBase, with tools standing in for Mac Tools.
func runTerra(ctx context.Context, t *testing.T, tools backend, modelBase, request string) (timelineEvents []timelineEvent, replies string) {
	t.Helper()
	server := httptest.NewServer(relay.Handler(relay.Config{
		Token: "relay-token", Model: terraModel, ModelBase: modelBase, LogDir: t.TempDir(),
	}))
	defer server.Close()
	t.Setenv(livewire.TokenEnv, "relay-token")
	t.Setenv(proxyTokenFileEnv, "")
	t.Setenv("UIH_LIVE_BROWSER", "")
	mac, err := newDesktop(ctx, tools, func(_ context.Context, script string) ([]byte, error) {
		if strings.HasSuffix(script, onScreenWindows) {
			return []byte(finderWindows), nil
		}
		return nil, fmt.Errorf("unexpected AppKit query")
	})
	if err != nil {
		t.Fatal(err)
	}
	opts, _, err := parse([]string{"--relay-url", server.URL, "--text", request})
	if err != nil {
		t.Fatal(err)
	}
	var timeline, stderr bytes.Buffer
	opts.timeline = &timeline
	if err := run(ctx, mac, opts, &stderr); err != nil {
		t.Fatalf("live session: %v (stderr %q)", err, stderr.String())
	}
	dec := json.NewDecoder(&timeline)
	for {
		var e timelineEvent
		if err := dec.Decode(&e); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		timelineEvents = append(timelineEvents, e)
	}
	return timelineEvents, stderr.String()
}

// TestTerraEndToEnd runs ui-harness live against the Terra relay and a scripted
// Responses API: frame and prompt in, function calls out, Mac actions executed,
// results and refreshed frames threaded back, then done ends the session.
func TestTerraEndToEnd(t *testing.T) {
	var frame bytes.Buffer
	if err := jpeg.Encode(&frame, image.NewGray(image.Rect(0, 0, 2560, 1600)), nil); err != nil {
		t.Fatal(err)
	}
	frameURL := "data:image/jpeg;base64,"
	call := func(id, name, args string) object {
		return object{"type": "function_call", "call_id": id, "name": name, "arguments": args}
	}
	steps := []struct {
		want   []string
		output []object
	}{
		{
			want:   []string{`"model":"gpt-6.1-terra"`, `"text":"Type fish"`, frameURL, `"name":"click"`, `"name":"save_file"`, `"name":"done"`},
			output: []object{{"type": "reasoning"}, call("c1", "click", `{"x":640,"y":400}`)},
		},
		{
			want:   []string{`"previous_response_id":"r1"`, `"call_id":"c1"`, `"output":"{\"ok\":true}"`, frameURL},
			output: []object{call("c2", "type_text", `{"text":"fish"}`)},
		},
		{
			want:   []string{`"previous_response_id":"r2"`, `"call_id":"c2"`, frameURL},
			output: []object{call("c3", "save_file", `{"name":"fish.html","folder":"/Users/demo/Desktop"}`)},
		},
		{
			want:   []string{`"previous_response_id":"r3"`, `"call_id":"c3"`, `"output":"{\"ok\":true}"`, frameURL},
			output: []object{call("c4", "done", `{"summary":"Saved fish"}`)},
		},
		{
			want:   []string{`"previous_response_id":"r4"`, `"call_id":"c4"`, `"tool_choice":"none"`, `Saved fish`},
			output: []object{{"type": "message", "content": []object{{"type": "output_text", "text": "All done"}}}},
		},
	}
	var mu sync.Mutex
	served := 0
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost || r.URL.Path != "/v1/responses" || served == len(steps) {
			t.Errorf("unexpected request %s %s (after %d)", r.Method, r.URL.Path, served)
			http.Error(w, "unexpected", http.StatusBadRequest)
			return
		}
		step := steps[served]
		served++
		for _, marker := range step.want {
			if !strings.Contains(string(body), marker) {
				t.Errorf("request %d missing %s", served, marker)
			}
		}
		if served > 1 && strings.Contains(string(body), "Type fish") {
			t.Errorf("request %d repeated the user prompt", served)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(object{"id": fmt.Sprintf("r%d", served), "status": "completed", "output": step.output})
	}))
	defer provider.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	backend := &fakeMac{jpeg: frame.Bytes(), canSave: true}
	events, replies := runTerra(ctx, t, backend, provider.URL, "Type fish")

	mu.Lock()
	if served != len(steps) {
		t.Errorf("served %d Responses requests, want %d", served, len(steps))
	}
	mu.Unlock()
	if want := []string{`click {"pid":123,"x":732,"y":458}`, `type_text {"pid":123,"text":"fish"}`, `save_file {"folder":"/Users/demo/Desktop","name":"fish.html"}`}; !slices.Equal(backend.actions, want) {
		t.Errorf("Mac actions %v, want %v", backend.actions, want)
	}
	var names []string
	for _, e := range events {
		names = append(names, e.Event+":"+e.Tool+e.Summary)
	}
	if want := "request_end: first_tool_call:click tool_call:click tool_call:type_text tool_call:save_file tool_call:done done:Saved fish"; strings.Join(names, " ") != want {
		t.Errorf("timeline %v, want %s", names, want)
	}
	if !strings.HasSuffix(replies, "All done\n") {
		t.Errorf("model reply not printed: %q", replies)
	}
}

// typingMac redraws the synthetic TextEdit window with whatever was typed.
type typingMac struct {
	*fakeMac
	t     *testing.T
	typed string
}

func (mac *typingMac) Call(ctx context.Context, tool string, args any) (*mcp.CallToolResult, error) {
	result, err := mac.fakeMac.Call(ctx, tool, args)
	mac.mu.Lock()
	defer mac.mu.Unlock()
	if tool == "type_text" {
		if a, ok := args.(map[string]any); ok {
			text, _ := a["text"].(string)
			mac.typed += text
		}
		mac.jpeg = syntheticDesktop(mac.t, true, mac.typed)
	}
	return result, err
}

// TestTerraLive drives the real gpt-6.1-terra through the openai-voice
// integration (or UIH_MODEL_BASE) against a synthetic TextEdit screen.
func TestTerraLive(t *testing.T) {
	if os.Getenv("UIH_TERRA_LIVE") != "1" {
		t.Skip("set UIH_TERRA_LIVE=1 to call the real Responses API")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	backend := &typingMac{fakeMac: &fakeMac{jpeg: syntheticDesktop(t, false, "")}, t: t}
	start := time.Now()
	events, replies := runTerra(ctx, t, backend, os.Getenv("UIH_MODEL_BASE"),
		"In the open Untitled TextEdit window, type the word fish, then call done.")
	t.Logf("session_ms=%d reply=%q actions=%q", time.Since(start).Milliseconds(), strings.TrimSpace(replies), backend.actions)
	var done bool
	for _, e := range events {
		if e.Event == "tool_call" || e.Event == "first_tool_call" || e.Event == "done" {
			t.Logf("at_ms=%d %s %s %s", e.AtMS, e.Event, e.Tool, e.Summary)
		}
		done = done || e.Event == "done"
	}
	if !done || !strings.Contains(backend.typed, "fish") {
		t.Fatalf("model did not type fish and finish: typed %q", backend.typed)
	}
}
