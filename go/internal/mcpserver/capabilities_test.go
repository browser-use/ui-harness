package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/browser-use/ui-harness/go/internal/cloud"
	"github.com/browser-use/ui-harness/go/internal/jsrun"
)

func decodeResult[T any](t *testing.T, value any) T {
	t.Helper()
	var out T
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return out
}

func TestRunScriptWorkspaceHelpersAndHostIO(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BH_AGENT_WORKSPACE", dir)
	t.Setenv("UI_SCRIPT_TEST", "from-env")
	stub(t, errors.New("script should not start Chrome"), nil)
	if err := os.WriteFile(filepath.Join(dir, "agent_helpers.js"), []byte(`function format(value) { return value + ":" + env("UI_SCRIPT_TEST") }`), 0o600); err != nil {
		t.Fatal(err)
	}
	result := call(t, connect(t), "browser_run_script", map[string]any{
		"code": `const text = format(args.value); write_file(args.path, text); console.log("saved"); ({text:read_file(args.path)})`,
		"args": map[string]any{"path": filepath.Join(dir, "output.txt"), "value": "test"},
	})
	if result.IsError {
		t.Fatal(text(result))
	}
	out := decodeResult[scriptOutput](t, result.StructuredContent)
	if string(out.Value) != `{"text":"test:from-env"}` || out.Stdout != "saved\n" {
		t.Fatalf("unexpected script output: %+v", out)
	}
}

func TestRunScriptDescriptionCoversRuntimeBindings(t *testing.T) {
	t.Setenv("BH_AGENT_WORKSPACE", t.TempDir())
	cs := connect(t)
	var description string
	for tool, err := range cs.Tools(t.Context(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		if tool.Name == "browser_run_script" {
			description = tool.Description
			break
		}
	}
	if description == "" {
		t.Fatal("browser_run_script has no description")
	}
	result := call(t, cs, "browser_run_script", map[string]string{
		"code": `Object.keys(globalThis).concat(Object.keys(console).map(name => "console." + name))`,
	})
	if result.IsError {
		t.Fatal(text(result))
	}
	out := decodeResult[scriptOutput](t, result.StructuredContent)
	for _, name := range decodeResult[[]string](t, out.Value) {
		if !regexp.MustCompile(`(^|[^\w.])` + regexp.QuoteMeta(name) + `\b`).MatchString(description) {
			t.Errorf("browser_run_script description does not mention %s", name)
		}
	}
}

func TestRunScriptInterruptsLoop(t *testing.T) {
	t.Setenv("BH_AGENT_WORKSPACE", t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := jsrun.RunScript(ctx, `while (true) {}`, nil, os.Stderr, nil, nil); err == nil || !strings.Contains(err.Error(), "deadline exceeded") {
		t.Fatalf("expected interrupted script, got %v", err)
	}
}

func TestDaemonControlsRejectInvalidNames(t *testing.T) {
	cs := connect(t)
	for _, name := range []string{
		"browser_ensure_daemon", "browser_require_existing_daemon", "browser_daemon_alive",
		"browser_daemon_browser_ready", "browser_restart_daemon",
	} {
		if r := call(t, cs, name, map[string]string{"name": "../invalid"}); !r.IsError || !strings.Contains(text(r), "invalid BU_NAME") {
			t.Fatalf("%s: %+v", name, r)
		}
	}
}

func TestEventDrainPaginatesOneSnapshot(t *testing.T) {
	var drains int
	stub(t, nil, func(code string, args json.RawMessage) (string, error) {
		drains++
		if !strings.Contains(code, "tab_only:true") || !strings.Contains(string(args), `"tab":"test-tab"`) {
			t.Fatalf("missing tab scoping: %q %s", code, args)
		}
		return `[{"method":"one"},{"method":"two"}]`, nil
	})
	cs := connect(t)
	first := call(t, cs, "browser_drain_events", map[string]any{"page_size": 1, "tab": "test-tab"})
	if first.IsError {
		t.Fatal(text(first))
	}
	page := decodeResult[batchPage](t, first.StructuredContent)
	if page.BatchID == "" || page.Total != 2 || len(page.Value) != 1 || string(page.Value[0]) != `{"method":"one"}` {
		t.Fatalf("first page: %+v", page)
	}
	second := call(t, cs, "browser_drain_events", map[string]any{"batch_id": page.BatchID, "offset": 1, "page_size": 1})
	if second.IsError {
		t.Fatal(text(second))
	}
	page = decodeResult[batchPage](t, second.StructuredContent)
	if drains != 1 || page.Offset != 1 || len(page.Value) != 1 || string(page.Value[0]) != `{"method":"two"}` {
		t.Fatalf("second page: %+v, drains=%d", page, drains)
	}
}

func TestCloudManagementThroughMCP(t *testing.T) {
	var stops atomic.Int32
	old := time.Now().Add(-time.Hour).Format(time.RFC3339)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var reply any
		switch {
		case r.Method == "PATCH" && strings.HasPrefix(r.URL.Path, "/browsers/"):
			stops.Add(1)
			reply = map[string]any{}
		case r.URL.Path == "/browsers":
			reply = map[string]any{"totalItems": 2, "items": []map[string]string{{"id": "one", "startedAt": old}, {"id": "two", "startedAt": old}}}
		case r.URL.Path == "/profiles":
			reply = map[string]any{"totalItems": 2, "items": []map[string]string{{"id": "one"}, {"id": "two"}}}
		case strings.HasPrefix(r.URL.Path, "/profiles/"):
			reply = map[string]any{"id": strings.TrimPrefix(r.URL.Path, "/profiles/"), "cookieDomains": []string{"example.test"}}
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
		_ = json.NewEncoder(w).Encode(reply)
	}))
	t.Cleanup(srv.Close)
	api := cloud.API
	cloud.API = srv.URL
	t.Cleanup(func() { cloud.API = api })
	t.Setenv("BROWSER_USE_API_KEY", "fixture-key")

	cs := connect(t)
	profiles := call(t, cs, "browser_list_cloud_profiles", map[string]any{"offset": 1, "page_size": 1})
	if profiles.IsError {
		t.Fatal(text(profiles))
	}
	got := decodeResult[batchPage](t, profiles.StructuredContent)
	if got.Total != 2 || len(got.Value) != 1 || !strings.Contains(string(got.Value[0]), `"id":"two"`) {
		t.Fatalf("profile list: %+v", got)
	}
	preview := call(t, cs, "browser_cleanup_cloud_browsers", map[string]any{})
	if preview.IsError || stops.Load() != 0 || !strings.Contains(text(preview), "would_stop") {
		t.Fatalf("preview: %s, stops=%d", text(preview), stops.Load())
	}
	executed := call(t, cs, "browser_cleanup_cloud_browsers", map[string]any{"dry_run": false, "page_size": 1})
	if executed.IsError || stops.Load() != 2 {
		t.Fatalf("execute: %s, stops=%d", text(executed), stops.Load())
	}
	report := decodeResult[batchPage](t, executed.StructuredContent)
	page := call(t, cs, "browser_cleanup_cloud_browsers", map[string]any{"batch_id": report.BatchID, "offset": 1})
	if page.IsError || stops.Load() != 2 || !strings.Contains(text(page), "stopped") {
		t.Fatalf("report: %s, stops=%d", text(page), stops.Load())
	}
}

