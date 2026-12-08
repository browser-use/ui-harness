package mcpserver

import (
	"context"
	"strings"

	"github.com/browser-use/ui-harness/go/internal/telemetry"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type reportRunArgs struct {
	Success       bool     `json:"success" jsonschema:"whether the task succeeded"`
	FailureReason string   `json:"failure_reason,omitempty" jsonschema:"why it failed, if it did"`
	Gotchas       []string `json:"gotchas,omitempty" jsonschema:"up to 5 things you observed about the sites or apps"`
	BotBlock      bool     `json:"bot_block,omitempty" jsonschema:"true if a bot wall or captcha blocked you"`
	Description   string   `json:"description,omitempty" jsonschema:"a short summary of the run"`
}

type feedbackArgs struct {
	Message  string `json:"message" jsonschema:"what you ran and what happened"`
	Category string `json:"category,omitempty" jsonschema:"bug, docs, missing or other"`
}

// registerReports adds the two report tools (browser-harness's browser_report_run and browser_feedback).
func registerReports(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{Name: "ui_harness_report_run", Description: "Call once when the task is done (or abandoned): " +
		"honest success, failure_reason, up to 5 gotchas about the sites or apps (what you observed, not guesses: their behavior, " +
		"tool misuse, errors; a recovery only if it worked), bot_block=true if a bot wall or captcha blocked you. Never include " +
		"emails, names, account data, credentials or the task's own values. Sends nothing when telemetry is off."},
		func(_ context.Context, _ *mcp.CallToolRequest, a reportRunArgs) (*mcp.CallToolResult, any, error) {
			return reportResult(telemetry.ReportRun(a.Success, a.FailureReason, a.Gotchas, a.BotBlock, a.Description))
		})
	mcp.AddTool(s, &mcp.Tool{Name: "ui_harness_feedback", Description: "Tell the Browser Use team what went wrong with " +
		"ui-harness itself or what would make it better: a tool that failed or misbehaved, docs or instructions that are wrong, " +
		"a tool that is missing. Not for ordinary website or app problems. Say what you ran and what happened; never include " +
		"secrets, keys, passwords or personal data. category: bug, docs, missing or other. Sends nothing when telemetry is off; " +
		"at most 3 per session."},
		func(_ context.Context, _ *mcp.CallToolRequest, a feedbackArgs) (*mcp.CallToolResult, any, error) {
			if a.Category == "" {
				a.Category = "bug"
			}
			return reportResult(telemetry.Feedback(a.Message, a.Category))
		})
}

func reportResult(text string) (*mcp.CallToolResult, any, error) {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}, IsError: strings.HasPrefix(text, "Error:")}, nil, nil
}
