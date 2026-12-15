// Package relay connects a Mac live session to a model.
package relay

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/browser-use/ui-harness/go/internal/livewire"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

type Config struct {
	Token, ModelBase, Model, LogDir string
	Scheduling                      string
	ThinkingLevel                   string
	ReasoningEffort                 string
	terraRequestModel               string
	modelKey                        string
	modelToken                      string
	chatGPT                         *chatGPTToken
	eventFile                       *os.File
}

const chatGPTAuth = "chatgpt"

func CLI(args []string) int {
	auth := os.Getenv("UIH_MODEL_AUTH")
	flags := flag.NewFlagSet("ui-harness relay", flag.ContinueOnError)
	addr := flags.String("listen", ":8000", "HTTP listen address")
	eventsPath := flags.String("events", "", "write relay events to a new JSONL file")
	model := flags.String("model", DefaultModel, "model for the live session")
	effort := flags.String("reasoning-effort", "low", "reasoning effort for gpt-6.1-terra")
	scheduling := flags.String("scheduling", "", "test non-blocking results with INTERRUPT or WHEN_IDLE")
	defaultUsage := flags.Usage
	flags.Usage = func() {
		defaultUsage()
		providers := "gemini-live " + terraModel
		if auth != chatGPTAuth {
			providers += " openai-realtime"
		}
		_, _ = fmt.Fprintln(flags.Output(), "providers:", providers)
	}
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		return 0
	} else if err != nil || flags.NArg() != 0 {
		return 2
	}
	if *scheduling != "" && *scheduling != "INTERRUPT" && *scheduling != "WHEN_IDLE" {
		fmt.Fprintln(os.Stderr, "--scheduling must be INTERRUPT or WHEN_IDLE")
		return 2
	}
	token := os.Getenv(livewire.TokenEnv)
	if token == "" {
		fmt.Fprintln(os.Stderr, "UIH_RELAY_TOKEN is required")
		return 2
	}
	config := Config{Token: token, Model: selectedModel(*model), Scheduling: *scheduling, ReasoningEffort: *effort}
	if err := config.configureProvider(auth, os.Getenv("UIH_MODEL_BASE"), os.Getenv("UIH_MODEL_KEY_FILE"), os.Getenv("UIH_MODEL_TOKEN_FILE")); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if *eventsPath != "" {
		file, err := os.OpenFile(*eventsPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // Operator-selected file.
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		defer func() { _ = file.Close() }()
		config.eventFile = file
	} else {
		home, err := os.UserHomeDir()
		if err != nil {
			fmt.Fprintln(os.Stderr, "cannot locate relay log directory")
			return 1
		}
		config.LogDir = filepath.Join(home, "relay-logs")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	server := &http.Server{
		Addr: *addr, ReadHeaderTimeout: 5 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx },
		Handler:     Handler(config),
	}
	finish := make(chan struct{})
	go func() {
		defer close(finish)
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	}()
	err := server.ListenAndServe()
	stop()
	<-finish
	if !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func (c *Config) configureProvider(auth, base, keyFile, tokenFile string) error {
	if auth != "" && auth != chatGPTAuth {
		return errors.New("UIH_MODEL_AUTH must be empty or chatgpt")
	}
	switch {
	case c.Model == terraModel:
		return c.configureTerra(base, keyFile, tokenFile, auth == chatGPTAuth)
	case isOpenAIRealtimeModel(c.Model):
		if auth == chatGPTAuth {
			return errors.New("OpenAI Realtime needs an API key; Sign in with ChatGPT supports Terra only")
		}
		return c.configureOpenAIRealtime(base, keyFile, tokenFile)
	default:
		if auth == chatGPTAuth {
			return errors.New("Gemini Live does not support Sign in with ChatGPT")
		}
		if err := c.configureGemini(); err != nil {
			return err
		}
		return c.configureModel(base, keyFile, tokenFile)
	}
}

type clientFeatures struct {
	browser, highlight, voice, save bool
}

func Handler(config Config) http.Handler {
	var active atomic.Bool
	expected := sha256.Sum256([]byte(config.Token))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET "+livewire.Path, func(w http.ResponseWriter, r *http.Request) {
		token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		actual := sha256.Sum256([]byte(token))
		if subtle.ConstantTimeCompare(expected[:], actual[:]) != 1 || !bearer || config.Token == "" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if !active.CompareAndSwap(false, true) {
			http.Error(w, "a live session is already active", http.StatusConflict)
			return
		}
		defer active.Store(false)
		mac, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = mac.CloseNow() }()
		livewire.SetLimit(mac)
		features := clientFeatures{
			browser:   r.Header.Get(livewire.BrowserHeader) == "1",
			highlight: r.Header.Get(livewire.HighlightHeader) == "1",
			voice:     r.Header.Get(livewire.VoiceHeader) == "1",
			save:      r.Header.Get(livewire.SaveHeader) == "1",
		}
		if err := session(r.Context(), mac, config, features); err != nil {
			_ = livewire.Write(r.Context(), mac, livewire.Message{Type: "error", Text: err.Error()})
		}
	})
	return mux
}