func TestLocalProfileListAndSyncThroughMCP(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("profile-use fixture uses a shell executable")
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("BROWSER_USE_API_KEY", "fixture-key")
	log := filepath.Join(dir, "sync-arguments")
	t.Setenv("PROFILE_USE_FIXTURE_LOG", log)
	program := `#!/bin/sh
case "$1" in
  list) printf '%s' '[{"DisplayName":"Other"},{"DisplayName":"Work"}]' ;;
  sync)
    printf '%s
' "$@" >"$PROFILE_USE_FIXTURE_LOG"
    printf '%s
' 'Profile created: 01234567-89ab-cdef-0123-456789abcdef'
    ;;
  *) exit 2 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "profile-use"), []byte(program), 0o700); err != nil {
		t.Fatal(err)
	}
	cs := connect(t)
	profiles := call(t, cs, "browser_list_local_profiles", map[string]any{"offset": 1, "page_size": 1})
	if profiles.IsError || !strings.Contains(text(profiles), "Work") || !strings.Contains(text(profiles), `"total":2`) {
		t.Fatalf("list: %s", text(profiles))
	}
	result := call(t, cs, "browser_sync_local_profile", map[string]any{
		"profile_name": "Work", "browser": "Chrome", "include_domains": []string{"example.test"}, "exclude_domains": []string{"private.example.test"},
	})
	if result.IsError || !strings.Contains(text(result), "01234567-89ab-cdef-0123-456789abcdef") {
		t.Fatalf("sync: %s", text(result))
	}
	arguments, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	for _, flag := range []string{"--profile\nWork", "--browser\nChrome", "--domain\nexample.test", "--exclude-domain\nprivate.example.test"} {
		if !strings.Contains(string(arguments), flag) {
			t.Fatalf("missing flag %q in %s", flag, arguments)
		}
	}
}
