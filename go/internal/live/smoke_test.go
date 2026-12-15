package live

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/browser-use/ui-harness/go/internal/livewire"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
)

const fishRequest = "Make a simple one-page fish-themed website in TextEdit, save it as fish.html on the Desktop and open it in Chrome."

// TestRelaySmoke requires a running relay. The speech path also needs espeak-ng and ffmpeg.
func TestRelaySmoke(t *testing.T) {
	if os.Getenv("UIH_SMOKE") != "1" {
		t.Skip("set UIH_SMOKE=1 to run the model smoke test")
	}
	url, err := endpoint(os.Getenv(livewire.URLenv))
	if err != nil {
		t.Fatal(err)
	}
	proxyToken, err := proxyCredential()
	if err != nil {
		t.Fatal(err)
	}
	opts := options{token: os.Getenv(livewire.TokenEnv), proxyToken: proxyToken}
	ctx, cancel := context.WithTimeout(t.Context(), 75*time.Second)
	defer cancel()
	text := os.Getenv("UIH_SMOKE_TEXT") != ""
	var pcm []byte
	if !text {
		wav, err := exec.CommandContext(ctx, "espeak-ng", "--stdout", "-v", "en-us", fishRequest).Output()
		if err != nil {
			t.Fatal(err)
		}
		ffmpeg := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-i", "pipe:0", "-ac", "1", "-ar", "16000", "-f", "s16le", "pipe:1")
		ffmpeg.Stdin = bytes.NewReader(wav)
		pcm, err = ffmpeg.Output()
		if err != nil {
			t.Fatal(err)
		}
	}
	start := time.Now()
	conn, err := livewire.Dial(ctx, url, opts.relayHeaders())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()
	if err := awaitReady(ctx, conn); err != nil {
		t.Fatal(err)
	}
	t.Logf("ready_ms=%d", time.Since(start).Milliseconds())
	send := func(msg livewire.Message) error { return livewire.Write(ctx, conn, msg) }
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	frame := syntheticDesktop(t, false, "")
	// For speech, send the initial frame during explicit input activity.
	if !text {
		firstAudio := true
		check(streamSpeech(ctx, pcm, func(msg livewire.Message) error {
			if err := send(msg); err != nil {
				return err
			}
			if firstAudio {
				firstAudio = false
				return send(livewire.Message{Type: "frame", Data: frame})
			}
			return nil
		}))
	} else {
		check(send(livewire.Message{Type: "frame", Data: frame}))
	}
	end := time.Now()
	if text {
		check(send(livewire.Message{Type: "text", Text: fishRequest}))
	} else {
		check(send(livewire.Message{Type: "activity_end"}))
	}
	var feedback time.Time
	observation, stop := context.WithTimeout(ctx, 60*time.Second)
	defer stop()
	for {
		var msg livewire.Message
		if err := wsjson.Read(observation, conn, &msg); err != nil {
			t.Fatal("timed out before observing two tool call batches")
		}
		if msg.Type == "error" {
			t.Fatal(msg.Text)
		}
		if msg.Type == "model_turn_complete" {
			t.Fatal("model finished before producing two tool call batches")
		}
		if msg.Type != "tool_calls" {
			continue
		}
		if len(msg.Calls) == 0 {
			t.Fatal("relay sent an empty tool call batch")
		}
		if feedback.IsZero() {
			t.Logf("first_action_ms=%d", time.Since(end).Milliseconds())
		}
		for _, call := range msg.Calls {
			args := call.Args
			if call.Name == "type_text" {
				var typed struct{ Text string }
				_ = json.Unmarshal(args, &typed)
				args, _ = json.Marshal(map[string]int{"text_bytes": len(typed.Text)})
			}
			t.Logf("request_end_ms=%d after_feedback=%t tool=%s args=%s", time.Since(end).Milliseconds(), !feedback.IsZero(), call.Name, args)
		}
		if !feedback.IsZero() {
			return
		}

		var typed struct{ Text string }
		var results []livewire.Result
		for _, call := range msg.Calls {
			if call.Name == "type_text" {
				_ = json.Unmarshal(call.Args, &typed)
			}
			results = append(results, livewire.Result{ID: call.ID, Name: call.Name, Response: livewire.Output{OK: true}})
		}
		refreshed := livewire.Message{Type: "frame", Data: syntheticDesktop(t, true, typed.Text)}
		response := livewire.Message{Type: "tool_results", Results: results}
		check(waitUntil(ctx, end.Add(time.Second)))
		if os.Getenv("UIH_SMOKE_ACTIVITY") != "" {
			check(send(response))
			check(send(livewire.Message{Type: "activity_start"}))
			check(send(refreshed))
			check(send(livewire.Message{Type: "activity_end"}))
		} else if os.Getenv("UIH_SMOKE_FRAME_AFTER") != "" {
			check(send(response))
			check(send(refreshed))
		} else {
			check(send(refreshed))
			check(send(response))
		}
		feedback = time.Now()
		t.Logf("feedback_ms=%d", feedback.Sub(end).Milliseconds())
	}
}

func syntheticDesktop(t *testing.T, refreshed bool, typed string) []byte {
	t.Helper()
	screen := image.NewRGBA(image.Rect(0, 0, 1280, 800))
	fill := func(rect image.Rectangle, c color.Color) {
		draw.Draw(screen, rect, image.NewUniform(c), image.Point{}, draw.Src)
	}
	label := func(x, y int, text string) {
		drawer := font.Drawer{Dst: screen, Src: image.Black, Face: basicfont.Face7x13, Dot: fixed.P(x, y)}
		drawer.DrawString(text)
	}
	fill(screen.Bounds(), color.RGBA{70, 115, 170, 255})
	fill(image.Rect(0, 0, 1280, 26), color.RGBA{235, 235, 240, 255})
	label(20, 17, "TextEdit   File   Edit   Format   View   Window   Help")
	fill(image.Rect(216, 110, 1064, 674), color.White)
	fill(image.Rect(216, 110, 1064, 150), color.RGBA{223, 223, 229, 255})
	label(608, 136, "Untitled")
	label(240, 185, typed)
	if refreshed {
		label(1140, 17, "9:42 AM")
	} else {
		label(1140, 17, "9:41 AM")
	}
	var frame bytes.Buffer
	if err := jpeg.Encode(&frame, screen, nil); err != nil {
		t.Fatal(err)
	}
	return frame.Bytes()
}