type eventLog struct {
	mu      sync.Mutex
	enc     *json.Encoder
	start   time.Time
	secrets *strings.Replacer
	chatGPT *chatGPTToken
}

func (l *eventLog) redact(s string) string {
	return l.chatGPT.redact(l.secrets.Replace(s))
}

func (l *eventLog) event(kind string, size int, calls []livewire.Call, results ...livewire.Result) {
	l.mu.Lock()
	defer l.mu.Unlock()
	fields := object{"event": l.redact(kind), "bytes": size, "elapsed_ms": time.Since(l.start).Milliseconds()}
	if len(calls) != 0 {
		tools := make([]object, 0, len(calls))
		for _, call := range calls {
			var args object
			_ = json.Unmarshal(call.Args, &args)
			// Log only declared scalar arguments. Never serialize arbitrary blobs or event bodies.
			filtered := object{}
			for _, key := range []string{"name", "x", "y", "text", "keys", "dx", "dy", "seconds", "summary", "path_or_url", "folder", "w", "h", "label"} {
				switch value := args[key].(type) {
				case string:
					filtered[key] = l.redact(value)
				case float64:
					filtered[key] = value
				}
			}
			tools = append(tools, object{"name": l.redact(call.Name), "args": filtered})
		}
		fields["tools"] = tools
	}
	var failures []object
	for _, result := range results {
		if !result.Response.OK {
			failure := object{
				"name": l.redact(result.Name), "ok": false,
				"error": l.redact(result.Response.Error),
			}
			if result.Response.Position != nil {
				position := result.Response.Position
				if position.Unit == "display_pixel" || position.Unit == "point" || position.Unit == "frame_pixel" {
					failure["position"] = position
				}
			}
			failures = append(failures, failure)
		}
	}
	if len(failures) != 0 {
		fields["failures"] = failures
	}
	if err := l.enc.Encode(fields); err != nil {
		log.Print("relay session log write failed")
	}
}

