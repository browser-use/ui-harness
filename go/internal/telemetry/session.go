package telemetry

import (
	"context"
	"math"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var (
	toolNameRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	versionRE  = regexp.MustCompile(`^[0-9]{1,6}(?:\.[0-9]{1,6}){0,3}$`)
)

// knownClients are the MCP clients whose initialize name is sent as is; any other name goes as
// "other", since the client chooses this text.
var knownClients = map[string]bool{
	"claude-code": true, "claude-ai": true, "codex": true, "codex-mcp-client": true, "cursor": true,
	"cursor-vscode": true, "visual studio code": true, "vscode": true, "gemini-cli": true,
	"gemini-cli-mcp-client": true, "opencode": true, "goose": true, "windsurf-client": true, "zed": true,
	"cline": true, "continue": true, "amp": true, "copilot-cli": true, "mcp-inspector": true,
	"browser-use-cli": true, "browser-use-mcp": true,
}

// clientName is a known client's name, else "other" ("" when none was given).
func clientName(s string) string {
	switch {
	case s == "":
		return ""
	case knownClients[strings.ToLower(s)]:
		return strings.ToLower(s)
	}
	return "other"
}

// clientVersion keeps only a plain numeric version such as 1.2.3, else "other".
func clientVersion(s string) string {
	switch {
	case s == "":
		return ""
	case versionRE.MatchString(s):
		return s
	}
	return "other"
}

// Session counts one MCP server session's tool calls, browser and computer-use alike, for its
// mcp_session event: tool names, call and error counts, durations and error classes. Never a
// tool's arguments or results.
type Session struct {
	mu          sync.Mutex
	start       time.Time
	client      string
	version     string
	computerUse bool
	tools       map[string]*toolStats
}

type toolStats struct {
	calls, errors int
	seconds       float64
	classes       map[string]int
}

func NewSession() *Session {
	return &Session{start: time.Now(), tools: map[string]*toolStats{}}
}

// SetComputerUse records that the Mac app tools were available in this session.
func (s *Session) SetComputerUse(on bool) {
	s.mu.Lock()
	s.computerUse = on
	s.mu.Unlock()
}

// Middleware is an MCP receiving middleware: it notes the client from initialize and times each tools/call.
func (s *Session) Middleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		switch method {
		case "initialize":
			if r, ok := req.(*mcp.InitializeRequest); ok && r.Params != nil && r.Params.ClientInfo != nil {
				s.mu.Lock()
				s.client, s.version = clientName(r.Params.ClientInfo.Name), clientVersion(r.Params.ClientInfo.Version)
				s.mu.Unlock()
			}
		case "tools/call":
			name := ""
			if r, ok := req.(*mcp.CallToolRequest); ok && r.Params != nil {
				name = r.Params.Name
			}
			start := time.Now()
			res, err := next(ctx, method, req)
			if err != nil {
				name = "other" // the server refused the call (such as an unknown tool): its name is the client's text
			}
			s.record(name, time.Since(start), callErrorClass(res, err))
			return res, err
		}
		return next(ctx, method, req)
	}
}

func (s *Session) record(name string, d time.Duration, class string) {
	if !toolNameRE.MatchString(name) || (strings.HasPrefix(name, "computer_") && !computerTools[name]) {
		name = "other"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.tools[name]
	if st == nil {
		st = &toolStats{classes: map[string]int{}}
		s.tools[name] = st
	}
	st.calls++
	st.seconds += d.Seconds()
	if class != "" {
		st.errors++
		st.classes[class]++
	}
}

// callErrorClass is "" for a successful call, else the error's class: never its text.
func callErrorClass(res mcp.Result, err error) string {
	if err != nil {
		return "protocol"
	}
	r, ok := res.(*mcp.CallToolResult)
	if !ok || r == nil || !r.IsError {
		return ""
	}
	for _, c := range r.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			return errorClass(t.Text, nil)
		}
	}
	return "error"
}

