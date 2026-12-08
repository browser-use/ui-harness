package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// stubSend captures what would leave the machine instead of starting the detached sender.
func stubSend(t *testing.T) *[]map[string]any {
	t.Helper()
	t.Setenv("BH_CONFIG_DIR", t.TempDir())
	for _, k := range append(disableEnvs, "BROWSER_USE_OFFLINE", "BROWSER_USE_ZDR") {
		t.Setenv(k, "")
	}
	var sent []map[string]any
	old := postDetached
	postDetached = func(host string, payload map[string]any) {
		payload["host"] = host
		sent = append(sent, payload)
	}
	t.Cleanup(func() { postDetached = old })
	return &sent
}

func TestCaptureGuard(t *testing.T) {
	got := safeProperties(map[string]any{
		"page_title": "Inbox", "url": "https://x.test", "selector": "#a", "api_key": "k",
		"client_name": "claude-code", "note": "see https://bank.example/a?b=1", "token_hint": "x",
		"bu": "bu_" + strings.Repeat("a", 40), "details": map[string]any{"password": "hunter2", "ok": 1}, "typed": map[string]string{"password": "hunter3"}, "long": strings.Repeat("z", 300), "count": 3,
	})
	for _, k := range []string{"page_title", "url", "selector", "api_key", "token_hint"} {
		if _, ok := got[k]; ok {
			t.Errorf("%s was kept", k)
		}
	}
	if got["note"] != "[redacted]" || got["bu"] != "bu_***" || got["client_name"] != "claude-code" || got["count"] != 3 {
		t.Errorf("got %v", got)
	}
	if d := got["details"].(map[string]any); d["password"] != nil || d["ok"] != 1 {
		t.Errorf("nested: %v", d)
	}
	if d := got["typed"].(map[string]any); d["password"] != nil {
		t.Errorf("typed nested: %v", d)
	}
	if len(got["long"].(string)) != 120 {
		t.Errorf("long not cut: %d", len(got["long"].(string)))
	}
}

