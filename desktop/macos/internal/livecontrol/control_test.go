package livecontrol

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestMouseTakeover(t *testing.T) {
	c := New()
	now := time.Now()
	c.SetActing(true)
	const tag = 1234
	c.Mouse(now, 42, 0, tag)
	c.Mouse(now, 0, tag, tag)
	if got := c.Status(now); got != Acting {
		t.Fatalf("synthetic input changed state to %d", got)
	}

	c.Mouse(now, 0, 0, tag)
	next := now.Add(time.Second)
	c.Mouse(next, 0, 0, tag)
	c.Mouse(next.Add(time.Second), 0, tag, tag)
	if got := c.Status(next.Add(Idle - time.Nanosecond)); got != Paused {
		t.Fatalf("before idle deadline got %d", got)
	}
	if got := c.Status(next.Add(Idle)); got != Acting {
		t.Fatalf("at idle deadline got %d", got)
	}
	c.SetActing(false)
	if got := c.Status(next.Add(Idle)); got != Listening {
		t.Fatalf("after action got %d", got)
	}
}

func TestEscape(t *testing.T) {
	c := New()
	now := time.Now()
	const tag = 1234
	c.Escape(now, 0, 0, tag, false)
	c.Escape(now.Add(time.Millisecond), 0, 0, tag, true)
	c.Escape(now.Add(time.Millisecond), 42, 0, tag, false)
	c.Escape(now.Add(time.Millisecond), 0, tag, tag, false)
	next := now.Add(time.Second + time.Nanosecond)
	c.Escape(next, 0, 0, tag, false)
	if got := c.Status(next); got != Listening {
		t.Fatalf("Escape incorrectly stopped the session: %d", got)
	}
	c.Escape(next.Add(time.Second), 0, 0, tag, false)
	if got := c.Status(next.Add(time.Second)); got != Done {
		t.Fatalf("second Escape did not stop the session: %d", got)
	}
	if err := c.Wait(t.Context()); !errors.Is(err, ErrStopped) {
		t.Fatalf("tool entered after Stop: %v", err)
	}
}

func TestStopAndResumeWaitingActions(t *testing.T) {
	c := New()
	c.Mouse(time.Now(), 0, 0, 1234)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := c.Wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("paused tool should respect cancellation: %v", err)
	}

	result := make(chan error, 1)
	go func() { result <- c.Wait(t.Context()) }()
	c.Stop()
	select {
	case err := <-result:
		if !errors.Is(err, ErrStopped) {
			t.Fatalf("waiting tool returned %v after Stop", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("Stop did not wake waiting tool")
	}

	c = New()
	mouse := time.Now().Add(-Idle + 50*time.Millisecond)
	c.Mouse(mouse, 0, 0, 1234)
	if err := c.Wait(t.Context()); err != nil || time.Since(mouse) < Idle {
		t.Fatalf("tool admitted before idle deadline or failed: %v", err)
	}
}
