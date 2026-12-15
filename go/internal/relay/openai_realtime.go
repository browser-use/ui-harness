package relay

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/browser-use/ui-harness/go/internal/livewire"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

const (
	openAIRealtimeBase = "wss://api.openai.com/v1"
	openAIRealtimeRate = 24000
	realtimeSilenceMS  = 500
	runComputerTask    = "run_computer_task"
)

func isOpenAIRealtimeModel(model string) bool {
	return strings.HasPrefix(model, "gpt-realtime")
}

func (c *Config) configureOpenAIRealtime(base, keyFile, tokenFile string) error {
	if tokenFile != "" {
		return errors.New("UIH_MODEL_TOKEN_FILE is only supported for Gemini Live")
	}
	if keyFile == "" {
		return errors.New("UIH_MODEL_KEY_FILE is required for OpenAI Realtime")
	}
	if base = strings.TrimRight(base, "/"); base != "" && base != openAIRealtimeBase {
		return errors.New("with OpenAI Realtime, UIH_MODEL_BASE must be " + openAIRealtimeBase)
	}
	key, err := livewire.ReadSecretFile(keyFile, "UIH_MODEL_KEY_FILE", "API key")
	if err != nil {
		return err
	}
	c.ModelBase, c.modelKey = openAIRealtimeBase, key
	c.terraRequestModel = os.Getenv("UIH_TERRA_MODEL")
	return nil
}

func dialOpenAIRealtime(ctx context.Context, config Config) (*websocket.Conn, error) {
	if config.modelKey == "" {
		return nil, errors.New("UIH_MODEL_KEY_FILE is required for OpenAI Realtime")
	}
	base := config.ModelBase
	if base == "" {
		base = openAIRealtimeBase
	}
	query := url.Values{"model": {config.Model}}
	conn, err := livewire.Dial(ctx, base+"/realtime?"+query.Encode(), http.Header{"Authorization": {"Bearer " + config.modelKey}})
	if err != nil {
		return nil, err
	}
	if err := setupOpenAIRealtime(ctx, conn); err != nil {
		_ = conn.CloseNow()
		return nil, err
	}
	return conn, nil
}

func setupOpenAIRealtime(ctx context.Context, conn *websocket.Conn) error {
	tool := object{
		"type": "function", "name": runComputerTask,
		"description": "Perform a task on the user's Mac and return the result.",
		"parameters": object{
			"type": "object",
			"properties": object{"task": object{
				"type": "string", "description": "The complete desktop task, including relevant context and the user's exact requirements.",
			}},
			"required": []string{"task"}, "additionalProperties": false,
		},
	}
	format := object{"type": "audio/pcm", "rate": openAIRealtimeRate}
	instructions := "Talk with the user in concise spoken replies. " +
		"For a request that requires seeing or using the Mac, delegate it to run_computer_task. " +
		"When the tool returns, tell the user what it reports."
	update := object{"type": "session.update", "session": object{
		"type": "realtime", "output_modalities": []string{"audio"},
		"instructions": instructions, "tools": []object{tool}, "tool_choice": "auto",
		"audio": object{
			"input": object{
				"format": format, "noise_reduction": object{"type": "near_field"},
				"transcription": object{"model": "gpt-4o-mini-transcribe"},
				"turn_detection": object{
					"type": "server_vad", "silence_duration_ms": realtimeSilenceMS,
					"create_response": true, "interrupt_response": true,
				},
			},
			"output": object{"format": format, "voice": "marin"},
		},
	}}
	if err := livewire.Write(ctx, conn, update); err != nil {
		return err
	}
	setupCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	for {
		var event openAIRealtimeEvent
		if err := wsjson.Read(setupCtx, conn, &event); err != nil {
			return errors.New("model setup acknowledgement failed")
		}
		switch event.Type {
		case "session.updated":
			return nil
		case "error":
			return errors.New("model setup rejected")
		}
	}
}

func realtimeItem(item object) object {
	return object{"type": "conversation.item.create", "item": item}
}

func openAIRealtimeInput(msg livewire.Message) (object, error) {
	switch msg.Type {
	case "audio":
		if len(msg.Data) == 0 {
			return nil, nil
		}
		if len(msg.Data)%2 != 0 {
			return nil, errors.New("invalid client PCM16 audio")
		}
		return object{"type": "input_audio_buffer.append", "audio": realtimePCM(msg.Data)}, nil
	case "text":
		return realtimeItem(object{
			"type": "message", "role": "user",
			"content": []object{{"type": "input_text", "text": msg.Text}},
		}), nil
	case "activity_end":
		// Scripted speech can end on a voiced sample. Supply enough silence
		// for server VAD to commit the utterance.
		const padding = openAIRealtimeRate * (realtimeSilenceMS + 20) / 1000 * 2
		return object{"type": "input_audio_buffer.append", "audio": make([]byte, padding)}, nil
	case "activity_start", "frame", "tool_results":
		return nil, nil
	default:
		return nil, errors.New("unexpected client message type")
	}
}