func session(ctx context.Context, mac *websocket.Conn, config Config, features clientFeatures) error {
	file := config.eventFile
	if file == nil {
		if err := os.MkdirAll(config.LogDir, 0o700); err != nil {
			return errors.New("cannot create relay log directory")
		}
		var err error
		file, err = os.CreateTemp(config.LogDir, time.Now().UTC().Format("20060102T150405")+"-*.jsonl")
		if err != nil {
			return errors.New("cannot create relay session log")
		}
		defer func() { _ = file.Close() }()
	}
	secrets := []string{config.Token, "[redacted]"}
	if config.modelKey != "" {
		secrets = append(secrets, config.modelKey, "[redacted]")
	}
	if config.modelToken != "" {
		secrets = append(secrets, url.QueryEscape(config.modelToken), "[redacted]", config.modelToken, "[redacted]")
	}
	events := &eventLog{enc: json.NewEncoder(file), start: time.Now(), secrets: strings.NewReplacer(secrets...), chatGPT: config.chatGPT}
	events.event("session_start", 0, nil)
	defer events.event("session_end", 0, nil)

	if config.Model == terraModel {
		return terraSession(ctx, mac, config, features, events)
	}
	if isOpenAIRealtimeModel(config.Model) {
		return openAIRealtimeSession(ctx, mac, config, features, events)
	}
	model, err := dialGemini(ctx, config, features)
	if err != nil {
		events.event("model_setup_failed", 0, nil)
		return err
	}
	defer func() { _ = model.CloseNow() }()
	if err := livewire.Write(ctx, mac, livewire.Message{Type: "ready"}); err != nil {
		return err
	}
	events.event("model_ready", 0, nil)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	fromMac := make(chan error, 1)
	go func() {
		fromMac <- macToModel(ctx, mac, model, config, events)
		cancel()
	}()
	err = modelToMac(ctx, model, mac, events, features.voice)
	cancel()
	if macErr := <-fromMac; macErr != nil {
		return macErr
	}
	return err
}

func macToModel(ctx context.Context, mac, model *websocket.Conn, config Config, events *eventLog) error {
	for {
		_, raw, err := mac.Read(ctx)
		if err != nil {
			return nil //nolint:nilerr // A disconnected client ends the session.
		}
		var msg livewire.Message
		if err := json.Unmarshal(raw, &msg); err != nil {
			return errors.New("invalid client message")
		}
		input, err := geminiInput(msg, config.Scheduling)
		if err != nil {
			return err
		}
		events.event(msg.Type, len(raw), nil, msg.Results...)
		if err := livewire.Write(ctx, model, input); err != nil {
			return err
		}
	}
}

func modelToMac(ctx context.Context, model, mac *websocket.Conn, events *eventLog, voice bool) error {
	for {
		var event geminiEvent
		if err := wsjson.Read(ctx, model, &event); err != nil {
			if ctx.Err() != nil {
				return nil //nolint:nilerr // The client or operator already ended the session.
			}
			events.event("model_disconnected", 0, nil)
			return livewire.Write(ctx, mac, livewire.Message{Type: "error", Text: "model disconnected"})
		}
		if event.Error != nil {
			events.event("model_error", 0, nil)
			return livewire.Write(ctx, mac, livewire.Message{Type: "error", Text: "model returned an error"})
		}
		if event.ServerContent.TurnComplete {
			events.event("model_turn_complete", 0, nil)
		}
		if event.ServerContent.Interrupted {
			events.event("model_interrupted", 0, nil)
			if voice {
				if err := livewire.Write(ctx, mac, livewire.Message{Type: "model_interrupted"}); err != nil {
					return err
				}
			}
		}
		if calls := event.ToolCall.FunctionCalls; len(calls) != 0 {
			size := 0
			for _, call := range calls {
				size += len(call.Args)
			}
			events.event("tool_calls", size, calls)
			if err := livewire.Write(ctx, mac, livewire.Message{Type: "tool_calls", Calls: calls}); err != nil {
				return err
			}
		}
		if ids := event.ToolCallCancellation.IDs; len(ids) != 0 {
			events.event("tool_cancel", 0, nil)
			if err := livewire.Write(ctx, mac, livewire.Message{Type: "tool_cancel", IDs: ids}); err != nil {
				return err
			}
		}
		for _, part := range event.ServerContent.ModelTurn.Parts {
			if strings.HasPrefix(part.InlineData.MimeType, "audio/pcm") {
				events.event("model_audio", len(part.InlineData.Data), nil)
				if err := livewire.Write(ctx, mac, livewire.Message{Type: "model_audio", Data: part.InlineData.Data}); err != nil {
					return err
				}
			}
		}
		if voice && event.ServerContent.TurnComplete {
			if err := livewire.Write(ctx, mac, livewire.Message{Type: "model_turn_complete"}); err != nil {
				return err
			}
		}
	}
}
