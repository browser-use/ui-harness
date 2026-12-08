// Package e2e drives the MCP server against a real Chrome. It runs only when
// BH_TEST_CDP_URL points at one (go/tools/test.sh starts a headless Chrome).
package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const page = `<!doctype html><title>Form</title><body><input id=name></body>`

type env struct {
	t   *testing.T
	bin string
	dir string
	url string
}

func setup(t *testing.T) *env {
	if os.Getenv("BH_TEST_CDP_URL") == "" {
		t.Skip("BH_TEST_CDP_URL not set")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "ui-harness")
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", bin, "../../cmd/ui-harness").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(page)) }))
	t.Cleanup(srv.Close)
	e := &env{t: t, bin: bin, dir: dir, url: srv.URL}
	t.Cleanup(func() { _, _ = e.command(context.Background(), "none", "--reload").CombinedOutput() })
	return e
}

func (e *env) command(ctx context.Context, agent string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, e.bin, args...)
	cmd.Env = append(os.Environ(), "BU_CDP_URL="+os.Getenv("BH_TEST_CDP_URL"), "BU_NAME=e2e", "BH_HOME="+e.dir,
		"BH_TELEMETRY=0", "BH_AGENT_ID="+agent, "BH_COMPUTER_USE_COMMAND=")
	return cmd
}

func (e *env) open(agent string) (*mcp.ClientSession, error) {
	client := mcp.NewClient(&mcp.Implementation{Name: "e2e"}, nil)
	return client.Connect(e.t.Context(), &mcp.CommandTransport{Command: e.command(e.t.Context(), agent, "mcp")}, nil)
}

type args map[string]any

func tool(ctx context.Context, s *mcp.ClientSession, name string, input args) (map[string]any, error) {
	res, err := s.CallTool(ctx, &mcp.CallToolParams{Name: "browser_" + name, Arguments: input})
	if err != nil {
		return nil, err
	}
	if res.IsError {
		if len(res.Content) > 0 {
			if message, ok := res.Content[0].(*mcp.TextContent); ok {
				return nil, fmt.Errorf("%s: %s", name, message.Text)
			}
		}
		return nil, fmt.Errorf("%s: %v", name, res.Content)
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (e *env) call(agent, name string, input args) (map[string]any, error) {
	s, err := e.open(agent)
	if err != nil {
		return nil, err
	}
	defer func() { _ = s.Close() }()
	return tool(e.t.Context(), s, name, input)
}

func parallel(t *testing.T, n int, fn func(i int) error) {
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Add(1)
		go func() { defer wg.Done(); errs[i] = fn(i) }()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("agent %d: %v", i, err)
		}
	}
}

func TestColdStartsShareOneDaemon(t *testing.T) {
	e := setup(t)
	tabs := make([]string, 10)
	parallel(t, len(tabs), func(i int) error {
		out, err := e.call("none", "current_tab", nil)
		tabs[i], _ = out["targetId"].(string)
		return err
	})
	for _, tab := range tabs {
		if tab == "" || tab != tabs[0] {
			t.Fatalf("agents saw different daemon tabs: %v", tabs)
		}
	}
}

func TestAgentsKeepTheirOwnCurrentTab(t *testing.T) {
	e := setup(t)
	parallel(t, 8, func(i int) error {
		agent := fmt.Sprintf("agent%d", i)
		if _, err := e.call(agent, "new_tab", args{"url": e.url + "/?a=" + agent}); err != nil {
			return err
		}
		defer func() { _, _ = e.call(agent, "close_tab", nil) }()
		if _, err := e.call(agent, "wait_for_element", args{"selector": "#name"}); err != nil {
			return err
		}
		for k := range 5 {
			text := fmt.Sprintf("%s-%d", agent, k)
			if _, err := e.call(agent, "fill", args{"selector": "#name", "text": text}); err != nil {
				return err
			}
			out, err := e.call(agent, "js", args{"expression": "location.search + '|' + document.querySelector('#name').value"})
			if want := "?a=" + agent + "|" + text; err != nil || out["value"] != want {
				return fmt.Errorf("call %d: got %v want %s (%v)", k, out, want, err)
			}
		}
		return nil
	})
}

func TestNamedTabsInParallel(t *testing.T) {
	e := setup(t)
	parallel(t, 8, func(i int) error {
		s, err := e.open("none")
		if err != nil {
			return err
		}
		defer func() { _ = s.Close() }()
		call := func(name string, input args) (map[string]any, error) { return tool(t.Context(), s, name, input) }
		name := fmt.Sprintf("t%d", i)
		if _, err := call("new_tab", args{"url": e.url + "/?t=" + name, "name": name}); err != nil {
			return err
		}
		defer func() { _, _ = call("close_tab", args{"target": name}) }()
		if _, err := call("wait_for_element", args{"selector": "#name", "tab": name}); err != nil {
			return err
		}
		for k := range 10 {
			text := fmt.Sprintf("%s-%d", name, k)
			if _, err := call("fill", args{"selector": "#name", "text": text, "tab": name}); err != nil {
				return err
			}
			out, err := call("js", args{"expression": "document.querySelector('#name').value", "tab": name})
			if err != nil || out["value"] != text {
				return fmt.Errorf("tab %s: got %v want %s (%v)", name, out, text, err)
			}
		}
		shot := filepath.Join(e.dir, name+".png")
		if _, err := call("screenshot", args{"path": shot, "tab": name}); err != nil {
			return err
		}
		image, err := os.ReadFile(shot)
		if err != nil || !bytes.HasPrefix(image, []byte("\x89PNG\r\n\x1a\n")) {
			return fmt.Errorf("invalid screenshot: %v", err)
		}
		return nil
	})
}

