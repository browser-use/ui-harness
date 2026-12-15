package live

import (
	"context"
	"encoding/binary"
	"time"

	"github.com/browser-use/ui-harness/go/internal/livewire"
)

// Use the same explicit activity messages for live and synthesized speech.
const (
	micFrameBytes = livewire.Rate * 2 / 50 // 20 ms of mono PCM16
	micPreroll    = 6                      // 120 ms, including the onset frames
	micSilence    = 30                     // 600 ms to end an utterance
)

type microphoneSpeech struct {
	pending []byte
	preroll []byte
	loud    int
	silent  int
	active  bool
}

func (m *microphoneSpeech) feed(pcm []byte, emit func(livewire.Message) error) error {
	m.pending = append(m.pending, pcm...)
	for len(m.pending) >= micFrameBytes {
		frame := m.pending[:micFrameBytes]
		m.pending = m.pending[micFrameBytes:]
		loud := speechEnergy(frame)
		if !m.active {
			if len(m.preroll) == micPreroll*micFrameBytes {
				copy(m.preroll, m.preroll[micFrameBytes:])
				m.preroll = m.preroll[:len(m.preroll)-micFrameBytes]
			}
			m.preroll = append(m.preroll, frame...)
			if !loud {
				m.loud = 0
				continue
			}
			m.loud++
			if m.loud < 2 {
				continue
			}
			m.active = true
			m.silent = 0
			if err := emit(livewire.Message{Type: "activity_start"}); err != nil {
				return err
			}
			if err := emit(livewire.Message{Type: "audio", Data: m.preroll}); err != nil {
				return err
			}
			m.preroll = m.preroll[:0]
			continue
		}
		if err := emit(livewire.Message{Type: "audio", Data: frame}); err != nil {
			return err
		}
		if loud {
			m.silent = 0
			continue
		}
		m.silent++
		if m.silent == micSilence {
			m.active, m.loud = false, 0
			if err := emit(livewire.Message{Type: "activity_end"}); err != nil {
				return err
			}
		}
	}
	return nil
}

func speechEnergy(frame []byte) bool {
	var energy int64
	for i := 0; i < len(frame); i += 2 {
		sample := int64(int16(binary.LittleEndian.Uint16(frame[i:])))
		energy += sample * sample
	}
	const threshold = 500
	return energy >= int64(len(frame)/2)*threshold*threshold
}

func (s *session) microphone(ctx context.Context, scheduled []utterance, start time.Time) error {
	var speech microphoneSpeech
	emit := func(msg livewire.Message) error {
		switch msg.Type {
		case "activity_start", "activity_end":
			if s.voice != nil {
				if err := s.voice.speaking(ctx, msg.Type == "activity_start"); err != nil {
					return err
				}
			}
			if msg.Type == "activity_end" {
				return s.endSpeech(ctx, "mic", "")
			}
		}
		return s.send(ctx, msg)
	}
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		var due <-chan time.Time
		if len(scheduled) > 0 && !speech.active {
			delay := time.Until(start.Add(scheduled[0].at))
			if timer == nil {
				timer = time.NewTimer(delay)
			} else {
				timer.Reset(delay)
			}
			due = timer.C
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-due:
			request := scheduled[0]
			scheduled = scheduled[1:]
			if err := s.sendSpeech(ctx, request); err != nil {
				return err
			}
			for range len(s.control.pcm) {
				select {
				case <-s.control.pcm:
				default:
				}
			}
			speech = microphoneSpeech{}
		case pcm := <-s.control.pcm:
			if err := speech.feed(pcm, emit); err != nil {
				return err
			}
		}
	}
}
