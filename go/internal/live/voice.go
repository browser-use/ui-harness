package live

import (
	"context"
	"encoding/base64"
	"sync"
	"time"

	"github.com/browser-use/ui-harness/go/internal/livewire"
)

type voiceOutput struct {
	mac     backend
	mu      sync.Mutex
	mic     bool
	turn    bool
	discard bool
}

func (v *voiceOutput) play(ctx context.Context, pcm []byte) error {
	_, err := callMac(ctx, v.mac, "live_play", map[string]any{"pcm": base64.StdEncoding.EncodeToString(pcm)})
	return err
}

func (v *voiceOutput) speaking(ctx context.Context, active bool) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.mic = active
	if active {
		v.discard = v.turn
		return v.play(ctx, nil)
	}
	return nil
}

func (v *voiceOutput) receive(ctx context.Context, msg livewire.Message) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	switch msg.Type {
	case "model_audio":
		v.turn = true
		if v.mic {
			v.discard = true
		}
		if !v.discard && len(msg.Data) > 0 {
			return v.play(ctx, msg.Data)
		}
	case "model_interrupted":
		v.turn, v.discard = false, false
		return v.play(ctx, nil)
	case "model_turn_complete":
		v.turn, v.discard = false, false
	}
	return nil
}

func (v *voiceOutput) drain(ctx context.Context) error {
	drain, cancel := context.WithTimeout(ctx, 32*time.Second)
	defer cancel()
	_, err := callMac(drain, v.mac, "live_play", map[string]any{"drain": true})
	return err
}