func TestAgentTabsStayPrivate(t *testing.T) {
	e := setup(t)
	shared, err := e.call("none", "current_tab", nil)
	if err != nil {
		t.Fatal(err)
	}
	alice, err := e.call("alice", "new_tab", args{"url": e.url + "/?alice"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.call("alice", "wait_for_element", args{"selector": "#name"}); err != nil {
		t.Fatal(err)
	}
	if out, err := e.call("none", "current_tab", nil); err != nil || out["targetId"] != shared["targetId"] {
		t.Fatalf("alice moved shared tab: %v -> %v (%v)", shared, out, err)
	}
	if out, err := e.call("alice", "current_tab", args{"browser": "e2e"}); err != nil || out["url"] != e.url+"/?alice" {
		t.Fatalf("named daemon ignored alice's tab: %v (%v)", out, err)
	}
	first, err := e.call("alice", "list_tabs", args{"page_size": 1})
	if err != nil {
		t.Fatal(err)
	}
	second, err := e.call("alice", "list_tabs", args{"page_size": 1, "offset": 1})
	if err != nil {
		t.Fatal(err)
	}
	a, b := first["value"].([]any), second["value"].([]any)
	if len(a) != 1 || len(b) != 1 || fmt.Sprint(a[0]) == fmt.Sprint(b[0]) || first["total"] != second["total"] {
		t.Fatalf("invalid tab pagination: %v %v", first, second)
	}
	if id, _ := a[0].(map[string]any)["browserContextId"].(string); id == "" {
		t.Fatalf("tab has no browserContextId: %v", a[0])
	}
	if _, err := e.call("alice", "cdp", args{"method": "Target.closeTarget", "params": args{"targetId": alice["targetId"]}}); err != nil {
		t.Fatal(err)
	}
	if out, err := e.call("alice", "page_info", nil); err != nil || !strings.HasPrefix(fmt.Sprint(out["url"]), "http") && out["url"] != "about:blank" {
		t.Fatalf("after closing tab: %v (%v)", out, err)
	}
}

func TestMissingNamedBrowserDoesNotStart(t *testing.T) {
	e := setup(t)
	_, err := e.call("none", "current_tab", args{"browser": "missing"})
	if err == nil || !strings.Contains(err.Error(), "required daemon") {
		t.Fatalf("missing named browser: %v", err)
	}
}

func TestIframeTargetStaysInSelectedTab(t *testing.T) {
	e := setup(t)
	iframe := "http://localhost" + strings.TrimPrefix(e.url, "http://127.0.0.1") + "/frame"
	for _, name := range []string{"frame-a", "frame-b"} {
		if _, err := e.call("none", "new_tab", args{"name": name, "url": e.url}); err != nil {
			t.Fatal(err)
		}
		script := fmt.Sprintf(`new Promise(resolve => {
			const frame = document.createElement("iframe");
			frame.onload = () => resolve(true);
			frame.src = %q;
			document.body.append(frame);
		})`, iframe)
		if _, err := e.call("none", "js", args{"tab": name, "expression": script}); err != nil {
			t.Fatal(err)
		}
	}
	first, err := e.call("none", "iframe_target", args{"tab": "frame-a", "url_substr": "/frame"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := e.call("none", "iframe_target", args{"tab": "frame-b", "url_substr": "/frame"})
	if err != nil {
		t.Fatal(err)
	}
	if first["target_id"] == nil || second["target_id"] == nil || first["target_id"] == second["target_id"] {
		t.Fatalf("expected distinct iframe targets: %v %v", first, second)
	}
}

func TestJavaScriptStdinIsRejected(t *testing.T) {
	e := setup(t)
	cmd := e.command(t.Context(), "none")
	cmd.Stdin = strings.NewReader(`print("legacy script executed")`)
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "ui-harness mcp") || strings.Contains(string(out), "legacy script executed") {
		t.Fatalf("stdin command: %q (%v)", out, err)
	}
}

func TestScriptBatchesBrowserActions(t *testing.T) {
	t.Setenv("BH_RECORD", "1")
	e := setup(t)
	out, err := e.call("script", "run_script", args{
		"args": args{"url": e.url},
		"code": `const tab = new_tab(args.url, {name:"batch"});
			if (!wait_for_element("#name", {tab})) throw new Error("no fixture input");
			for (const value of ["first", "final"]) fill_input("#name", value, {tab});
			js("document.querySelector('#name').value", {tab});`,
	})
	if err != nil || out["value"] != "final" {
		t.Fatalf("script workflow: %v (%v)", out, err)
	}
	called, err := e.call("script", "dispatch_key", args{"tab": "batch", "selector": "#name", "key": "Enter"})
	if err != nil || called["ok"] != true {
		t.Fatalf("synthetic key: %v (%v)", called, err)
	}
	if _, err := e.call("script", "drain_events", args{"tab": "batch"}); err != nil {
		t.Fatal(err)
	}
	start, err := e.call("script", "start_recording", args{"name": "script-e2e"})
	if err != nil || start["recording_dir"] == nil {
		t.Fatalf("start recording: %v (%v)", start, err)
	}
	current, err := e.call("script", "recording_dir", nil)
	if err != nil || current["recording_dir"] != start["recording_dir"] {
		t.Fatalf("recording lookup: %v (%v)", current, err)
	}
	if _, err := e.call("script", "stop_recording", nil); err != nil {
		t.Fatal(err)
	}
}
