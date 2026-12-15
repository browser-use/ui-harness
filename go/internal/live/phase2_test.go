package live

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/browser-use/ui-harness/go/internal/livewire"
	"github.com/coder/websocket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type testBackend func(context.Context, string, any) (*mcp.CallToolResult, error)

func (fn testBackend) Call(ctx context.Context, tool string, args any) (*mcp.CallToolResult, error) {
	return fn(ctx, tool, args)
}

func (testBackend) HasTool(context.Context, string) (bool, error) { return true, nil }

func TestLocalStopDuringRelaySetup(t *testing.T) {
	connected := make(chan struct{})
	finished := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(livewire.VoiceHeader) != "1" || r.Header.Get(livewire.HighlightHeader) != "1" {
			t.Error("live did not advertise voice and highlight")
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		close(connected)
		_, _, _ = conn.Read(r.Context())
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	backend := testBackend(func(_ context.Context, name string, args any) (*mcp.CallToolResult, error) {
		switch name {
		case "live_poll":
			select {
			case <-connected:
				return &mcp.CallToolResult{StructuredContent: map[string]bool{"stopped": true}}, nil
			default:
				return &mcp.CallToolResult{StructuredContent: map[string]bool{"stopped": false}}, nil
			}
		case "live_finish":
			close(finished)
		case "live_start":
			if flags := args.(map[string]any); flags["mic"] != true || flags["voice"] != true {
				t.Errorf("live_start options: %v", flags)
			}
		default:
			t.Errorf("unexpected Mac Tools call %q", name)
		}
		return &mcp.CallToolResult{}, nil
	})
	mac, err := newDesktop(ctx, backend, func(_ context.Context, script string) ([]byte, error) {
		if !strings.HasSuffix(script, onScreenWindows) {
			t.Fatalf("unexpected AppKit query: %s", script)
		}
		return []byte(finderWindows), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	opts := options{mic: true, voice: true, url: "ws" + strings.TrimPrefix(server.URL, "http")}
	var stderr bytes.Buffer
	if err := run(ctx, mac, opts, &stderr); err != nil || ctx.Err() != nil {
		t.Fatalf("local Stop did not end setup cleanly: %v (%v)", err, ctx.Err())
	}
	if stderr.Len() != 0 {
		t.Fatalf("unexpected notice: %s", stderr.String())
	}
	select {
	case <-finished:
	default:
		t.Fatal("live session did not clean up")
	}
}

func TestMicChunking(t *testing.T) {
	quiet := make([]byte, micFrameBytes)
	loud := bytes.Repeat([]byte{0, 8}, micFrameBytes/2)
	input := append(bytes.Repeat(quiet, 8), loud...)
	input = append(input, loud...)
	input = append(input, bytes.Repeat(quiet, micSilence)...)

	var detected microphoneSpeech
	var events []string
	var sent bytes.Buffer
	for offset := 0; offset < len(input); offset += 137 {
		chunk := input[offset:min(offset+137, len(input))]
		if err := detected.feed(chunk, func(msg livewire.Message) error {
			if msg.Type != "audio" {
				events = append(events, msg.Type)
			} else {
				if len(msg.Data)%micFrameBytes != 0 {
					t.Fatalf("misaligned audio chunk: %d", len(msg.Data))
				}
				sent.Write(msg.Data)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Join(events, " ") != "activity_start activity_end" || detected.active {
		t.Fatalf("wrong microphone activity: %v, active=%v", events, detected.active)
	}
	if want := input[4*micFrameBytes:]; !bytes.Equal(sent.Bytes(), want) {
		t.Fatalf("microphone sent %d bytes, want %d with preroll and trailing silence", sent.Len(), len(want))
	}
}

func TestBargeInDiscardsQueuedAndStaleAudio(t *testing.T) {
	var played [][]byte
	mac := testBackend(func(_ context.Context, name string, args any) (*mcp.CallToolResult, error) {
		if name != "live_play" {
			t.Fatalf("unexpected tool %q", name)
		}
		pcm, err := base64.StdEncoding.DecodeString(args.(map[string]any)["pcm"].(string))
		if err != nil {
			t.Fatal(err)
		}
		played = append(played, pcm)
		return &mcp.CallToolResult{}, nil
	})
	voice := voiceOutput{mac: mac}
	ctx := t.Context()
	send := func(kind string, data []byte) {
		t.Helper()
		if err := voice.receive(ctx, livewire.Message{Type: kind, Data: data}); err != nil {
			t.Fatal(err)
		}
	}
	speaking := func(active bool) {
		t.Helper()
		if err := voice.speaking(ctx, active); err != nil {
			t.Fatal(err)
		}
	}
	send("model_audio", []byte{1, 0})
	speaking(true)
	send("model_audio", []byte{2, 0})
	speaking(false)
	send("model_audio", []byte{3, 0})
	send("model_interrupted", nil)
	send("model_turn_complete", nil)
	send("model_audio", []byte{4, 0})
	if len(played) != 4 || !bytes.Equal(played[0], []byte{1, 0}) || len(played[1]) != 0 ||
		len(played[2]) != 0 || !bytes.Equal(played[3], []byte{4, 0}) {
		t.Fatalf("expected original audio, two playback stops, and new audio, got %v", played)
	}
}

func TestHighlightMapsFramePixels(t *testing.T) {
	backend := testBackend(func(_ context.Context, name string, args any) (*mcp.CallToolResult, error) {
		if name != "live_highlight" {
			t.Fatalf("unexpected tool %q", name)
		}
		mapped, _ := json.Marshal(args)
		if want := `{"h":100,"label":"Control","w":200,"x":112,"y":58}`; string(mapped) != want {
			t.Fatalf("got %s, want %s", mapped, want)
		}
		return &mcp.CallToolResult{}, nil
	})
	mac, err := newDesktop(t.Context(), backend, nil)
	if err != nil {
		t.Fatal(err)
	}
	screen := geometry{X: 12, Y: 8, Width: 800, Height: 400, pixelsX: 1600, pixelsY: 800}
	call := livewire.Call{Name: "draw_highlight", Args: json.RawMessage(`{"x":200,"y":100,"w":400,"h":200,"label":"Control"}`)}
	if out, err := mac.execute(t.Context(), screen, nil, call); err != nil || !out.OK {
		t.Fatalf("highlight: %+v, %v", out, err)
	}
	call.Args = json.RawMessage(`{"x":1500,"y":100,"w":200,"h":200,"label":"offscreen"}`)
	if _, err := mac.execute(t.Context(), screen, nil, call); err == nil {
		t.Fatal("allowed highlight extending outside the frame")
	}
}
