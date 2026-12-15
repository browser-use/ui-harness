package live

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/browser-use/ui-harness/go/internal/computeruse"
	"github.com/browser-use/ui-harness/go/internal/livewire"
)

const proxyTokenFileEnv = "UIH_PROXY_TOKEN_FILE"

func CLI(args []string, computerCommand string) int {
	opts, path, err := parse(args)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if opts.privacyCheck || opts.preflightOnly {
		mac := &desktop{privacy: opts.windowPrivacy(computerCommand), runJXA: osascript}
		report, err := mac.prepareWindows(ctx)
		if writeErr := json.NewEncoder(os.Stdout).Encode(report); writeErr != nil {
			fmt.Fprintln(os.Stderr, writeErr)
			return 1
		}
		if err != nil && !opts.preflightOnly {
			return 1
		}
		return 0
	}
	if err := start(ctx, opts, path, computerCommand); err != nil && ctx.Err() == nil {
		fmt.Fprintln(os.Stderr, redact(err.Error(), opts.token, opts.proxyToken))
		return 1
	}
	return 0
}

func redact(text string, tokens ...string) string {
	for _, token := range tokens {
		if token != "" {
			text = strings.ReplaceAll(text, token, "[redacted]")
		}
	}
	return text
}

func (opts options) relayHeaders() http.Header {
	header := http.Header{"Authorization": {"Bearer " + opts.token}}
	if opts.proxyToken != "" {
		header.Set("X-Exedev-Authorization", "Bearer "+opts.proxyToken)
	}
	return header
}

func proxyCredential() (string, error) {
	if file := os.Getenv(proxyTokenFileEnv); file != "" {
		return livewire.ReadSecretFile(file, proxyTokenFileEnv, "token")
	}
	return "", nil
}

func parse(args []string) (options, string, error) {
	opts := options{token: os.Getenv(livewire.TokenEnv)}
	flags := flag.NewFlagSet("ui-harness live", flag.ContinueOnError)
	relay := flags.String("relay-url", os.Getenv(livewire.URLenv), "relay base URL")
	initial := flags.String("speak", "", "synthesize and stream an initial request")
	flags.BoolVar(&opts.privacyCheck, "privacy-check", false, "run the desktop privacy preflight and print its JSON report")
	flags.BoolVar(&opts.preflightOnly, "preflight-only", false, "print the desktop privacy preflight verdict without starting a session")
	flags.StringVar(&opts.saveName, "save-file", "", "save the frontmost Save panel with this filename without starting a model session")
	flags.StringVar(&opts.saveFolder, "save-folder", "", "destination folder for --save-file")
	flags.BoolVar(&opts.captureFrame, "capture-frame", false, "write one local JPEG to stdout without starting a model session")
	flags.BoolVar(&opts.mic, "mic", false, "stream the default microphone")
	flags.BoolVar(&opts.voice, "voice", false, "play spoken model replies")
	frameStream := flags.Bool("frame-stream", false, "write the shared JPEG frames to stdout (requires --timeline)")
	flags.StringVar(&opts.text, "text", "", "send a typed initial request")
	flags.Float64Var(&opts.fps, "fps", 1, "screen frames per second, at most 1")
	path := flags.String("timeline", "", "write JSONL timeline to this file (default stdout)")
	flags.Func("speak-at", "seconds text: synthesize and stream a later request (repeatable)", func(value string) error {
		seconds, text, _ := strings.Cut(value, ":")
		delay, err := strconv.ParseFloat(seconds, 64)
		if err != nil || math.IsNaN(delay) || delay < 0 || delay >= float64(math.MaxInt64)/float64(time.Second) || text == "" {
			return errors.New("expected nonnegative seconds followed by text")
		}
		opts.speech = append(opts.speech, utterance{at: time.Duration(delay * float64(time.Second)), text: text})
		return nil
	})
	normalized, err := normalize(args)
	if err != nil {
		return opts, "", err
	}
	if err := flags.Parse(normalized); err != nil {
		return opts, "", err
	}
	if flags.NArg() != 0 || (opts.text != "" && *initial != "") {
		return opts, "", errors.New("use --speak or --text for the initial request")
	}
	if opts.saveName != "" || opts.saveFolder != "" {
		if opts.saveName == "" || opts.saveFolder == "" || opts.privacyCheck || opts.preflightOnly ||
			opts.captureFrame || opts.mic || opts.voice || opts.text != "" || *initial != "" || len(opts.speech) != 0 ||
			*frameStream || *path != "" {
			return opts, "", errors.New("use --save-file and --save-folder together without session options")
		}
		return opts, "", nil
	}
	if opts.privacyCheck || opts.preflightOnly || opts.captureFrame {
		err := opts.parseBrowser()
		return opts, "", err
	}
	if *frameStream {
		if *path == "" {
			return opts, "", errors.New("--frame-stream requires --timeline")
		}
		opts.frameStream = os.Stdout
	}
	if *initial != "" {
		opts.speech = append([]utterance{{text: *initial}}, opts.speech...)
	}
	sort.SliceStable(opts.speech, func(i, j int) bool { return opts.speech[i].at < opts.speech[j].at })
	if !opts.mic && opts.text == "" && len(opts.speech) == 0 {
		return opts, "", errors.New("provide --mic, --speak, --text, or --speak-at")
	}
	if math.IsNaN(opts.fps) || opts.fps <= float64(time.Second)/float64(math.MaxInt64) || opts.fps > 1 {
		return opts, "", errors.New("--fps must be positive and at most 1")
	}
	if opts.token == "" {
		return opts, "", errors.New("UIH_RELAY_TOKEN is required")
	}
	opts.proxyToken, err = proxyCredential()
	if err != nil {
		return opts, "", err
	}
	if err := opts.parseBrowser(); err != nil {
		return opts, "", err
	}
	opts.url, err = endpoint(*relay)
	return opts, *path, err
}

