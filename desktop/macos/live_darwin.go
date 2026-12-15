package main

/*
#cgo LDFLAGS: -framework AVFoundation
#include <stdlib.h>
#include "native.h"
*/
import "C"

import (
	"context"
	"encoding/base64"
	"errors"
	"math"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/browser-use/ui-harness/desktop/macos/internal/livecontrol"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var liveSession atomic.Pointer[livecontrol.Control]

var liveAudio struct {
	sync.Mutex
	data []byte
}

//export cuLiveInput
func cuLiveInput(kind C.int, pid, tag C.int64_t, repeat C.bool) {
	c := liveSession.Load()
	if c == nil {
		return
	}
	const ownTag = int64(C.CU_EVENT_TAG)
	now := time.Now()
	switch kind {
	case 0:
		c.Mouse(now, int64(pid), int64(tag), ownTag)
	case 1:
		c.Escape(now, int64(pid), int64(tag), ownTag, bool(repeat))
	case 2:
		c.Stop()
	}
}

//export cuLiveState
func cuLiveState() C.int {
	if c := liveSession.Load(); c != nil {
		return C.int(c.Status(time.Now()))
	}
	return C.int(livecontrol.Done)
}

//export cuLiveAllowsInput
func cuLiveAllowsInput() C.bool {
	if c := liveSession.Load(); c != nil {
		state := c.Status(time.Now())
		return C.bool(state != livecontrol.Done && state != livecontrol.Paused)
	}
	return true
}

//export cuLivePCM
func cuLivePCM(data *C.uchar, length C.int) {
	liveAudio.Lock()
	defer liveAudio.Unlock()
	const maxBytes = 16000 * 2 * 2
	if int(length) <= maxBytes-len(liveAudio.data) {
		liveAudio.data = append(liveAudio.data, C.GoBytes(unsafe.Pointer(data), length)...)
	}
}

func (d *desktop) registerLive(s *mcp.Server) {
	add(s, "live_start", "Start the live session controls and requested audio devices.", func(ctx context.Context, in struct {
		Mic   bool `json:"mic"`
		Voice bool `json:"voice"`
	}) (status, error) {
		c := livecontrol.New()
		if !liveSession.CompareAndSwap(nil, c) {
			return status{}, errors.New("live session already started")
		}
		if failure := C.cu_live_start(C.bool(in.Mic), C.bool(in.Voice)); failure != nil {
			liveSession.CompareAndSwap(c, nil)
			return status{}, errors.New(C.GoString(failure))
		}
		if err := ctx.Err(); err != nil {
			c.Stop()
			C.cu_live_finish()
			return status{}, err
		}
		return status{true}, nil
	})
	type liveUpdate struct {
		Stopped bool   `json:"stopped"`
		PCM     string `json:"pcm,omitempty"`
	}
	add(s, "live_poll", "Read live session state and available microphone PCM.", func(_ context.Context, _ struct{}) (liveUpdate, error) {
		liveAudio.Lock()
		pcm := liveAudio.data
		liveAudio.data = nil
		liveAudio.Unlock()
		return liveUpdate{cuLiveState() == livecontrol.Done, base64.StdEncoding.EncodeToString(pcm)}, nil
	})
	add(s, "live_act", "Wait for user idle before acting, or return to listening.", func(ctx context.Context, in struct {
		Acting bool `json:"acting"`
	}) (status, error) {
		c := liveSession.Load()
		if c == nil {
			return status{}, nil
		}
		if in.Acting {
			if err := c.Wait(ctx); err != nil {
				if errors.Is(err, livecontrol.ErrStopped) {
					return status{}, nil
				}
				return status{}, err
			}
		}
		c.SetActing(in.Acting)
		return status{c.Status(time.Now()) != livecontrol.Done}, nil
	})
	add(s, "live_play", "Queue 24 kHz mono PCM16 for playback. Empty PCM interrupts playback.", func(ctx context.Context, in struct {
		PCM   string `json:"pcm,omitempty"`
		Drain bool   `json:"drain,omitempty"`
	}) (status, error) {
		if in.Drain {
			ticker := time.NewTicker(25 * time.Millisecond)
			defer ticker.Stop()
			for C.cu_live_playing() {
				select {
				case <-ctx.Done():
					return status{}, ctx.Err()
				case <-ticker.C:
				}
			}
			return status{true}, nil
		}
		pcm, err := base64.StdEncoding.DecodeString(in.PCM)
		if err != nil || len(pcm)%2 != 0 || len(pcm) > 48000*10 {
			return status{}, errors.New("invalid model PCM chunk")
		}
		var data *C.uchar
		if len(pcm) > 0 {
			data = (*C.uchar)(unsafe.Pointer(&pcm[0]))
		}
		if !C.cu_live_play(data, C.int(len(pcm))) {
			return status{}, errors.New("macOS audio playback failed")
		}
		return status{true}, nil
	})
	add(s, "live_finish", "Finish the live session and close its audio devices.", func(_ context.Context, _ struct{}) (status, error) {
		if c := liveSession.Load(); c != nil {
			c.Stop()
			C.cu_live_finish()
		}
		return status{true}, nil
	})
	add(s, "live_click", "Post a left click using main-display pixels from the live session.", func(_ context.Context, in struct {
		X float64 `json:"x"`
		Y float64 `json:"y"`
	}) (status, error) {
		d.mu.Lock()
		defer d.mu.Unlock()
		if liveSession.Load() == nil || !cuLiveAllowsInput() {
			return status{}, errors.New("live input is unavailable")
		}
		if err := checkAccessibility(); err != nil {
			return status{}, err
		}
		switch C.cu_live_click(C.double(in.X), C.double(in.Y), C.bool(agentCursor)) {
		case -1:
			return status{}, errors.New("main display geometry is unavailable")
		case 0:
			return status{}, errors.New("macOS could not post the click event")
		default:
			return status{true}, nil
		}
	})
	add(s, "live_highlight", "Show a click-through desktop annotation for two seconds.", func(_ context.Context, in struct {
		X     float64 `json:"x"`
		Y     float64 `json:"y"`
		W     float64 `json:"w"`
		H     float64 `json:"h"`
		Label string  `json:"label"`
	}) (status, error) {
		if !cuLiveAllowsInput() || in.W <= 0 || in.H <= 0 || len(in.Label) > 120 ||
			math.Abs(in.X) > 1e5 || math.Abs(in.Y) > 1e5 || in.W > 1e5 || in.H > 1e5 {
			return status{}, errors.New("invalid highlight bounds or live session unavailable")
		}
		label := C.CString(in.Label)
		defer C.free(unsafe.Pointer(label))
		C.cu_live_highlight(C.double(in.X), C.double(in.Y), C.double(in.W), C.double(in.H), label)
		return status{true}, nil
	})
	s.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			c := liveSession.Load()
			if request, ok := req.(*mcp.CallToolRequest); ok && c != nil {
				switch request.Params.Name {
				case "click", "live_click", "scroll", "press_key", "type_text", "launch_app", "live_highlight":
					if err := c.Wait(ctx); err != nil {
						result := &mcp.CallToolResult{}
						result.SetError(err)
						return result, nil
					}
				}
			}
			return next(ctx, method, req)
		}
	})
}
