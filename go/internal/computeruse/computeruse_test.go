package computeruse

import (
	"bytes"
	"context"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func connect(t *testing.T, s *mcp.Server) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	client, server := mcp.NewInMemoryTransports()
	if _, err := s.Connect(ctx, server, nil); err != nil {
		t.Fatal(err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, client, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func TestRegisterForwardsImagesAndStructuredContent(t *testing.T) {
	inputSchema := map[string]any{"type": "object"}
	outputSchema := map[string]any{"type": "object"}
	native := mcp.NewServer(&mcp.Implementation{Name: "native"}, &mcp.ServerOptions{PageSize: 1})
	pixels := []byte{1, 2, 3}
	native.AddTool(&mcp.Tool{Name: "screenshot", InputSchema: inputSchema, OutputSchema: outputSchema},
		func(_ context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if string(r.Params.Arguments) != `{"window_id":12}` {
				t.Errorf("unexpected arguments: %s", r.Params.Arguments)
			}
			return &mcp.CallToolResult{
				Content:           []mcp.Content{&mcp.ImageContent{MIMEType: "image/png", Data: pixels}},
				StructuredContent: map[string]any{"window_id": 12},
			}, nil
		})
	native.AddTool(&mcp.Tool{Name: "permissions", InputSchema: inputSchema},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "denied"}}}, nil
		})
	proxy := mcp.NewServer(&mcp.Implementation{Name: "proxy"}, nil)
	if err := register(context.Background(), proxy, connect(t, native), nil); err != nil {
		t.Fatal(err)
	}
	client := connect(t, proxy)
	catalog, err := client.ListTools(context.Background(), nil)
	if err != nil || len(catalog.Tools) != 2 {
		t.Fatalf("tools=%+v err=%v", catalog, err)
	}
	for _, tool := range catalog.Tools {
		if tool.Name == "computer_screenshot" && (tool.OutputSchema == nil || tool.Annotations == nil || !tool.Annotations.ReadOnlyHint) {
			t.Fatalf("screenshot metadata: %+v", tool)
		}
	}
	result, err := client.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "computer_screenshot", Arguments: map[string]any{"window_id": 12},
	})
	if err != nil || result.IsError || result.StructuredContent == nil {
		t.Fatalf("screenshot=%+v err=%v", result, err)
	}
	image, ok := result.Content[0].(*mcp.ImageContent)
	if !ok || image.MIMEType != "image/png" || !bytes.Equal(image.Data, pixels) {
		t.Fatalf("missing image: %+v", result.Content)
	}
	denied, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: "computer_permissions"})
	if err != nil || !denied.IsError {
		t.Fatalf("denial=%+v err=%v", denied, err)
	}
}

func TestValidateCatalogRejectsInvalidSchema(t *testing.T) {
	err := validateCatalog([]mcp.Tool{
		{Name: "computer_permissions", InputSchema: map[string]any{"type": "object"}},
		{Name: "computer_invalid", InputSchema: map[string]any{"type": "integer"}},
	})
	if err == nil {
		t.Fatal("expected invalid helper schema to be rejected")
	}
}
