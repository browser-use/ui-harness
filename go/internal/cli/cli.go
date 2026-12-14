// Package cli handles UI Harness setup and operator commands.
package cli

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/browser-use/ui-harness/go/internal/admin"
	"github.com/browser-use/ui-harness/go/internal/assets"
	"github.com/browser-use/ui-harness/go/internal/recorder"
	"github.com/browser-use/ui-harness/go/internal/telemetry"
	"github.com/browser-use/ui-harness/go/internal/video"
)

const help = `UI Harness

Agent setup:
  codex mcp add ui_harness -- ui-harness mcp

The MCP server starts the browser daemon on the first browser tool call.

Commands:
  ui-harness mcp              serve browser and configured desktop tools over MCP
  ui-harness relay            serve a realtime model session for a Mac
  ui-harness live             run a realtime desktop session on a Mac
  ui-harness --version        print the installed version
  ui-harness --doctor         diagnose install, daemon, and browser state
  ui-harness doctor           same as --doctor
  ui-harness doctor --json [--require-existing-daemon]
                                    print machine-readable runtime health
  ui-harness doctor --fix-snap   print how to fix Snap Chromium blocking CDP (Linux)
  ui-harness mac-approve         approve Chrome's macOS remote debugging sheet
  ui-harness auth login          sign in to Browser Use Cloud for cloud browsers
  ui-harness auth login --device-code   sign in from SSH/headless environments
  ui-harness auth status         show Browser Use Cloud auth state
  ui-harness auth logout         remove stored Browser Use Cloud auth
  ui-harness skill               print the ui-harness skill text
  ui-harness recordings          show recording status and recent sessions
  ui-harness recordings --latest   print the newest recording directory
  ui-harness recordings enable   save browser actions locally by default
  ui-harness recordings disable  stop saving browser actions by default
  ui-harness video init <recording>      prepare a recording for editing
  ui-harness video review <recording>    compile and review the video
  ui-harness video export <recording> --reviewed   export a verified MP4
  ui-harness telemetry status    show anonymous telemetry opt-out state
  ui-harness --reload         stop the daemon so next call picks up code changes
`

const usage = "Usage: ui-harness mcp | ui-harness --help"

func telemetryCommand(args []string) string {
	if len(args) == 0 {
		return "usage"
	}
	switch a := args[0]; a {
	case "-h", "--help":
		return "help"
	case "--version":
		return "version"
	case "--doctor", "doctor":
		return "doctor"
	case "--update":
		return "update"
	case "--reload":
		return "reload"
	case "auth", "skill", "mac-approve", "recordings", "telemetry", "video":
		return a
	}
	return "usage"
}

// tail keeps the last limit bytes written plus the total rune count.
type tail struct {
	mu     sync.Mutex
	limit  int
	buf    []byte
	length int
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.length += len([]rune(string(p)))
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.limit*4 {
		t.buf = t.buf[len(t.buf)-t.limit*4:]
	}
	return len(p), nil
}

func (t *tail) text() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	r := []rune(string(t.buf))
	if len(r) > t.limit {
		r = r[len(r)-t.limit:]
	}
	return string(r)
}

// redirect tees an os.File (stdout/stderr) through a pipe into t.
func redirect(f **os.File, t *tail) func() {
	orig := *f
	r, w, err := os.Pipe()
	if err != nil {
		return func() {}
	}
	*f = w
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.MultiWriter(orig, t), r)
		close(done)
	}()
	return func() {
		_ = w.Close()
		<-done
		*f = orig
	}
}

// Main runs the CLI and returns the process exit code.
func Main(args []string) int {
	if len(args) > 0 && args[0] == "telemetry" {
		return telemetry.RunCLI(args[1:])
	}
	start := time.Now()
	command := telemetryCommand(args)
	stdoutTail := &tail{limit: 20_000}
	stderrTail := &tail{limit: 500}
	restoreOut := redirect(&os.Stdout, stdoutTail)
	restoreErr := redirect(&os.Stderr, stderrTail)
	code := run(args)
	restoreOut()
	restoreErr()
	ev := telemetry.CLIEvent{Action: "completed", Command: command, Duration: time.Since(start).Seconds(), ExitCode: code}
	if stdoutTail.length > 0 {
		ev.OutputLength = &stdoutTail.length
	}
	if code != 0 {
		ev.Action = "error"
		if text := strings.TrimSpace(stderrTail.text()); text != "" {
			ev.Error = &text
		}
	}
	telemetry.CaptureCLIEvent(ev)
	return code
}

func run(args []string) int {
	first := ""
	if len(args) > 0 {
		first = args[0]
	}
	switch first {
	case "-h", "--help":
		fmt.Print(help)
		return 0
	case "--version":
		fmt.Println(admin.Version())
		return 0
	case "--doctor":
		return admin.Doctor()
	case "doctor":
		return doctor(args[1:])
	case "auth":
		return Auth(args[1:])
	case "mac-approve":
		return admin.MacApprove(args[1:])
	case "skill":
		if len(args) != 1 {
			fmt.Fprintln(os.Stderr, "usage: ui-harness skill")
			return 2
		}
		fmt.Print(assets.Skill)
		return 0
	case "recordings":
		return recordings(args[1:])
	case "video":
		return video.CLI(args[1:])
	case "--reload":
		if err := admin.RestartDaemon("", false); err != nil {
			fmt.Fprintln(os.Stderr, "ui-harness: "+err.Error())
			return 1
		}
		fmt.Println("daemon stopped — will restart fresh on next call")
		return 0
	}
	fmt.Fprintln(os.Stderr, usage)
	return 2
}

func doctor(rest []string) int {
	if len(rest) == 1 && rest[0] == "--fix-snap" {
		return admin.DoctorFixSnap()
	}
	seen := map[string]bool{}
	ok := len(rest) > 0
	for _, a := range rest {
		if (a != "--json" && a != "--require-existing-daemon") || seen[a] {
			ok = false
		}
		seen[a] = true
	}
	if ok && seen["--json"] {
		return admin.DoctorJSON(seen["--require-existing-daemon"])
	}
	if len(rest) > 0 {
		fmt.Fprintln(os.Stderr, "usage: ui-harness doctor [--fix-snap|--json [--require-existing-daemon]]")
		return 2
	}
	return admin.Doctor()
}

func recordings(rest []string) int {
	e := recorder.FromProcess()
	switch strings.Join(rest, " ") {
	case "--latest":
		l := recorder.Latest()
		if l == "" {
			fmt.Fprintln(os.Stderr, "no recordings found")
			return 1
		}
		fmt.Println(l)
		return 0
	case "enable", "disable":
		on := rest[0] == "enable"
		if err := recorder.SetAuto(e, on); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		state := "disabled"
		if on {
			state = "enabled"
		}
		fmt.Printf("auto-recording preference %s\n", state)
		return 0
	case "":
	default:
		fmt.Fprintln(os.Stderr, "usage: ui-harness recordings [--latest|enable|disable]")
		return 2
	}
	on, source := recorder.AutoSetting(e)
	state := "off"
	if on {
		state = "on"
	}
	fmt.Printf("auto-recording: %s (%s)\n", state, source)
	active := recorder.Dir(e)
	if active == "" {
		active = "none"
	}
	fmt.Printf("active: %s\n", active)
	latest := "none"
	if all := recorder.All(); len(all) > 0 {
		latest = all[0]
	}
	fmt.Printf("latest: %s\n", latest)
	return 0
}
