package mcpserver

import (
	"errors"
	"net"
	"os"
	"testing"
	"time"

	"github.com/browser-use/ui-harness/go/internal/ipc"
)

// Only a daemon that is not running lets a browser call skip admission.
func TestAdmissionFailsClosed(t *testing.T) {
	t.Setenv("BH_RUNTIME_DIR", t.TempDir())
	_, err := screenCall("absent", map[string]any{"meta": "screen_enter"})
	if !unreachable(err) {
		t.Fatalf("absent daemon: %v", err)
	}
	if exit, err := enterScreen(t.Context(), "absent", false); err != nil || exit == nil {
		t.Fatalf("absent daemon should leave the call to the tool: %v", err)
	}
	// A daemon that accepts but never answers: the call must not run unregistered.
	l, err := net.Listen("unix", ipc.SockPath("mute"))
	if err != nil {
		t.Skip(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	start := time.Now()
	if _, err := enterScreen(t.Context(), "mute", false); err == nil || unreachable(err) || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("silent daemon admitted the call: %v after %s", err, time.Since(start))
	}
	t.Setenv("BU_NAME", "mute")
	if _, err := desktopGate(t.Context(), "computer_click", false, nil); err == nil {
		t.Fatal("silent daemon let a desktop action skip the lease")
	}
}
