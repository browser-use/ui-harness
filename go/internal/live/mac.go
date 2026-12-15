package live

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"os/exec"
	"time"

	"github.com/browser-use/ui-harness/go/internal/livewire"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/image/draw"
)

type backend interface {
	Call(context.Context, string, any) (*mcp.CallToolResult, error)
	HasTool(context.Context, string) (bool, error)
}

type desktop struct {
	backend
	screenTarget bool
	liveControls bool
	privacy      windowPrivacy // Used by startup and then by the frame capture worker.
	legacyBounds geometry      // Read and populated by the frame capture worker.
	runJXA       func(context.Context, string) ([]byte, error)
}

func newDesktop(ctx context.Context, mac backend, runJXA func(context.Context, string) ([]byte, error)) (*desktop, error) {
	screenTarget, err := mac.HasTool(ctx, "screen_target")
	if err != nil {
		return nil, err
	}
	desktop := &desktop{backend: mac, screenTarget: screenTarget, runJXA: runJXA}
	for _, tool := range []string{"live_start", "live_poll", "live_act", "live_finish", "live_play", "live_highlight"} {
		ok, err := mac.HasTool(ctx, tool)
		if err != nil {
			return nil, err
		}
		if !ok {
			return desktop, nil
		}
	}
	desktop.liveControls = true
	return desktop, nil
}

func osascript(ctx context.Context, script string) ([]byte, error) {
	return exec.CommandContext(ctx, "/usr/bin/osascript", "-l", "JavaScript", "-e", script).Output() //nolint:gosec // Fixed AppKit queries.
}

// NSScreen lists the display with the menu bar first. Its mainScreen can move
// with keyboard focus, while the helper captures CGMainDisplayID at (0, 0).
const displaySize = `ObjC.import('AppKit');
const size = $.NSScreen.screens.objectAtIndex(0).frame.size;
JSON.stringify({width_points: size.width, height_points: size.height});`

const frontmostPID = `ObjC.import('AppKit');
$.NSWorkspace.sharedWorkspace.frontmostApplication.processIdentifier;`

type geometry struct {
	X                float64 `json:"x_points"`
	Y                float64 `json:"y_points"`
	Width            float64 `json:"width_points"`
	Height           float64 `json:"height_points"`
	pixelsX, pixelsY int
}