// realtimePCM interpolates the client's 16 kHz mono PCM16 to 24 kHz.
func realtimePCM(pcm []byte) []byte {
	samples := len(pcm) / 2
	out := make([]byte, (samples*3+1)/2*2)
	for i := range len(out) / 2 {
		sample, fraction := i*2/3, i*2%3
		left := int(int16(binary.LittleEndian.Uint16(pcm[sample*2:])))
		right := int(int16(binary.LittleEndian.Uint16(pcm[min(sample+1, samples-1)*2:])))
		binary.LittleEndian.PutUint16(out[i*2:], uint16(int16((left*(3-fraction)+right*fraction)/3)))
	}
	return out
}

type realtimeFunctionCall struct {
	Type      string
	CallID    string `json:"call_id"`
	Name      string
	Arguments string
}

type openAIRealtimeEvent struct {
	realtimeFunctionCall
	Delta    string
	Item     realtimeFunctionCall
	Response struct {
		Status string
		Output []realtimeFunctionCall
	}
	Error struct {
		Code, Message string
	}
}

type realtimeOutput struct {
	calls []realtimeFunctionCall
}

func (out *realtimeOutput) addCall(call realtimeFunctionCall) {
	if call.CallID == "" {
		return
	}
	i := slices.IndexFunc(out.calls, func(previous realtimeFunctionCall) bool { return previous.CallID == call.CallID })
	if i < 0 {
		out.calls = append(out.calls, call)
		return
	}
	if call.Name != "" {
		out.calls[i].Name = call.Name
	}
	if call.Arguments != "" {
		out.calls[i].Arguments = call.Arguments
	}
}

func (out *realtimeOutput) translate(event openAIRealtimeEvent) (livewire.Message, []realtimeFunctionCall, error) {
	var msg livewire.Message
	switch event.Type {
	case "response.output_audio.delta", "response.audio.delta":
		pcm, err := base64.StdEncoding.DecodeString(event.Delta)
		if err != nil {
			return msg, nil, errors.New("model returned invalid audio")
		}
		msg = livewire.Message{Type: "model_audio", Data: pcm}
	case "input_audio_buffer.speech_started":
		msg.Type = "model_interrupted"
	case "response.function_call_arguments.done":
		out.addCall(event.realtimeFunctionCall)
	case "conversation.item.done", "response.output_item.done":
		if event.Item.Type == "function_call" {
			out.addCall(event.Item)
		}
	case "response.done":
		msg.Type = "model_turn_complete"
		defer func() { out.calls = nil }()
		switch event.Response.Status {
		case "failed", "incomplete":
			return msg, nil, errors.New("model did not complete the turn")
		case "cancelled":
			return msg, nil, nil
		}
		for _, item := range event.Response.Output {
			if item.Type == "function_call" {
				out.addCall(item)
			}
		}
		return msg, out.calls, nil
	case "error":
		if !event.hasActiveResponse() {
			return msg, nil, errors.New("model returned an error")
		}
	}
	return msg, nil, nil
}

func (event openAIRealtimeEvent) hasActiveResponse() bool {
	return event.Error.Code == "conversation_already_has_active_response" ||
		strings.HasPrefix(event.Error.Message, "Conversation already has an active response in progress:")
}

type realtimeTerraRunner func(context.Context, *terraInput, <-chan livewire.Message) (string, error)

type realtimeTaskResult struct {
	frame   []byte
	mic     bool
	outputs []object
}

func runRealtimeTasks(ctx context.Context, run realtimeTerraRunner, messages <-chan livewire.Message, calls []realtimeFunctionCall, result realtimeTaskResult) realtimeTaskResult {
	for _, call := range calls {
		if ctx.Err() != nil {
			break
		}
		var args struct{ Task string }
		summary := "The computer task needs a non-empty task description."
		switch {
		case call.Name != runComputerTask:
			summary = "Unsupported function. Use run_computer_task for desktop requests."
		case json.Unmarshal([]byte(call.Arguments), &args) == nil && strings.TrimSpace(args.Task) != "":
			input := terraInput{frame: result.frame, frames: 1, speaking: result.mic, utterances: []string{strings.TrimSpace(args.Task)}}
			reply, err := run(ctx, &input, messages)
			result.frame, result.mic = input.frame, input.speaking
			switch {
			case err != nil:
				summary = "The computer task failed: " + err.Error()
			case strings.TrimSpace(reply) == "":
				summary = "The desktop session ended without reporting a result."
			default:
				summary = strings.TrimSpace(reply)
			}
		}
		result.outputs = append(result.outputs, realtimeItem(object{
			"type": "function_call_output", "call_id": call.CallID, "output": summary,
		}))
	}
	return result
}

