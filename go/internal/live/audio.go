package live

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/browser-use/ui-harness/go/internal/livewire"
)

type utterance struct {
	at   time.Duration
	text string
	pcm  []byte
}

func synthesize(ctx context.Context, requests []utterance) error {
	for i := range requests {
		if requests[i].pcm == nil {
			pcm, err := speech(ctx, requests[i].text)
			if err != nil {
				return err
			}
			requests[i].pcm = pcm
		}
	}
	return nil
}

func speech(ctx context.Context, text string) ([]byte, error) {
	dir, err := os.MkdirTemp("", "ui-harness-speech-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "speech.wav")
	cmd := exec.CommandContext(ctx, "/usr/bin/say", "-o", path, "--data-format=LEI16@16000") //nolint:gosec // Fixed system executable, with a private temp output path.
	cmd.Stdin = strings.NewReader(text + "\n")
	if err := cmd.Run(); err != nil {
		return nil, errors.New("macOS say failed to synthesize speech")
	}
	wav, err := os.ReadFile(path) //nolint:gosec // Private temp file created by say.
	if err != nil {
		return nil, err
	}
	return decodeWAV(wav)
}

func decodeWAV(wav []byte) ([]byte, error) {
	if len(wav) < 12 || string(wav[:4]) != "RIFF" || string(wav[8:12]) != "WAVE" {
		return nil, errors.New("say did not produce a WAV file")
	}
	var pcm []byte
	var validFormat bool
	for offset := 12; offset+8 <= len(wav); {
		size := int(binary.LittleEndian.Uint32(wav[offset+4:]))
		start := offset + 8
		if size > len(wav)-start {
			return nil, errors.New("truncated WAV file")
		}
		data := wav[start : start+size]
		switch string(wav[offset : offset+4]) {
		case "fmt ":
			validFormat = len(data) >= 16 &&
				binary.LittleEndian.Uint16(data) == 1 &&
				binary.LittleEndian.Uint16(data[2:]) == 1 &&
				binary.LittleEndian.Uint32(data[4:]) == livewire.Rate &&
				binary.LittleEndian.Uint16(data[14:]) == 16
		case "data":
			pcm = data
		}
		offset = start + size + size%2
	}
	if !validFormat || len(pcm) == 0 || len(pcm)%2 != 0 {
		return nil, errors.New("say WAV must contain mono 16 kHz PCM16")
	}
	return pcm, nil
}

func waitUntil(ctx context.Context, at time.Time) error {
	timer := time.NewTimer(time.Until(at))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return ctx.Err()
	}
}

func streamSpeech(ctx context.Context, pcm []byte, send func(livewire.Message) error) error {
	if err := send(livewire.Message{Type: "activity_start"}); err != nil {
		return err
	}
	const interval = 100 * time.Millisecond
	const bytesPerSecond = livewire.Rate * 2
	const chunk = bytesPerSecond / 10
	start := time.Now()
	for offset := 0; offset < len(pcm); offset += chunk {
		if err := waitUntil(ctx, start.Add(time.Duration(offset/chunk)*interval)); err != nil {
			return err
		}
		if err := send(livewire.Message{Type: "audio", Data: pcm[offset:min(offset+chunk, len(pcm))]}); err != nil {
			return err
		}
	}
	return waitUntil(ctx, start.Add(time.Duration(len(pcm))*time.Second/bytesPerSecond))
}