func (opts *options) parseBrowser() error {
	if command := os.Getenv("UIH_LIVE_BROWSER"); command != "" {
		if err := json.Unmarshal([]byte(command), &opts.browser); err != nil || len(opts.browser) == 0 ||
			!filepath.IsAbs(opts.browser[0]) {
			return errors.New("UIH_LIVE_BROWSER must be a JSON argument array with an absolute executable path")
		}
	}
	if pid := os.Getenv("UIH_LIVE_BROWSER_PID"); pid != "" {
		value, err := strconv.ParseInt(pid, 10, 32)
		if err != nil || value <= 0 || len(opts.browser) == 0 {
			return errors.New("UIH_LIVE_BROWSER_PID requires a positive Chrome PID and UIH_LIVE_BROWSER")
		}
		opts.chromePID = int32(value)
	}
	return nil
}

// Convert the two arguments accepted by --speak-at into a single flag value.
func normalize(args []string) ([]string, error) {
	var normalized []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "--speak-at", "-speak-at":
			if i+2 >= len(args) {
				return nil, errors.New("--speak-at requires seconds and text")
			}
			normalized = append(normalized, "--speak-at="+args[i+1]+":"+args[i+2])
			i += 2
		case "--speak", "-speak", "--text", "-text", "--timeline", "-timeline", "--relay-url", "-relay-url", "--fps", "-fps", "--save-file", "-save-file", "--save-folder", "-save-folder":
			normalized = append(normalized, arg)
			if i+1 < len(args) {
				i++
				normalized = append(normalized, args[i])
			}
		default:
			normalized = append(normalized, arg)
		}
	}
	return normalized, nil
}

func endpoint(base string) (string, error) {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("set UIH_RELAY_URL or --relay-url to the relay's HTTP(S) or WebSocket URL")
	}
	switch u.Scheme {
	case "https", "wss":
		u.Scheme = "wss"
	case "http", "ws":
		u.Scheme = "ws"
	default:
		return "", errors.New("expected an HTTP(S) or WebSocket relay URL")
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = livewire.Path
	}
	return u.String(), nil
}

func start(ctx context.Context, opts options, path, computerCommand string) error {
	setup, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	backend, err := computeruse.Connect(setup, computerCommand)
	if err != nil {
		return err
	}
	defer func() { _ = backend.Close() }()
	if opts.saveName != "" {
		ok, err := backend.HasTool(setup, "save_file")
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("save requires updated Mac Tools")
		}
		mac := &desktop{backend: backend}
		save, stop := context.WithTimeout(ctx, 15*time.Second)
		defer stop()
		_, err = mac.save(save, opts.saveName, opts.saveFolder)
		return err
	}
	if opts.captureFrame {
		mac := &desktop{backend: backend, privacy: opts.windowPrivacy(computerCommand), runJXA: osascript}
		capture, stop := context.WithTimeout(ctx, 15*time.Second)
		defer stop()
		frame, _, err := mac.capture(capture)
		if err != nil {
			return err
		}
		_, err = os.Stdout.Write(frame)
		return err
	}
	mac, err := newDesktop(setup, backend, osascript)
	cancel()
	if err != nil {
		return err
	}
	mac.privacy = opts.windowPrivacy(computerCommand)
	opts.timeline = os.Stdout
	if path != "" {
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600) //nolint:gosec // Operator-selected timeline file.
		if err != nil {
			return err
		}
		defer func() { _ = file.Close() }()
		opts.timeline = file
	}
	return run(ctx, mac, opts, os.Stderr)
}

func (opts options) windowPrivacy(computerCommand string) windowPrivacy {
	if computerCommand != "" {
		computerCommand = filepath.Clean(computerCommand)
		if strings.HasSuffix(computerCommand, ".app") {
			computerCommand = filepath.Join(computerCommand, "Contents", "MacOS", "ui-harness-mac-tools")
		}
	}
	return windowPrivacy{chromePID: opts.chromePID, helperPath: computerCommand}
}
