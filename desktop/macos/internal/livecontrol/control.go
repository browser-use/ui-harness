// Package livecontrol manages admission to desktop actions during a live session.
package livecontrol

import (
	"context"
	"errors"
	"sync"
	"time"
)

const Idle = 1500 * time.Millisecond

const (
	Listening = iota
	Acting
	Paused
	Done
)

var ErrStopped = errors.New("live session stopped")

type Control struct {
	mu     sync.Mutex
	mouse  time.Time
	escape time.Time
	acting bool
	done   chan struct{}
}

func New() *Control { return &Control{done: make(chan struct{})} }

func physical(sourcePID, sourceTag, ownTag int64) bool {
	return sourcePID == 0 && sourceTag != ownTag
}

func (c *Control) Mouse(at time.Time, sourcePID, sourceTag, ownTag int64) {
	if !physical(sourcePID, sourceTag, ownTag) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.mouse = at
}

func (c *Control) Escape(at time.Time, sourcePID, sourceTag, ownTag int64, repeat bool) {
	if repeat || !physical(sourcePID, sourceTag, ownTag) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.escape.IsZero() && at.Sub(c.escape) <= time.Second {
		c.stop()
	}
	c.escape = at
}

func (c *Control) stop() {
	select {
	case <-c.done:
	default:
		close(c.done)
	}
}

func (c *Control) Stop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stop()
}

func (c *Control) SetActing(acting bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.acting = acting
}

func (c *Control) status(at time.Time) (int, time.Duration) {
	select {
	case <-c.done:
		return Done, 0
	default:
	}
	if !c.mouse.IsZero() {
		if remaining := c.mouse.Add(Idle).Sub(at); remaining > 0 {
			return Paused, remaining
		}
	}
	if c.acting {
		return Acting, 0
	}
	return Listening, 0
}

func (c *Control) Status(at time.Time) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	state, _ := c.status(at)
	return state
}

func (c *Control) Wait(ctx context.Context) error {
	for {
		c.mu.Lock()
		state, remaining := c.status(time.Now())
		c.mu.Unlock()
		switch state {
		case Done:
			return ErrStopped
		case Paused:
			timer := time.NewTimer(remaining)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-c.done:
				timer.Stop()
				return ErrStopped
			case <-timer.C:
			}
		default:
			return ctx.Err()
		}
	}
}
