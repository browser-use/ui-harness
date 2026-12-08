package mcpserver

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/browser-use/ui-harness/go/internal/admin"
	"github.com/browser-use/ui-harness/go/internal/ipc"
)

type batchInput struct {
	BatchID  string `json:"batch_id,omitempty" jsonschema:"Continue a prior report without repeating the operation."`
	Offset   int    `json:"offset,omitempty" jsonschema:"Index of the first row to return."`
	PageSize int    `json:"page_size,omitempty" jsonschema:"Rows per page. Default 25, maximum 100."`
}

type eventInput struct {
	batchInput
	Browser string `json:"browser,omitempty" jsonschema:"Existing named daemon. Omit for the default daemon."`
	Tab     string `json:"tab,omitempty" jsonschema:"Drain only this tab's session. Omit to drain all daemon events."`
}

type cleanupInput struct {
	batchInput
	OlderThan *float64 `json:"older_than,omitempty" jsonschema:"Age in minutes. Default 30."`
	DryRun    *bool    `json:"dry_run,omitempty" jsonschema:"Default true. Set false to stop every matching browser on the account."`
}

type batchPage struct {
	Value    []json.RawMessage `json:"value"`
	BatchID  string            `json:"batch_id,omitempty"`
	Offset   int               `json:"offset"`
	PageSize int               `json:"page_size"`
	Total    int               `json:"total"`
}

var batchOutputSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"value":     map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
		"offset":    map[string]any{"type": "integer"},
		"page_size": map[string]any{"type": "integer"},
		"total":     map[string]any{"type": "integer"},
		"batch_id":  map[string]any{"type": "string"},
	},
	"required": []string{"value", "offset", "page_size", "total"},
}

type batch struct {
	items []json.RawMessage
	at    time.Time
}

type batches map[string]batch

// page keeps reports from a destructive read or an account mutation available
// without running the operation again. Calls are serialized by callMu.
func (b batches) page(input batchInput, fetch func() (any, error)) (batchPage, error) {
	if input.PageSize == 0 {
		input.PageSize = 25
	}
	if input.Offset < 0 || input.PageSize < 1 || input.PageSize > 100 {
		return batchPage{}, errors.New("offset must be non-negative and page_size must be between 1 and 100")
	}
	now := time.Now()
	for id, saved := range b {
		if now.Sub(saved.at) > 5*time.Minute {
			delete(b, id)
		}
	}
	id := input.BatchID
	var items []json.RawMessage
	if id != "" {
		entry, exists := b[id]
		if !exists {
			return batchPage{}, errors.New("report is unavailable or expired")
		}
		items = entry.items
	} else {
		if input.Offset != 0 {
			return batchPage{}, errors.New("batch_id is required for additional pages")
		}
		rows, err := fetch()
		if err != nil {
			return batchPage{}, err
		}
		payload, err := json.Marshal(rows)
		if err != nil {
			return batchPage{}, err
		}
		if err := json.Unmarshal(payload, &items); err != nil {
			return batchPage{}, err
		}
		if len(items) > input.PageSize {
			if len(b) >= 16 {
				var oldestID string
				var oldest time.Time
				for key, entry := range b {
					if oldest.IsZero() || entry.at.Before(oldest) {
						oldestID, oldest = key, entry.at
					}
				}
				delete(b, oldestID)
			}
			id = rand.Text()
			b[id] = batch{items, time.Now()}
		}
	}
	start := min(input.Offset, len(items))
	end := start + min(input.PageSize, len(items)-start)
	return batchPage{append([]json.RawMessage{}, items[start:end]...), id, input.Offset, input.PageSize, len(items)}, nil
}

func registerBatchTools(s *mcp.Server) {
	events := batches{}
	eventDaemons := map[string]string{} // batch_id -> the daemon its events came from
	cleanup := batches{}
	mcp.AddTool(s, &mcp.Tool{
		Name: "browser_drain_events", OutputSchema: batchOutputSchema, Description: "Drain buffered CDP events. With tab, drain only that tab's session. Use batch_id to read additional pages from the same drain.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input eventInput) (*mcp.CallToolResult, batchPage, error) {
		callMu.Lock()
		defer callMu.Unlock()
		if err := ctx.Err(); err != nil {
			return nil, batchPage{}, err
		}
		// Every page, cached ones too, waits for a lease and needs a current account.
		if input.Browser == "" {
			if err := ensureDaemon(); err != nil {
				return nil, batchPage{}, err
			}
		}
		name := input.Browser
		if name == "" {
			name = ipc.Name()
		}
		if from, ok := eventDaemons[input.BatchID]; input.BatchID != "" && ok && from != name {
			return nil, batchPage{}, fmt.Errorf("batch_id %s holds events of browser %q; pass that browser", input.BatchID, from)
		}
		exit, err := enterScreen(ctx, name, false) // it consumes events, so not a re-check read
		if err != nil {
			return nil, batchPage{}, err
		}
		defer exit()
		page, err := events.page(input.batchInput, func() (any, error) {
			args, err := json.Marshal(map[string]string{"browser": input.Browser, "tab": input.Tab})
			if err != nil {
				return nil, err
			}
			return runSnippet(`const h = a.browser ? on(a.browser) : globalThis;
				h.drain_events(a.tab ? {tab:a.tab, tab_only:true} : {})`, args)
		})
		for id := range eventDaemons {
			if _, ok := events[id]; !ok {
				delete(eventDaemons, id)
			}
		}
		if page.BatchID != "" {
			eventDaemons[page.BatchID] = name
		}
		return nil, page, err
	})
	mcp.AddTool(s, &mcp.Tool{
		Name: "browser_cleanup_cloud_browsers", OutputSchema: batchOutputSchema, Description: "Preview or stop eligible Browser Use Cloud browsers across the account. Defaults to a dry run. Read additional report pages with batch_id.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input cleanupInput) (*mcp.CallToolResult, batchPage, error) {
		callMu.Lock()
		defer callMu.Unlock()
		if err := ctx.Err(); err != nil {
			return nil, batchPage{}, err
		}
		page, err := cleanup.page(input.batchInput, func() (any, error) {
			minutes := 30.0
			if input.OlderThan != nil {
				minutes = *input.OlderThan
			}
			if minutes < 0 || minutes >= float64(math.MaxInt64)/float64(time.Minute) {
				return nil, fmt.Errorf("older_than is outside the supported minute range: %g", minutes)
			}
			dryRun := input.DryRun == nil || *input.DryRun
			return admin.CleanupCloudBrowsers(ctx, time.Duration(minutes*float64(time.Minute)), dryRun)
		})
		return nil, page, err
	})
}
