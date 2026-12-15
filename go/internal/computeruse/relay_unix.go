//go:build unix

package computeruse

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/browser-use/ui-harness/go/internal/paths"
)

const launchctl = "/bin/launchctl"

// CursorEnv turns on the helper's visible agent cursor. launchd does not pass the MCP server's environment to the
// app, so the relay passes it on as an argument.
const CursorEnv = "BH_AGENT_CURSOR"

// launchctlTimeout bounds bootstrap and bootout, so a signal during either still finishes cleanup
// inside the 5 s the MCP transport allows after SIGTERM.
const launchctlTimeout = 2 * time.Second

// RunRelay is the hidden "__mac-tools-stdio <app>" command: it relays MCP stdio to the helper app
// started in the current user's macOS GUI session, where it holds its Accessibility and Screen Recording grants.
func RunRelay(args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: ui-harness __mac-tools-stdio /absolute/path/UI Harness Mac Tools.app")
		return 2
	}
	dir, err := os.MkdirTemp("", "ui-harness-mac-tools-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	label := "local.ui-harness.mac-tools.session." + strconv.FormatInt(time.Now().UnixNano(), 36) + strconv.Itoa(os.Getpid())
	target := "gui/" + strconv.Itoa(os.Getuid()) + "/" + label
	// mu makes SIGTERM or SIGINT wait for a bootstrap in progress. Once bootstrap has been tried, cleanup
	// always boots the job out: an interrupted launchctl may have registered it without reporting success.
	var mu sync.Mutex
	tried := false
	launch := func(job string) error {
		mu.Lock()
		defer mu.Unlock()
		tried = true
		domain := "gui/" + strconv.Itoa(os.Getuid())
		ctx, cancel := context.WithTimeout(context.Background(), launchctlTimeout)
		defer cancel()
		if b, err := exec.CommandContext(ctx, launchctl, "bootstrap", domain, job).CombinedOutput(); err != nil { //nolint:gosec // Fixed system binary.
			return fmt.Errorf("launchctl bootstrap: %w: %s", err, bytes.TrimSpace(b))
		}
		return nil
	}
	cleanup := sync.OnceFunc(func() {
		mu.Lock()
		defer mu.Unlock()
		if tried {
			ctx, cancel := context.WithTimeout(context.Background(), launchctlTimeout)
			defer cancel()
			_ = exec.CommandContext(ctx, launchctl, "bootout", target).Run() //nolint:gosec // Fixed system binary.
		}
		_ = os.RemoveAll(dir)
	})
	// A client that closes its end must get an EPIPE error here, not kill the relay before cleanup.
	signal.Ignore(syscall.SIGPIPE)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, os.Interrupt)
	go func() {
		s := <-sig
		cleanup()
		os.Exit(128 + int(s.(syscall.Signal)))
	}()
	err = relay(args[0], dir, label, launch)
	cleanup()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func relay(app, dir, label string, launch func(job string) error) error {
	server := filepath.Join(app, "Contents", "MacOS", "ui-harness-mac-tools")
	if st, err := os.Stat(server); err != nil || st.Mode()&0o111 == 0 {
		return errors.New("run ./build.sh in desktop/macos to build UI Harness Mac Tools")
	}
	in, out, stderr := filepath.Join(dir, "input"), filepath.Join(dir, "output"), filepath.Join(dir, "stderr")
	for _, p := range []string{in, out} {
		if err := syscall.Mkfifo(p, 0o600); err != nil {
			return err
		}
	}
	// Hold each FIFO open until the app's first response so launchd can attach
	// both stdio descriptors without either side blocking on open.
	inGuard, err := openFifo(in, syscall.O_RDONLY)
	if err != nil {
		return err
	}
	defer func() { _ = inGuard.Close() }()
	inPipe, err := openFifo(in, syscall.O_WRONLY)
	if err != nil {
		return err
	}
	outPipe, err := openFifo(out, syscall.O_RDONLY)
	if err != nil {
		return err
	}
	defer func() { _ = outPipe.Close() }()
	outGuard, err := openFifo(out, syscall.O_WRONLY)
	if err != nil {
		return err
	}
	defer func() { _ = outGuard.Close() }()
	job := filepath.Join(dir, "job.plist")
	if err := os.WriteFile(job, plist(label, server, in, out, stderr, paths.Enabled(os.Getenv(CursorEnv))), 0o600); err != nil {
		return err
	}
	if err := launch(job); err != nil {
		return err
	}
	// Write helper diagnostics before this process closes the MCP stdio stream.
	defer func() {
		file, err := os.Open(stderr) //nolint:gosec // Fixed path in our private launchd directory.
		if err != nil {
			return
		}
		defer func() { _ = file.Close() }()
		if info, err := file.Stat(); err == nil {
			_, _ = file.Seek(max(0, info.Size()-stderrLimit), io.SeekStart)
			_, _ = io.CopyN(os.Stderr, file, stderrLimit)
		}
	}()
	go func() {
		_, _ = io.Copy(inPipe, os.Stdin)
		_ = inPipe.Close()
	}()
	type chunk struct {
		data []byte
		err  error
	}
	first := make(chan chunk, 1)
	go func() {
		buf := make([]byte, 65536)
		n, err := outPipe.Read(buf)
		first <- chunk{buf[:n], err}
	}()
	var c chunk
	select {
	case c = <-first:
	case <-time.After(15 * time.Second):
		return errors.New("UI Harness Mac Tools did not respond in the GUI session")
	}
	if c.err != nil {
		if errors.Is(c.err, io.EOF) {
			return nil
		}
		return c.err
	}
	_ = inGuard.Close()
	_ = outGuard.Close()
	if _, err := os.Stdout.Write(c.data); err != nil {
		return nil //nolint:nilerr // The client went away; cleanup still runs.
	}
	_, _ = io.Copy(os.Stdout, outPipe)
	return nil
}

// openFifo opens a FIFO without waiting for its other end, then makes the descriptor blocking
// before os.NewFile sees it. A blocking file stays out of the runtime poller: Darwin's kqueue
// does not report EOF on a FIFO whose last writer closed, and Close never waits on a pending read.
func openFifo(path string, mode int) (*os.File, error) {
	fd, err := syscall.Open(path, mode|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	if err := syscall.SetNonblock(fd, false); err != nil {
		_ = syscall.Close(fd)
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}

func plist(label, server, in, out, stderr string, cursor bool) []byte {
	var b bytes.Buffer
	str := func(s string) {
		b.WriteString("<string>")
		_ = xml.EscapeText(&b, []byte(s))
		b.WriteString("</string>")
	}
	key := func(s string) { b.WriteString("<key>" + s + "</key>") }
	b.WriteString(xml.Header + `<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n<plist version=\"1.0\"><dict>")
	key("Label")
	str(label)
	key("ProgramArguments")
	b.WriteString("<array>")
	str(server)
	if cursor {
		str("--agent-cursor")
	}
	b.WriteString("</array>")
	key("RunAtLoad")
	b.WriteString("<true/>")
	key("LimitLoadToSessionType")
	str("Aqua")
	key("StandardInPath")
	str(in)
	key("StandardOutPath")
	str(out)
	key("StandardErrorPath")
	str(stderr)
	key("ExitTimeOut")
	b.WriteString("<integer>2</integer>")
	b.WriteString("</dict></plist>\n")
	return b.Bytes()
}
