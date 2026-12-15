package relay

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/browser-use/ui-harness/go/internal/livewire"
	"github.com/coder/websocket"
)

const (
	terraModel = "gpt-6.1-terra"
	terraBase  = "https://openai-voice.int.exe.xyz"
	openAIBase = "https://api.openai.com"
)

func (c *Config) configureTerra(base, keyFile, tokenFile string, chatGPT bool) error {
	c.terraRequestModel = os.Getenv("UIH_TERRA_MODEL")
	if tokenFile != "" {
		return errors.New("UIH_MODEL_TOKEN_FILE is only supported for Gemini Live")
	}
	if chatGPT && keyFile == "" {
		return errors.New("UIH_MODEL_KEY_FILE is required for Sign in with ChatGPT")
	}
	base = strings.TrimRight(base, "/")
	if keyFile != "" {
		if base != "" && base != openAIBase && base != openAIBase+"/v1" {
			return errors.New("with UIH_MODEL_KEY_FILE, UIH_MODEL_BASE must be " + openAIBase)
		}
		if chatGPT {
			token := &chatGPTToken{path: keyFile}
			if _, err := token.reload(); err != nil {
				return err
			}
			c.ModelBase, c.chatGPT = openAIBase, token
			return nil
		}
		key, err := livewire.ReadSecretFile(keyFile, "UIH_MODEL_KEY_FILE", "API key")
		if err != nil {
			return err
		}
		c.ModelBase, c.modelKey = openAIBase, key
		return nil
	}
	if base == "" {
		base = terraBase
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return errors.New("UIH_MODEL_BASE must be an HTTP(S) URL for Terra")
	}
	c.ModelBase = base
	return nil
}

type terraAPI struct {
	client       *http.Client
	endpoint     string
	key          string
	model        string
	instructions string
	effort       string
	tools        []object
	chatGPT      *chatGPTToken
	history      []any
}

const terraResponseLimit = 8 << 20

