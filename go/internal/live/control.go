package live

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"
)

var errStopped = errors.New("live session stopped")

type controls struct {
	mac backend
	pcm chan []byte
}

func run(ctx context.Context, mac *desktop, opts options, stderr io.Writer) error {
	if !privacyEnforced() {
		_, _ = fmt.Fprintln(stderr, "privacy mask DISABLED — streaming raw screen")
	}
	if _, err := mac.prepareWindows(ctx); err != nil {
		return err
	}
	if !mac.liveControls {
		_, _ = fmt.Fprintln(stderr, "Mac Tools is missing live session tools. Running without live controls, microphone input, voice playback, and highlights. Use --text, --speak, or --speak-at for input.")
		opts.mic, opts.voice = false, false
		if err := synthesize(ctx, opts.speech); err != nil {
			return err
		}
		return runSession(ctx, mac, opts, nil, stderr)
	}
	setup, cancelSetup := context.WithTimeout(ctx, 10*time.Second)
	_, err := callMac(setup, mac, "live_start", map[string]any{"mic": opts.mic, "voice": opts.voice})
	cancelSetup()
	if err != nil {
		return err
	}
	var completed bool
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		_, _ = callMac(cleanup, mac, "live_finish", nil)
		cancel()
		if completed {
			// Leave the Done state visible before the helper closes.
			_ = waitUntil(ctx, time.Now().Add(500*time.Millisecond))
		}
	}()

	control := &controls{mac: mac}
	if opts.mic {
		control.pcm = make(chan []byte, 80)
	}
	sessionCtx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	monitored := make(chan struct{})
	go func() {
		defer close(monitored)
		stop(control.monitor(sessionCtx))
	}()
	err = synthesize(sessionCtx, opts.speech)
	if err == nil {
		err = runSession(sessionCtx, mac, opts, control, stderr)
	}
	stop(nil)
	<-monitored
	cause := context.Cause(sessionCtx)
	switch {
	case errors.Is(cause, errStopped), errors.Is(err, errStopped):
		return nil
	case !errors.Is(cause, context.Canceled):
		return cause
	default:
		completed = err == nil
		return err
	}
}

func (c *controls) monitor(ctx context.Context) error {
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		result, err := callMac(ctx, c.mac, "live_poll", nil)
		if err != nil {
			return err
		}
		var update struct {
			Stopped bool   `json:"stopped"`
			PCM     []byte `json:"pcm"`
		}
		if err := structured(result, &update); err != nil {
			return err
		}
		if update.Stopped {
			return errStopped
		}
		if c.pcm != nil && len(update.PCM) != 0 {
			// Retain recent audio while the initial frame or a synthesized turn is sent.
			select {
			case c.pcm <- update.PCM:
			default:
				select {
				case <-c.pcm:
				default:
				}
				c.pcm <- update.PCM
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (c *controls) acting(ctx context.Context, acting bool) error {
	result, err := callMac(ctx, c.mac, "live_act", map[string]any{"acting": acting})
	if err != nil {
		return err
	}
	var state struct{ OK bool }
	if err := structured(result, &state); err != nil {
		return err
	}
	if !state.OK {
		return errStopped
	}
	return nil
}
