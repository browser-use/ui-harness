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
	"strconv"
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
	realtimeTaskLimit  = 120 * time.Second
	taskInterrupted    = "The desktop task was interrupted by the user."
)

// realtimeTaskDeadline is the per-task Terra deadline. UIH_REALTIME_TASK_LIMIT
// (whole seconds, positive) overrides the default for long demo tasks; the
// product default stays realtimeTaskLimit.
func realtimeTaskDeadline() time.Duration {
	if v := os.Getenv("UIH_REALTIME_TASK_LIMIT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return time.Duration(n) * time.Second
		}
	}
	return realtimeTaskLimit
}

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

func dialOpenAIRealtime(ctx context.Context, config Config, voice bool) (*websocket.Conn, error) {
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
	if err := setupOpenAIRealtime(ctx, conn, voice); err != nil {
		_ = conn.CloseNow()
		return nil, err
	}
	return conn, nil
}

func setupOpenAIRealtime(ctx context.Context, conn *websocket.Conn, voice bool) error {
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
	audio := object{"input": object{
		"format": format, "noise_reduction": object{"type": "near_field"},
		"transcription": object{"model": "gpt-4o-mini-transcribe"},
		"turn_detection": object{
			"type": "server_vad", "silence_duration_ms": realtimeSilenceMS,
			// The bridge starts the response after publishing any pending tool output.
			"create_response": false, "interrupt_response": true,
		},
	}}
	modality, instructions := "text", "Reply to the user concisely in text. "
	if voice {
		modality, instructions = "audio", "Talk with the user in concise spoken replies. "
		audio["output"] = object{"format": format, "voice": "marin"}
	}
	instructions += "For a request that requires seeing or using the Mac, first tell the user in one short sentence what you are about to do, then delegate it to run_computer_task. " +
		"When the tool returns, tell the user what it reports. " +
		"If the user interrupts a task, respond to their latest instruction."
	update := object{"type": "session.update", "session": object{
		"type": "realtime", "output_modalities": []string{modality},
		"instructions": instructions, "tools": []object{tool}, "tool_choice": "auto",
		"audio": audio,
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
		Output []struct {
			realtimeFunctionCall
			Content []struct{ Text, Transcript string }
		}
	}
	Error struct {
		Code, Message string
	}
}

type realtimeOutput struct {
	voice bool
	calls []realtimeFunctionCall
	text  strings.Builder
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
		if !out.voice {
			break
		}
		pcm, err := base64.StdEncoding.DecodeString(event.Delta)
		if err != nil {
			return msg, nil, errors.New("model returned invalid audio")
		}
		msg = livewire.Message{Type: "model_audio", Data: pcm}
	case "response.output_text.delta", "response.text.delta",
		"response.output_audio_transcript.delta", "response.audio_transcript.delta":
		if !out.voice {
			out.text.WriteString(event.Delta)
		}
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
		defer func() {
			out.calls = nil
			out.text.Reset()
		}()
		switch event.Response.Status {
		case "failed", "incomplete":
			return msg, nil, errors.New("model did not complete the turn")
		case "cancelled":
			return msg, nil, nil
		}
		for _, item := range event.Response.Output {
			switch item.Type {
			case "function_call":
				out.addCall(item.realtimeFunctionCall)
			case "message":
				if !out.voice {
					for _, part := range item.Content {
						msg.Text += part.Text + part.Transcript
					}
				}
			}
		}
		if msg.Text == "" {
			msg.Text = out.text.String()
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

type realtimeTerraRunner func(context.Context, *terraInput, <-chan livewire.Message, func(livewire.Message) error) (string, error)

type realtimeTask struct {
	ctx      context.Context
	cancel   context.CancelFunc
	messages chan livewire.Message
	actions  chan livewire.Message
	done     chan taskResult
	frame    []byte
	results  []livewire.Result
	waiting  map[string]string
}

// taskResult carries a finished desktop task's function output for the model
// plus a timeline-friendly outcome for the Mac (done, or error with a reason).
type taskResult struct {
	output  object
	summary string
	failed  bool
}

func (task realtimeTask) send(msg livewire.Message) error {
	select {
	case <-task.ctx.Done():
		return task.ctx.Err()
	case task.actions <- msg:
		return nil
	}
}

func realtimeFunctionOutput(callID, summary string) object {
	return realtimeItem(object{"type": "function_call_output", "call_id": callID, "output": summary})
}

func (task realtimeTask) run(run realtimeTerraRunner, call realtimeFunctionCall, frame []byte) taskResult {
	var args struct{ Task string }
	summary := "The computer task needs a non-empty task description."
	failed := true
	switch {
	case call.Name != runComputerTask:
		summary = "Unsupported function. Use run_computer_task for desktop requests."
	case json.Unmarshal([]byte(call.Arguments), &args) == nil && strings.TrimSpace(args.Task) != "":
		input := terraInput{frame: frame, frames: 1, utterances: []string{strings.TrimSpace(args.Task)}}
		reply, err := run(task.ctx, &input, task.messages, task.send)
		switch {
		case errors.Is(task.ctx.Err(), context.DeadlineExceeded):
			summary = "The desktop task did not complete in time."
		case errors.Is(task.ctx.Err(), context.Canceled):
			summary = taskInterrupted
		case err != nil:
			summary = "The computer task failed: " + err.Error()
		case strings.TrimSpace(reply) == "":
			summary = "The desktop session ended without reporting a result."
		default:
			summary = strings.TrimSpace(reply)
			failed = false
		}
	}
	return taskResult{output: realtimeFunctionOutput(call.CallID, summary), summary: summary, failed: failed}
}

func openAIRealtimeSession(ctx context.Context, mac *websocket.Conn, config Config, features clientFeatures, events *eventLog) error {
	model, err := dialOpenAIRealtime(ctx, config, features.voice)
	if err != nil {
		events.event("model_setup_failed", 0, nil)
		return err
	}
	defer func() { _ = model.CloseNow() }()
	config.ModelBase = openAIBase
	api := newTerraAPI(config, features)
	api.instructions += " Report the outcome or blocker concisely."
	return bridgeOpenAIRealtime(ctx, mac, model, events, features.voice, realtimeTaskDeadline(), func(ctx context.Context, input *terraInput, messages <-chan livewire.Message, send func(livewire.Message) error) (string, error) {
		return api.drive(ctx, events, messages, nil, input, true, send)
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

func bridgeOpenAIRealtime(ctx context.Context, mac, model *websocket.Conn, events *eventLog, voice bool, taskLimit time.Duration, run realtimeTerraRunner) (sessionErr error) {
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

	output := realtimeOutput{voice: voice}
	var frame []byte
	var mic, serverSpeech bool
	var active, createResponse bool
	var task realtimeTask
	var queued []realtimeFunctionCall
	var skipQueued, superseded bool
	interrupt := func() {
		if task.cancel != nil {
			task.cancel()
		}
		if active {
			// Function calls from the in-flight response are now obsolete:
			// they must still be answered, but must not start a desktop task.
			superseded = true
		}
		if len(queued) > 0 {
			skipQueued = true
		}
	}
	for {
		// Coalesce frames while Terra is busy and accept results only for
		// its dispatched calls. Speech and text always go through Realtime.
		var toTerra chan<- livewire.Message
		var desktop livewire.Message
		switch {
		case len(task.frame) != 0:
			toTerra, desktop = task.messages, livewire.Message{Type: "frame", Data: task.frame}
		case len(task.results) != 0:
			toTerra, desktop = task.messages, livewire.Message{Type: "tool_results", Results: task.results}
		}
		select {
		case <-ctx.Done():
			return nil
		case err := <-readErr:
			return err
		case toTerra <- desktop:
			if desktop.Type == "frame" {
				task.frame = nil
			} else {
				task.results = nil
			}
		case msg := <-task.actions:
			if task.ctx.Err() == nil {
				task.frame = nil // A frame already received here predates the action.
				task.waiting = make(map[string]string, len(msg.Calls))
				for _, call := range msg.Calls {
					task.waiting[call.ID] = call.Name
				}
				if err := livewire.Write(ctx, mac, msg); err != nil {
					return err
				}
			}
		case msg := <-messages:
			switch msg.Type {
			case "frame":
				if len(msg.Data) > 0 {
					frame = msg.Data
					if task.done != nil {
						task.frame = frame
					}
				}
				continue
			case "tool_results":
				for _, result := range msg.Results {
					if name, ok := task.waiting[result.ID]; ok && name == result.Name {
						delete(task.waiting, result.ID)
						task.results = append(task.results, result)
					}
				}
				continue
			case "activity_start":
				mic = true
				interrupt()
			case "activity_end":
				mic = false
			case "text":
				interrupt()
				createResponse = true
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
				interrupt()
			case "input_audio_buffer.committed":
				serverSpeech, createResponse = false, true
			case "response.created":
				active = true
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
			if superseded {
				// The user interrupted the response that produced these calls.
				// Answer them so the conversation stays consistent, but do not
				// queue them: the obsolete task must never start.
				for _, call := range calls {
					if err := livewire.Write(ctx, model, realtimeFunctionOutput(call.CallID, taskInterrupted)); err != nil {
						return err
					}
				}
			} else {
				queued = append(queued, calls...)
			}
			if event.Type == "response.done" {
				superseded = false
			}
		case result := <-task.done:
			// Speak the task outcome unless the user interrupted (cancelled)
			// the task, in which case their own turn drives the reply once the
			// text arrives or Realtime commits the audio. A speech turn that
			// starts but never commits can still defer or strand this reply;
			// that pre-existing VAD edge case is verified on a real Mac.
			createResponse = createResponse || !errors.Is(task.ctx.Err(), context.Canceled)
			task.cancel()
			if len(task.waiting) > 0 {
				ids := make([]string, 0, len(task.waiting))
				for id := range task.waiting {
					ids = append(ids, id)
				}
				events.event("tool_cancel", 0, nil)
				if err := livewire.Write(ctx, mac, livewire.Message{Type: "tool_cancel", IDs: ids}); err != nil {
					return err
				}
			}
			task = realtimeTask{}
			// Report the task end to the Mac timeline so the app's activity
			// indicator resolves now, before the spoken summary. Summary set =
			// done; Text set = error (reason).
			report := livewire.Message{Type: "task_report"}
			if result.failed {
				report.Text = result.summary
			} else {
				report.Summary = result.summary
			}
			if err := livewire.Write(ctx, mac, report); err != nil {
				return err
			}
			if err := livewire.Write(ctx, model, result.output); err != nil {
				return err
			}
		}
		for task.done == nil && len(queued) > 0 {
			call := queued[0]
			queued = queued[1:]
			if skipQueued || mic || serverSpeech {
				skipQueued = skipQueued && len(queued) > 0
				if err := livewire.Write(ctx, model, realtimeFunctionOutput(call.CallID, taskInterrupted)); err != nil {
					return err
				}
				continue
			}
			taskCtx, stopTask := context.WithTimeout(ctx, taskLimit)
			task = realtimeTask{
				ctx: taskCtx, cancel: stopTask, messages: make(chan livewire.Message),
				actions: make(chan livewire.Message), done: make(chan taskResult, 1),
			}
			starting, initial := task, frame
			events.event("realtime_computer_task", 0, nil)
			workers.Go(func() { starting.done <- starting.run(run, call, initial) })
		}
		if createResponse && task.done == nil && !active && !mic && !serverSpeech {
			active, createResponse = true, false
			if err := livewire.Write(ctx, model, object{"type": "response.create"}); err != nil {
				return err
			}
		}
	}
}
