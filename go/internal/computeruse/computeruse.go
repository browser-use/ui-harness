// Package computeruse connects to the signed native macOS desktop helper.
package computeruse

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const CommandEnv = "BH_COMPUTER_USE_COMMAND"

type Backend struct {
	session *mcp.ClientSession
	stderr  *stderrTail
}

func Connect(ctx context.Context, executable string) (*Backend, error) {
	if runtime.GOOS != "darwin" {
		return nil, fmt.Errorf("%s requires a logged-in macOS session", CommandEnv)
	}
	name, args, err := command(executable)
	if err != nil {
		return nil, err
	}
	// The transport owns the child after discovery; its setup deadline must
	// not terminate a healthy backend. After SIGTERM the relay gets 5 s to boot
	// out its launchd job (2 s ExitTimeOut) before the transport kills it.
	cmd := exec.CommandContext(context.WithoutCancel(ctx), name, args...) //nolint:gosec // Explicitly configured by the MCP host.
	stderr := &stderrTail{}
	cmd.Stderr = io.MultiWriter(stderr, os.Stderr)
	client := mcp.NewClient(&mcp.Implementation{Name: "ui-harness"}, nil)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd, TerminateDuration: 5 * time.Second}, nil)
	if err != nil {
		return nil, fmt.Errorf("connect to macOS Computer Use: %w", stderr.withError(err))
	}
	return &Backend{session: session, stderr: stderr}, nil
}

const stderrLimit = 4096

type stderrTail struct {
	mu   sync.Mutex
	data []byte
}

func (s *stderrTail) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data = append(s.data, p[max(0, len(p)-stderrLimit):]...)
	s.data = s.data[max(0, len(s.data)-stderrLimit):]
	return len(p), nil
}

func (s *stderrTail) withError(err error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if detail := strings.TrimSpace(string(s.data)); detail != "" {
		return fmt.Errorf("%w; Mac Tools stderr: %s", err, detail)
	}
	return err
}

// command is how to start the helper: for the helper app, this binary's own relay
// (__mac-tools-stdio) into the GUI session; any other absolute path runs as given.
func command(configured string) (string, []string, error) {
	if !filepath.IsAbs(configured) {
		return "", nil, fmt.Errorf("%s must be an absolute path to UI Harness Mac Tools.app", CommandEnv)
	}
	if strings.HasSuffix(strings.TrimRight(configured, "/"), ".app") {
		self, err := os.Executable()
		if err != nil {
			return "", nil, err
		}
		return self, []string{"__mac-tools-stdio", configured}, nil
	}
	if filepath.Base(configured) == "mac-tools-stdio" {
		if _, err := os.Stat(configured); err != nil {
			return "", nil, fmt.Errorf("%s points at the removed mac-tools-stdio launcher; set it to the absolute path of UI Harness Mac Tools.app", CommandEnv)
		}
	}
	return configured, nil, nil
}

func (b *Backend) Close() error { return b.session.Close() }

func (b *Backend) Call(ctx context.Context, tool string, args any) (*mcp.CallToolResult, error) {
	result, err := b.session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil && b.stderr != nil {
		return nil, b.stderr.withError(err)
	}
	return result, err
}

func (b *Backend) HasTool(ctx context.Context, name string) (bool, error) {
	for tool, err := range b.session.Tools(ctx, nil) {
		if err != nil {
			return false, fmt.Errorf("discover macOS Computer Use tools: %w", err)
		}
		if tool.Name == name {
			return true, nil
		}
	}
	return false, nil
}

// Gate runs before each desktop tool call; an error refuses the call, and
// done runs when the call ends.
type Gate func(ctx context.Context, tool string, readOnly bool, args json.RawMessage) (done func(), err error)

// Register forwards the native helper's schemas and results over the existing
// server connection. Reuse its session so observations and element IDs agree.
func (b *Backend) Register(ctx context.Context, server *mcp.Server, gate Gate) error {
	return register(ctx, server, b.session, gate)
}

func register(ctx context.Context, server *mcp.Server, session *mcp.ClientSession, gate Gate) error {
	var catalog []mcp.Tool
	for native, err := range session.Tools(ctx, nil) {
		if err != nil {
			return fmt.Errorf("discover macOS Computer Use tools: %w", err)
		}
		if !strings.HasPrefix(native.Name, "live_") {
			catalog = append(catalog, *native)
		}
	}
	if len(catalog) == 0 {
		return fmt.Errorf("macOS Computer Use helper advertised no tools")
	}
	for i := range catalog {
		catalog[i].Name = "computer_" + catalog[i].Name
	}
	if err := validateCatalog(catalog); err != nil {
		return err
	}
	for _, tool := range catalog {
		name := tool.Name[len("computer_"):]
		readOnly := false
		switch name {
		case "list_apps", "list_windows", "inspect_window", "screenshot", "screenshot_screen", "screen_target":
			tool.Annotations = &mcp.ToolAnnotations{ReadOnlyHint: true}
			readOnly = true
		}
		server.AddTool(&tool, func(ctx context.Context, request *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if gate != nil {
				done, err := gate(ctx, tool.Name, readOnly, request.Params.Arguments)
				if err != nil {
					return helperToolError(err)
				}
				defer done()
			}
			result, err := session.CallTool(ctx, &mcp.CallToolParams{
				Name:      name,
				Arguments: request.Params.Arguments,
			})
			if err != nil {
				return helperToolError(err)
			}
			return result, nil
		})
	}
	return nil
}

func helperToolError(err error) (*mcp.CallToolResult, error) {
	return &mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{&mcp.TextContent{Text: "macOS Computer Use: " + err.Error()}},
	}, nil
}

// AddTool panics on invalid schemas or protocol hints. Validate the complete
// external catalog on a disposable server before registering any live tools.
func validateCatalog(catalog []mcp.Tool) (err error) {
	defer func() {
		if invalid := recover(); invalid != nil {
			err = fmt.Errorf("invalid macOS Computer Use catalog: %v", invalid)
		}
	}()
	probe := mcp.NewServer(&mcp.Implementation{Name: "computer-use-validation"}, nil)
	for i := range catalog {
		probe.AddTool(&catalog[i], nil)
	}
	return nil
}
