package live

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"time"

	"github.com/browser-use/ui-harness/go/internal/livewire"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/image/draw"
)

type backend interface {
	Call(context.Context, string, any) (*mcp.CallToolResult, error)
}

type geometry struct {
	X                float64 `json:"x_points"`
	Y                float64 `json:"y_points"`
	Width            float64 `json:"width_points"`
	Height           float64 `json:"height_points"`
	pixelsX, pixelsY int
}

func capture(ctx context.Context, mac backend) ([]byte, geometry, error) {
	var screen geometry
	result, err := callMac(ctx, mac, "screenshot_screen", nil)
	if err != nil {
		return nil, screen, err
	}
	if err := structured(result, &screen); err != nil || screen.Width <= 0 || screen.Height <= 0 {
		return nil, screen, errors.New("screenshot_screen did not return display bounds in points; rebuild Mac Tools")
	}
	for _, content := range result.Content {
		if data, ok := content.(*mcp.ImageContent); ok {
			config, err := jpeg.DecodeConfig(bytes.NewReader(data.Data))
			if err != nil {
				return nil, screen, errors.New("invalid desktop JPEG")
			}
			screen.pixelsX, screen.pixelsY = config.Width, config.Height
			if config.Width <= 1280 {
				return data.Data, screen, nil
			}
			source, err := jpeg.Decode(bytes.NewReader(data.Data))
			if err != nil {
				return nil, screen, errors.New("invalid desktop JPEG")
			}
			screen.pixelsX = 1280
			screen.pixelsY = max(1, config.Height*1280/config.Width)
			scaled := image.NewRGBA(image.Rect(0, 0, screen.pixelsX, screen.pixelsY))
			draw.ApproxBiLinear.Scale(scaled, scaled.Bounds(), source, source.Bounds(), draw.Src, nil)
			var jpegData bytes.Buffer
			if err := jpeg.Encode(&jpegData, scaled, &jpeg.Options{Quality: 80}); err != nil {
				return nil, screen, err
			}
			return jpegData.Bytes(), screen, nil
		}
	}
	return nil, screen, errors.New("screenshot_screen returned no JPEG")
}

func callMac(ctx context.Context, mac backend, name string, args map[string]any) (*mcp.CallToolResult, error) {
	if args == nil {
		args = map[string]any{}
	}
	result, err := mac.Call(ctx, name, args)
	if err != nil {
		return nil, fmt.Errorf("%s failed", name)
	}
	if result.IsError {
		for _, content := range result.Content {
			if message, ok := content.(*mcp.TextContent); ok {
				return nil, errors.New(message.Text)
			}
		}
		return nil, fmt.Errorf("%s failed", name)
	}
	return result, nil
}

func structured(result *mcp.CallToolResult, dst any) error {
	raw, err := json.Marshal(result.StructuredContent)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, dst)
}

func target(ctx context.Context, mac backend, args map[string]any) (int32, error) {
	result, err := callMac(ctx, mac, "screen_target", args)
	if err != nil {
		return 0, err
	}
	var response struct{ PID int32 }
	if err := structured(result, &response); err != nil || response.PID <= 0 {
		return 0, errors.New("screen_target returned no PID")
	}
	return response.PID, nil
}

func execute(ctx context.Context, mac backend, screen geometry, browser []string, call livewire.Call) (livewire.Output, error) {
	var args struct {
		Name, Text, Keys, Summary, Label string
		PathOrURL                        string `json:"path_or_url"`
		X, Y, DX, DY, W, H               *int
		Seconds                          *float64
	}
	if err := json.Unmarshal(call.Args, &args); err != nil {
		return livewire.Output{}, errors.New("invalid tool arguments")
	}
	mapped := map[string]any{}
	var native string
	switch call.Name {
	case "open_app":
		native, mapped["app"] = "launch_app", args.Name
	case "open_in_browser":
		err := openInBrowser(ctx, browser, args.PathOrURL)
		return livewire.Output{OK: err == nil}, err
	case "type_text", "press_keys":
		pid, err := target(ctx, mac, nil)
		if err != nil {
			return livewire.Output{}, err
		}
		mapped["pid"] = pid
		if call.Name == "type_text" {
			native, mapped["text"] = "type_text", args.Text
		} else {
			native, mapped["key"] = "press_key", args.Keys
		}
	case "click", "scroll", "draw_highlight":
		if args.X == nil || args.Y == nil || *args.X < 0 || *args.Y < 0 ||
			*args.X >= screen.pixelsX || *args.Y >= screen.pixelsY {
			return livewire.Output{}, errors.New("coordinates must be within the latest frame")
		}
		mapped["x"] = screen.X + float64(*args.X)*screen.Width/float64(screen.pixelsX)
		mapped["y"] = screen.Y + float64(*args.Y)*screen.Height/float64(screen.pixelsY)
		if call.Name == "draw_highlight" {
			if args.W == nil || args.H == nil || *args.W <= 0 || *args.H <= 0 ||
				*args.W > screen.pixelsX-*args.X || *args.H > screen.pixelsY-*args.Y || len(args.Label) > 120 {
				return livewire.Output{}, errors.New("highlight must fit within the latest frame and its label must be at most 120 bytes")
			}
			mapped["w"] = float64(*args.W) * screen.Width / float64(screen.pixelsX)
			mapped["h"] = float64(*args.H) * screen.Height / float64(screen.pixelsY)
			mapped["label"] = args.Label
			native = "live_highlight"
			break
		}
		pid, err := target(ctx, mac, mapped)
		if err != nil {
			return livewire.Output{}, err
		}
		mapped["pid"] = pid
		native = call.Name
		if native == "scroll" {
			if args.DX == nil || args.DY == nil {
				return livewire.Output{}, errors.New("scroll requires dx and dy line deltas")
			}
			mapped["dx"], mapped["dy"] = *args.DX, *args.DY
		}
	case "wait":
		if args.Seconds == nil || *args.Seconds < 0 || *args.Seconds > 5 {
			return livewire.Output{}, errors.New("wait seconds must be between zero and five")
		}
		err := waitUntil(ctx, time.Now().Add(time.Duration(*args.Seconds*float64(time.Second))))
		return livewire.Output{OK: err == nil}, err
	case "done":
		if args.Summary == "" {
			return livewire.Output{}, errors.New("done requires a summary")
		}
		return livewire.Output{OK: true, Summary: args.Summary}, nil
	default:
		return livewire.Output{}, errors.New("unknown model tool")
	}
	_, err := callMac(ctx, mac, native, mapped)
	return livewire.Output{OK: err == nil}, err
}