func newTerraAPI(config Config, features clientFeatures) terraAPI {
	base := strings.TrimRight(config.ModelBase, "/")
	if base == "" {
		base = terraBase
	}
	if !strings.HasSuffix(base, "/v1") {
		base += "/v1"
	}
	model := config.terraRequestModel
	if model == "" {
		model = terraModel
	}
	effort := config.ReasoningEffort
	if effort == "" {
		effort = "low"
	}
	// Override the per-step reasoning effort (e.g. "minimal") for low-latency
	// demos, but only for values the Responses API accepts: an unknown value
	// would be rejected with a 400 and abort the task, so ignore it and keep
	// the configured effort.
	if v := os.Getenv("UIH_TERRA_EFFORT"); terraEffortValid(v) {
		effort = v
	}
	features.voice = false
	tools := make([]object, 0)
	for _, d := range declarations("", features) {
		d.Parameters["additionalProperties"] = false
		tools = append(tools, object{
			"type": "function", "name": d.Name, "description": d.Description,
			"parameters": d.Parameters, "strict": true,
		})
	}
	return terraAPI{
		client: &http.Client{
			Timeout: 90 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		endpoint: base + "/responses", key: config.modelKey, model: model, chatGPT: config.chatGPT,
		instructions: desktopInstructions(features), effort: effort, tools: tools,
	}
}

// terraImageDetail returns the screenshot detail for Terra's input images.
// UIH_TERRA_IMAGE_DETAIL may set "low", "high" or "auto"; empty/invalid leaves
// the field off (the model's default). "low" cuts vision tokens per step.
func terraImageDetail() string {
	switch os.Getenv("UIH_TERRA_IMAGE_DETAIL") {
	case "low":
		return "low"
	case "high":
		return "high"
	case "auto":
		return "auto"
	default:
		return ""
	}
}

// terraEffortValid reports whether v is a reasoning effort the Responses API
// accepts, so an unknown UIH_TERRA_EFFORT value is ignored rather than passed
// through to a 400 that would abort the task.
func terraEffortValid(v string) bool {
	switch v {
	case "minimal", "low", "medium", "high":
		return true
	default:
		return false
	}
}

type terraReply struct {
	id    string
	calls []livewire.Call
	text  string
	err   error
}

func (api *terraAPI) start(ctx context.Context, previousID string, inputs []object, finishTurn bool) <-chan terraReply {
	result := make(chan terraReply, 1)
	go func() {
		reply, err := api.respond(ctx, previousID, inputs, finishTurn)
		reply.err = err
		result <- reply
	}()
	return result
}

func (api *terraAPI) respond(ctx context.Context, previousID string, inputs []object, finishTurn bool) (terraReply, error) {
	body := object{
		"model": api.model, "input": inputs, "instructions": api.instructions,
		"tools": api.tools, "parallel_tool_calls": false,
		"reasoning": object{"effort": api.effort}, "store": true,
	}
	var history []any
	key := api.key
	if api.chatGPT != nil {
		history = terraReplayInput(api.history, inputs)
		body["input"], body["store"], body["stream"] = history, false, true
		body["include"] = []string{"reasoning.encrypted_content"}
		key = api.chatGPT.current()
	} else if previousID != "" {
		body["previous_response_id"] = previousID
	}
	if finishTurn {
		body["tool_choice"] = "none"
	}
	data, err := json.Marshal(body)
	if err != nil {
		return terraReply{}, errors.New("cannot encode Responses request")
	}
	resp, err := api.post(ctx, data, key)
	if err != nil {
		return terraReply{}, err
	}
	if api.chatGPT != nil && resp.StatusCode == http.StatusUnauthorized {
		_ = resp.Body.Close()
		key, err = api.chatGPT.reload()
		if err != nil {
			return terraReply{}, fmt.Errorf("Responses API HTTP 401: Sign in with ChatGPT authentication failed: %w", err)
		}
		resp, err = api.post(ctx, data, key)
		if err != nil {
			return terraReply{}, err
		}
	}
	defer func() { _ = resp.Body.Close() }()
	reader := io.LimitReader(resp.Body, terraResponseLimit)
	if resp.StatusCode != http.StatusOK {
		if api.chatGPT != nil {
			return terraReply{}, terraChatGPTHTTPError(resp.StatusCode, reader)
		}
		return terraReply{}, fmt.Errorf("Responses API HTTP %d", resp.StatusCode)
	}
	var response terraResponse
	if api.chatGPT != nil {
		response, err = readTerraStream(reader)
		if err != nil {
			return terraReply{}, err
		}
	} else if err := json.NewDecoder(reader).Decode(&response); err != nil || response.ID == "" {
		return terraReply{}, errors.New("invalid Responses API response")
	}
	reply, err := response.reply()
	if err == nil && api.chatGPT != nil {
		for _, item := range response.Output {
			history = append(history, item)
		}
		api.history = history
	}
	return reply, err
}

func (api *terraAPI) post(ctx context.Context, data []byte, key string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, api.endpoint, bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("cannot create Responses request")
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := api.client.Do(req)
	if err != nil {
		return nil, errors.New("Responses request failed")
	}
	return resp, nil
}

type terraResponse struct {
	ID     string
	Status string
	Output []json.RawMessage
}

func (response terraResponse) reply() (terraReply, error) {
	items := make([]struct {
		Type      string
		CallID    string `json:"call_id"`
		Name      string
		Arguments string
		Content   []struct{ Type, Text, Refusal string }
	}, len(response.Output))
	for i, raw := range response.Output {
		if err := json.Unmarshal(raw, &items[i]); err != nil {
			return terraReply{}, errors.New("invalid Responses API response")
		}
	}
	if response.Status != "completed" {
		return terraReply{}, errors.New("Responses API did not complete the turn")
	}
	reply := terraReply{id: response.ID}
	var paragraphs []string
	for _, item := range items {
		switch item.Type {
		case "function_call":
			var args object
			if item.CallID == "" || item.Name == "" || json.Unmarshal([]byte(item.Arguments), &args) != nil || args == nil {
				return terraReply{}, errors.New("invalid Responses function call")
			}
			reply.calls = append(reply.calls, livewire.Call{ID: item.CallID, Name: item.Name, Args: json.RawMessage(item.Arguments)})
		case "message":
			for _, part := range item.Content {
				switch part.Type {
				case "output_text":
					paragraphs = append(paragraphs, part.Text)
				case "refusal":
					paragraphs = append(paragraphs, part.Refusal)
				}
			}
		}
	}
	reply.text = strings.Join(paragraphs, "\n")
	return reply, nil
}

type terraInput struct {
	frame       []byte
	frames      int
	actionFrame int
	waiting     map[string]string
	outputs     []object
	utterances  []string
	doneSummary string
	speaking    bool
}

func (in *terraInput) receive(msg livewire.Message) error {
	switch msg.Type {
	case "frame":
		if len(msg.Data) != 0 {
			in.frame = msg.Data
			in.frames++
		}
	case "text", "activity_end":
		if msg.Type == "activity_end" {
			in.speaking = false
			if msg.Text == "" {
				return errors.New("Terra requires text or a scripted speech transcript")
			}
		}
		if msg.Text != "" {
			if len(in.utterances) == 64 {
				return errors.New("too many queued utterances")
			}
			in.utterances = append(in.utterances, msg.Text)
		}
	case "activity_start":
		in.speaking = true
	case "audio":
		// The client sends the transcript at the end of scripted speech.
	case "tool_results":
		for _, result := range msg.Results {
			if name, ok := in.waiting[result.ID]; !ok || name != result.Name {
				continue
			}
			delete(in.waiting, result.ID)
			if result.Name == "done" && result.Response.OK {
				in.doneSummary = result.Response.Summary
			}
			output, err := json.Marshal(result.Response)
			if err != nil {
				return errors.New("cannot encode tool result")
			}
			in.outputs = append(in.outputs, object{"type": "function_call_output", "call_id": result.ID, "output": string(output)})
		}
	default:
		return errors.New("unexpected client message type")
	}
	return nil
}

func (in *terraInput) next() []object {
	if len(in.frame) == 0 || len(in.waiting) != 0 || in.frames == in.actionFrame {
		return nil
	}
	var input []object
	var content []object
	switch {
	case len(in.outputs) != 0:
		input, in.outputs = in.outputs, nil
	case len(in.utterances) != 0:
		content = append(content, object{"type": "input_text", "text": in.utterances[0]})
		in.utterances[0] = ""
		in.utterances = in.utterances[1:]
	default:
		return nil
	}
	image := object{"type": "input_image", "image_url": "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(in.frame)}
	if detail := terraImageDetail(); detail != "" {
		image["detail"] = detail // "low" cuts vision tokens per step for low-latency demos
	}
	content = append(content, image)
	return append(input, object{"role": "user", "content": content})
}

func terraSession(ctx context.Context, mac *websocket.Conn, config Config, features clientFeatures, events *eventLog) (sessionErr error) {
	if err := livewire.Write(ctx, mac, livewire.Message{Type: "ready"}); err != nil {
		return err
	}
	events.event("model_ready", 0, nil)
	ctx, cancel := context.WithCancel(ctx)
	messages := make(chan livewire.Message)
	readErr := make(chan error, 1)
	readerDone := make(chan struct{})
	defer func() {
		if sessionErr != nil && ctx.Err() == nil {
			_ = livewire.Write(ctx, mac, livewire.Message{Type: "error", Text: sessionErr.Error()})
			sessionErr = nil
		}
		cancel()
		<-readerDone
	}()
	go func() {
		defer close(readerDone)
		readErr <- readClientMessages(ctx, mac, messages, events)
	}()

	var input terraInput
	send := func(msg livewire.Message) error { return livewire.Write(ctx, mac, msg) }
	_, sessionErr = newTerraAPI(config, features).drive(ctx, events, messages, readErr, &input, false, send)
	return sessionErr
}

// drive runs the Responses tool loop. A delegated task returns its first final
// reply to the caller so that the voice session stays open. Each run owns its
// history and waits for each request before starting the next one.
func (api terraAPI) drive(ctx context.Context, events *eventLog, messages <-chan livewire.Message, readErr <-chan error, input *terraInput, singleTask bool, send func(livewire.Message) error) (string, error) {
	api.history = nil
	var previousID string
	var pending <-chan terraReply
	for {
		if pending == nil {
			if items := input.next(); len(items) != 0 {
				pending = api.start(ctx, previousID, items, input.doneSummary != "")
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case err := <-readErr:
			return "", err
		case msg := <-messages:
			if err := input.receive(msg); err != nil {
				return "", err
			}
		case reply := <-pending:
			pending = nil
			if reply.err != nil {
				events.event("model_error", 0, nil)
				return "", reply.err
			}
			previousID = reply.id
			if len(reply.calls) == 0 {
				if singleTask {
					if input.doneSummary != "" {
						return input.doneSummary, nil
					}
					return reply.text, nil
				}
				events.event("model_turn_complete", 0, nil)
				msg := livewire.Message{Type: "model_turn_complete", Text: reply.text}
				if len(input.utterances) == 0 && !input.speaking {
					msg.Summary = input.doneSummary
				}
				input.doneSummary = ""
				if err := send(msg); err != nil {
					return "", err
				}
				if msg.Summary != "" {
					return "", nil
				}
				continue
			}
			size := 0
			input.waiting = make(map[string]string, len(reply.calls))
			input.actionFrame = input.frames
			for _, call := range reply.calls {
				size += len(call.Args)
				input.waiting[call.ID] = call.Name
			}
			events.event("tool_calls", size, reply.calls)
			if err := send(livewire.Message{Type: "tool_calls", Calls: reply.calls, DeferDone: true}); err != nil {
				return "", err
			}
		}
	}
}

func readClientMessages(ctx context.Context, mac *websocket.Conn, messages chan<- livewire.Message, events *eventLog) error {
	for {
		_, raw, err := mac.Read(ctx)
		if err != nil {
			return nil //nolint:nilerr // A disconnected client ends the session.
		}
		var msg livewire.Message
		if err := json.Unmarshal(raw, &msg); err != nil {
			return errors.New("invalid client message")
		}
		events.event(msg.Type, len(raw), nil)
		select {
		case messages <- msg:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