func openAIRealtimeSession(ctx context.Context, mac *websocket.Conn, config Config, features clientFeatures, events *eventLog) error {
	model, err := dialOpenAIRealtime(ctx, config)
	if err != nil {
		events.event("model_setup_failed", 0, nil)
		return err
	}
	defer func() { _ = model.CloseNow() }()
	config.ModelBase = openAIBase
	api := newTerraAPI(config, features)
	api.instructions += " Report the outcome or blocker concisely."
	return bridgeOpenAIRealtime(ctx, mac, model, events, func(ctx context.Context, input *terraInput, messages <-chan livewire.Message) (string, error) {
		return api.drive(ctx, mac, events, messages, nil, input, true)
	})
}

func readRealtimeEvents(ctx context.Context, model *websocket.Conn, incoming chan<- openAIRealtimeEvent) {
	defer close(incoming)
	for {
		var event openAIRealtimeEvent
		if err := wsjson.Read(ctx, model, &event); err != nil {
			return
		}
		select {
		case incoming <- event:
		case <-ctx.Done():
			return
		}
	}
}

func bridgeOpenAIRealtime(ctx context.Context, mac, model *websocket.Conn, events *eventLog, run realtimeTerraRunner) (sessionErr error) {
	if err := livewire.Write(ctx, mac, livewire.Message{Type: "ready"}); err != nil {
		return err
	}
	events.event("model_ready", 0, nil)

	ctx, cancel := context.WithCancel(ctx)
	messages := make(chan livewire.Message)
	readErr := make(chan error, 1)
	incoming := make(chan openAIRealtimeEvent)
	var workers sync.WaitGroup
	workers.Go(func() { readErr <- readClientMessages(ctx, mac, messages, events) })
	workers.Go(func() { readRealtimeEvents(ctx, model, incoming) })
	defer func() {
		if sessionErr != nil && ctx.Err() == nil {
			_ = livewire.Write(ctx, mac, livewire.Message{Type: "error", Text: sessionErr.Error()})
			sessionErr = nil
		}
		cancel()
		workers.Wait()
	}()

	var output realtimeOutput
	var frame []byte
	var mic, discardMic, serverSpeech bool
	var active, createResponse bool
	var pending <-chan realtimeTaskResult
	var queued []realtimeFunctionCall
	fromMac := (<-chan livewire.Message)(messages)
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-readErr:
			return err
		case msg := <-fromMac:
			skipInput := discardMic && (msg.Type == "audio" || msg.Type == "activity_end")
			switch msg.Type {
			case "frame":
				if len(msg.Data) > 0 {
					frame = msg.Data
				}
				continue
			case "activity_start":
				mic, discardMic = true, false
			case "activity_end":
				mic, discardMic = false, false
			case "text":
				createResponse = true
			}
			if skipInput {
				break
			}
			input, err := openAIRealtimeInput(msg)
			if err != nil {
				return err
			}
			if input != nil {
				if err := livewire.Write(ctx, model, input); err != nil {
					return err
				}
			}
		case event, ok := <-incoming:
			if !ok {
				if ctx.Err() != nil {
					return nil
				}
				events.event("model_disconnected", 0, nil)
				return errors.New("model disconnected")
			}
			msg, calls, err := output.translate(event)
			if err != nil {
				events.event("model_error", 0, nil)
				return err
			}
			switch event.Type {
			case "input_audio_buffer.speech_started":
				serverSpeech = true
			case "response.created":
				active, serverSpeech = true, false
			case "response.done":
				active = false
			case "error":
				active, createResponse = true, true
			}
			if msg.Type != "" {
				events.event(msg.Type, len(msg.Data), nil)
				if err := livewire.Write(ctx, mac, msg); err != nil {
					return err
				}
			}
			queued = append(queued, calls...)
		case result := <-pending:
			pending, fromMac = nil, messages
			frame, mic, discardMic = result.frame, result.mic, result.mic
			for _, item := range result.outputs {
				if err := livewire.Write(ctx, model, item); err != nil {
					return err
				}
			}
			createResponse = true
		}
		if pending == nil && len(queued) > 0 {
			// The reader stays with the Mac connection. Terra consumes
			// its messages for the duration of the delegation.
			fromMac = nil
			results := make(chan realtimeTaskResult, 1)
			pending = results
			calls, initial := queued, realtimeTaskResult{frame: frame, mic: mic}
			queued = nil
			events.event("realtime_computer_task", 0, nil)
			workers.Go(func() { results <- runRealtimeTasks(ctx, run, messages, calls, initial) })
		}
		if createResponse && pending == nil && !active && !mic && !serverSpeech {
			active, createResponse = true, false
			if err := livewire.Write(ctx, model, object{"type": "response.create"}); err != nil {
				return err
			}
		}
	}
}