func TestScrub(t *testing.T) {
	t.Setenv("MY_API_TOKEN", "envsecretvalue123")
	cases := map[string]string{
		"mail me at jane.doe@example.com":                         "mail me at <email>",
		"open https://User:pw@Bank.Example:8443/acct/9?x=1#f now": "open <url> now",
		"Authorization: Bearer abc123":                            "Authorization: Bearer <credential>",
		`auth Bearer "abc123" sent`:                               "auth Bearer <credential> sent",
		"saved to /Users/jane/Desktop/a.png":                      "saved to /Users/<user>/Desktop/a.png",
		"Authorization: Bearer abcdefgh12345678":                  "Authorization: Bearer <credential>",
		"password=hunter22 then":                                  "password=<credential> then",
		"key sk-ant-abcdefgh1234 used":                            "key <credential> used",
		"call +1 415 555 0100 now":                                "call <number> now",
		"got eyJhbGciOiJIUzI1.eyJzdWIiOiIx.sig":                   "got eyJ***",
		"env envsecretvalue123 leaked":                            "env <credential> leaked",
		"id 3f2a9c1e7b4d4e2a9f00c1d2 here":                        "id <credential> here",
		"Error: boom; expression: document.cookie":                "Error: boom; expression: <code>",
	}
	for in, want := range cases {
		if got := Scrub(in, 300); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
	if got := Scrub(strings.Repeat("word ", 100), 20); len([]rune(got)) > 20 {
		t.Errorf("not cut: %q", got)
	}
}

func TestCDPKind(t *testing.T) {
	cases := map[string]any{"": nil, "ws://127.0.0.1:9222/devtools": "local", "localhost:9222": "local",
		"wss://connect.browser-use.com/x?token=1": "cloud", "ws://10.0.0.5:9222": "remote", "wss://my.host.example/cdp": "remote"}
	for v, want := range cases {
		t.Setenv("BU_CDP_WS", v)
		t.Setenv("BU_CDP_URL", "")
		if got := cdpKind(); got != want {
			t.Errorf("%q: got %v, want %v", v, got, want)
		}
	}
}

func TestOptOutEnvs(t *testing.T) {
	stubSend(t)
	for _, k := range []string{"BH_TELEMETRY", "BROWSER_HARNESS_TELEMETRY", "UI_HARNESS_TELEMETRY", "ANONYMIZED_TELEMETRY"} {
		t.Setenv(k, "0")
		if Enabled() || !strings.Contains(blocked(), k+"=0") {
			t.Errorf("%s=0 did not turn telemetry off", k)
		}
		t.Setenv(k, "")
	}
	t.Setenv("BROWSER_USE_OFFLINE", "1")
	if Enabled() {
		t.Error("BROWSER_USE_OFFLINE=1 left telemetry on")
	}
	t.Setenv("BROWSER_USE_OFFLINE", "")
	if !Enabled() || blocked() != "" {
		t.Error("telemetry off with no switch set")
	}
}

func TestSessionCountsToolsWithoutArguments(t *testing.T) {
	sent := stubSend(t)
	s := NewSession()
	h := s.Middleware(func(_ context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if r, ok := req.(*mcp.CallToolRequest); ok && r.Params.Name == "computer_type_text" {
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "TypeError: PRIVATE_VALUE"}}}, nil
		}
		return &mcp.CallToolResult{}, nil
	})
	ctx := context.Background()
	_, _ = h(ctx, "initialize", &mcp.InitializeRequest{Params: &mcp.InitializeParams{ClientInfo: &mcp.Implementation{Name: "codex", Version: "1.2"}}})
	call := func(name string) {
		_, _ = h(ctx, "tools/call", &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: name, Arguments: json.RawMessage(`{"text":"PRIVATE_VALUE","url":"https://bank.example"}`)}})
	}
	call("browser_click")
	call("computer_type_text")
	call("computer_type_text")
	call("Bad Name https://x")
	h = s.Middleware(func(context.Context, string, mcp.Request) (mcp.Result, error) { return nil, errors.New("unknown tool") })
	call("confidential_customer_name")
	s.SetComputerUse(true)
	s.Send()
	if len(*sent) != 1 {
		t.Fatalf("sent %d events", len(*sent))
	}
	raw, _ := json.Marshal((*sent)[0])
	for _, leak := range []string{"PRIVATE_VALUE", "bank.example", "Bad Name", "confidential"} {
		if strings.Contains(string(raw), leak) {
			t.Errorf("event holds %q: %s", leak, raw)
		}
	}
	for _, want := range []string{`"event":"mcp_session"`, `"client_name":"codex"`, `"tool_calls":5`, `"tool_errors":3`, `"computer_use":true`,
		`"tool":"computer_type_text"`, `"TypeError":2`, `"tool":"other"`, `"ui_harness_version"`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("event lacks %s: %s", want, raw)
		}
	}
}

func TestReportsGatedScrubbedAndCapped(t *testing.T) {
	sent := stubSend(t)
	reportsSent = map[string]int{}
	t.Setenv("BROWSER_USE_OFFLINE", "1")
	if got := Feedback("x", "bug"); got != offline || len(*sent) != 0 {
		t.Fatalf("offline: %q, %d sent", got, len(*sent))
	}
	t.Setenv("BROWSER_USE_OFFLINE", "")
	if got := Feedback("  ", "bug"); !strings.HasPrefix(got, "Error:") {
		t.Fatalf("empty message: %q", got)
	}
	for i := 0; i < 4; i++ {
		ReportRun(false, "login for jane@example.com failed", []string{"captcha on https://site.example/a?b=1"}, true, "")
	}
	if got := ReportRun(true, "", nil, false, ""); got != capped || len(*sent) != 3 {
		t.Fatalf("cap: %q, %d sent", got, len(*sent))
	}
	raw, _ := json.Marshal((*sent)[0])
	if strings.Contains(string(raw), "jane@") || strings.Contains(string(raw), "site.example") || !strings.Contains(string(raw), libraryKey) ||
		!strings.Contains(string(raw), `"event":"library_judgement"`) {
		t.Errorf("judgement: %s", raw)
	}
	t.Setenv("BROWSER_USE_ZDR", "1")
	Feedback("my secret page", "nonsense")
	raw, _ = json.Marshal((*sent)[len(*sent)-1])
	if strings.Contains(string(raw), "secret page") || !strings.Contains(string(raw), `"category":"other"`) || !strings.Contains(string(raw), `"texts_withheld":true`) {
		t.Errorf("feedback: %s", raw)
	}
}