func (mac *desktop) capture(ctx context.Context) ([]byte, geometry, error) {
	var screen geometry
	before, err := mac.windowMasks(ctx, false)
	if err != nil {
		return nil, screen, err
	}
	result, err := callMac(ctx, mac, "screenshot_screen", nil)
	if err != nil {
		return nil, screen, err
	}
	// Refresh even when the pre-capture sample came from the cache. Use both
	// samples to cover banners arriving or disappearing around the capture.
	after, err := mac.windowMasks(ctx, true)
	if err != nil {
		return nil, screen, err
	}
	if err := structured(result, &screen); err != nil {
		return nil, screen, errors.New("invalid screenshot_screen metadata")
	}
	if screen.Width == 0 && screen.Height == 0 {
		if mac.legacyBounds.Width == 0 || len(before) != 0 || len(after) != 0 {
			var bounds geometry
			data, err := mac.runJXA(ctx, displaySize)
			if err != nil || json.Unmarshal(data, &bounds) != nil || bounds.Width <= 0 || bounds.Height <= 0 {
				return nil, screen, errors.New("could not read the main display size in points from AppKit")
			}
			mac.legacyBounds = bounds
		}
		screen = mac.legacyBounds
	}
	if screen.Width <= 0 || screen.Height <= 0 {
		return nil, screen, errors.New("invalid display bounds in screenshot_screen")
	}
	for _, content := range result.Content {
		if data, ok := content.(*mcp.ImageContent); ok {
			config, err := jpeg.DecodeConfig(bytes.NewReader(data.Data))
			if err != nil {
				return nil, screen, errors.New("invalid desktop JPEG")
			}
			screen.pixelsX, screen.pixelsY = config.Width, config.Height
			if config.Width <= 1280 && len(before) == 0 && len(after) == 0 {
				return data.Data, screen, nil
			}
			source, err := jpeg.Decode(bytes.NewReader(data.Data))
			if err != nil {
				return nil, screen, errors.New("invalid desktop JPEG")
			}
			if len(before) != 0 || len(after) != 0 {
				masked := image.NewRGBA(source.Bounds())
				draw.Draw(masked, masked.Bounds(), source, source.Bounds().Min, draw.Src)
				for _, windows := range [][]geometry{before, after} {
					for _, window := range windows {
						rect := maskRect(window, screen, masked.Bounds())
						draw.Draw(masked, rect, image.NewUniform(color.Black), image.Point{}, draw.Src)
					}
				}
				source = masked
			}
			if config.Width > 1280 {
				screen.pixelsX = 1280
				screen.pixelsY = max(1, config.Height*1280/config.Width)
				scaled := image.NewRGBA(image.Rect(0, 0, screen.pixelsX, screen.pixelsY))
				draw.ApproxBiLinear.Scale(scaled, scaled.Bounds(), source, source.Bounds(), draw.Src, nil)
				source = scaled
			}
			var jpegData bytes.Buffer
			if err := jpeg.Encode(&jpegData, source, &jpeg.Options{Quality: 80}); err != nil {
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

type point struct{ x, y float64 }

func (mac *desktop) target(ctx context.Context, at *point) (int32, error) {
	if !mac.screenTarget {
		if at != nil {
			pid, err := mac.windowAt(ctx, at.x, at.y)
			if err != nil || pid != 0 {
				return pid, err
			}
		}
		var pid int32
		data, err := mac.runJXA(ctx, frontmostPID)
		if err != nil || json.Unmarshal(data, &pid) != nil || pid <= 0 {
			return 0, errors.New("could not read the frontmost application PID from AppKit")
		}
		return pid, nil
	}
	var args map[string]any
	if at != nil {
		args = map[string]any{"x": at.x, "y": at.y}
	}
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

func (mac *desktop) windowAt(ctx context.Context, x, y float64) (int32, error) {
	const pageSize = 100
	for offset := 0; ; offset += pageSize {
		result, err := callMac(ctx, mac, "list_windows", map[string]any{
			"offset": offset, "page_size": pageSize, "include_auxiliary": true,
		})
		if err != nil {
			return 0, err
		}
		var page struct {
			Windows []struct {
				PID    int32
				Bounds struct{ X, Y, Width, Height float64 }
			}
			Total int
		}
		if result.StructuredContent == nil || structured(result, &page) != nil {
			return 0, errors.New("invalid list_windows response")
		}
		for _, window := range page.Windows {
			b := window.Bounds
			if window.PID > 0 && x >= b.X && y >= b.Y && x < b.X+b.Width && y < b.Y+b.Height {
				return window.PID, nil
			}
		}
		if offset+pageSize >= page.Total || len(page.Windows) == 0 {
			return 0, nil
		}
	}
}

func (mac *desktop) execute(ctx context.Context, screen geometry, browser []string, call livewire.Call) (livewire.Output, error) {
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
		pid, err := mac.target(ctx, nil)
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
		x := screen.X + float64(*args.X)*screen.Width/float64(screen.pixelsX)
		y := screen.Y + float64(*args.Y)*screen.Height/float64(screen.pixelsY)
		if call.Name == "draw_highlight" {
			if !mac.liveControls {
				return livewire.Output{}, errors.New("highlight requires updated Mac Tools")
			}
			if args.W == nil || args.H == nil || *args.W <= 0 || *args.H <= 0 ||
				*args.W > screen.pixelsX-*args.X || *args.H > screen.pixelsY-*args.Y || len(args.Label) > 120 {
				return livewire.Output{}, errors.New("highlight must fit within the latest frame and its label must be at most 120 bytes")
			}
			mapped["x"], mapped["y"] = x, y
			mapped["w"] = float64(*args.W) * screen.Width / float64(screen.pixelsX)
			mapped["h"] = float64(*args.H) * screen.Height / float64(screen.pixelsY)
			mapped["label"] = args.Label
			native = "live_highlight"
			break
		}
		pid, err := mac.target(ctx, &point{x, y})
		if err != nil {
			return livewire.Output{}, err
		}
		mapped["x"], mapped["y"], mapped["pid"] = x, y, pid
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