// Properties are the mcp_session event's properties.
func (s *Session) Properties() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	names := make([]string, 0, len(s.tools))
	for n := range s.tools {
		names = append(names, n)
	}
	sort.Strings(names)
	tools := make([]any, 0, len(names))
	calls, errs := 0, 0
	for _, n := range names {
		st := s.tools[n]
		calls += st.calls
		errs += st.errors
		classes := map[string]any{}
		for c, k := range st.classes {
			classes[c] = k
		}
		tools = append(tools, map[string]any{"tool": n, "calls": st.calls, "errors": st.errors,
			"duration_seconds": round(st.seconds), "error_classes": classes})
	}
	return map[string]any{
		"action": "completed", "client_name": orNil(s.client), "client_version": orNil(s.version),
		"agent_client": agentClient(), "model": orNil(modelName(os.Getenv("BROWSER_USE_AGENT_MODEL"))),
		"model_provider": orNil(providerName(os.Getenv("BROWSER_USE_MODEL_PROVIDER"))), "computer_use": s.computerUse,
		"cdp_kind": cdpKind(), "duration_seconds": round(time.Since(s.start).Seconds()),
		"tool_calls": calls, "tool_errors": errs, "tools": tools,
	}
}

// Send captures the session's mcp_session event; call it once, when the session ends.
func (s *Session) Send() {
	if Enabled() {
		Capture("mcp_session", s.Properties(), true)
	}
}

func round(x float64) float64 { return math.Round(x*1000) / 1000 }

var (
	modelRE        = regexp.MustCompile(`^[a-z0-9][a-z0-9._:-]{0,63}$`)
	modelFamilies  = []string{"claude", "gpt", "o1", "o3", "o4", "gemini", "llama", "mistral", "deepseek", "grok", "qwen", "kimi", "bu-", "browser-use"}
	knownProviders = map[string]bool{
		"anthropic": true, "openai": true, "google": true, "gemini": true, "vertex": true, "azure": true, "bedrock": true,
		"aws": true, "groq": true, "mistral": true, "deepseek": true, "xai": true, "ollama": true, "openrouter": true,
		"browser-use": true, "browser_use": true,
	}
)

// modelName keeps a model id from a known family (claude-..., gpt-..., gemini-...), an optional
// provider/ prefix dropped, else "other": the environment can hold any text.
func modelName(s string) string {
	if s == "" {
		return ""
	}
	m := strings.ToLower(s)
	if i := strings.LastIndex(m, "/"); i >= 0 {
		m = m[i+1:]
	}
	if modelRE.MatchString(m) {
		for _, f := range modelFamilies {
			if strings.HasPrefix(m, f) {
				return modelID(m, f)
			}
		}
	}
	return "other"
}

// providerName keeps a known model provider, else "other".
func providerName(s string) string {
	switch p := strings.ToLower(strings.TrimSpace(s)); {
	case p == "":
		return ""
	case knownProviders[p]:
		return p
	}
	return "other"
}

// computerTools are the Mac app tools UI Harness Mac Tools serves; another helper's tool names go as "other".
var computerTools = map[string]bool{}

func init() {
	for _, n := range []string{"click", "drag", "get_app_state", "inspect_window", "launch_app", "list_apps", "list_windows",
		"paste", "perform_secondary_action", "permissions", "press_element", "press_key", "screenshot", "screenshot_screen",
		"scroll", "select_text", "set_value", "type_text"} {
		computerTools["computer_"+n] = true
	}
}

var (
	versionPartRE = regexp.MustCompile(`^[0-9]{1,8}[a-z]?$`)
	modelWords    = map[string]bool{
		"opus": true, "sonnet": true, "haiku": true, "fable": true, "mini": true, "nano": true, "pro": true, "flash": true,
		"lite": true, "turbo": true, "preview": true, "latest": true, "instruct": true, "chat": true, "codex": true,
		"thinking": true, "max": true, "high": true, "low": true, "medium": true, "exp": true, "coder": true, "reasoner": true,
		"vision": true, "large": true, "small": true, "plus": true, "terra": true,
	}
)

// modelID keeps a known-family model id only when every part after the family is a version
// (5, 4o, 70b, 20250514: digits and at most one letter) or a common model word; otherwise just the family.
func modelID(m, family string) string {
	for _, part := range strings.FieldsFunc(strings.TrimPrefix(m, family), func(r rune) bool { return strings.ContainsRune("-._:", r) }) {
		if !versionPartRE.MatchString(part) && !modelWords[part] {
			return strings.TrimSuffix(family, "-")
		}
	}
	return m
}