func TestClientLabels(t *testing.T) {
	names := map[string]string{"claude-code": "claude-code", "Cursor": "cursor", "": "", "bank.example": "other", "Acme Bank": "other"}
	for in, want := range names {
		if got := clientName(in); got != want {
			t.Errorf("name %q: got %q, want %q", in, got, want)
		}
	}
	versions := map[string]string{"1.2.3": "1.2.3", "": "", "1.0-secret": "other", "abc": "other"}
	for in, want := range versions {
		if got := clientVersion(in); got != want {
			t.Errorf("version %q: got %q, want %q", in, got, want)
		}
	}
}

func TestScrubBareHosts(t *testing.T) {
	if got := Scrub("Login failed at bank.example/account today", 300); got != "Login failed at <host> today" {
		t.Errorf("got %q", got)
	}
}

func TestScrubAddressesAndQuotedBearer(t *testing.T) {
	cases := map[string]string{
		"password=correct&horse,battery;staple done":              "password=<credential> done",
		`password=abc,token="short secret" done`:                  "password=<credential> done",
		"password=x&user=jo done":                                 "password=<credential> done",
		"password=one,token=two&secretfragment done":              "password=<credential> done",
		"password=one,user=joe,token:two&secretfragment done":     "password=<credential> done",
		"password=&shortsecret done":                              "password=<credential> done",
		`password="Bearer \"first second\" tail" done`:            "password=<credential> done",
		`password=one,token="first \"second part\" tail" done`:    "password=<credential> done",
		`password=one,user=joe,"token"="two"&secretfragment done`: "password=<credential> done",
		"password=one&=secret&fragment done":                      "password=<credential> done",
		"see //private.example/account now":                       "see <url> now",
		"dev at 192.168.1.1:8080/admin today":                     "dev at <host> today",
		"back to /callback?code=shortvalue ok":                    "back to /callback ok",
		`auth Bearer "first second" sent`:                         "auth Bearer <credential> sent",
	}
	for in, want := range cases {
		if got := Scrub(in, 300); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

func TestModelFields(t *testing.T) {
	models := map[string]string{"claude-opus-5-5": "claude-opus-5-5", "anthropic/Claude-Sonnet-5-5": "claude-sonnet-5-5",
		"gpt-5.1": "gpt-5.1", "gpt-private.customer.example": "gpt", "gpt-4o-mini": "gpt-4o-mini", "gpt-1password": "gpt", "llama-3.1-70b": "llama-3.1-70b", "internal.example": "other", "sk-abcdefgh12345678": "other", "": ""}
	for in, want := range models {
		if got := modelName(in); got != want {
			t.Errorf("model %q: got %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"Anthropic": "anthropic", "corp-gateway": "other", "": ""} {
		if got := providerName(in); got != want {
			t.Errorf("provider %q: got %q, want %q", in, got, want)
		}
	}
}

func TestUnknownComputerToolIsOther(t *testing.T) {
	s := NewSession()
	s.record("computer_customer_app", 0, "")
	s.record("computer_click", 0, "")
	raw, _ := json.Marshal(s.Properties())
	if strings.Contains(string(raw), "customer") || !strings.Contains(string(raw), `"tool":"computer_click"`) {
		t.Errorf("got %s", raw)
	}
}
