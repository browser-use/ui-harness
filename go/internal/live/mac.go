package live

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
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
	screenClick  bool
	liveControls bool
	canSave      bool
	privacy      windowPrivacy // Used by startup and then by the frame capture worker.
	runJXA       func(context.Context, string) ([]byte, error)
	lastFront    atomic.Int32 // PID of the app the most recent action targeted; read by keep-front.
}

func newDesktop(ctx context.Context, mac backend, runJXA func(context.Context, string) ([]byte, error)) (*desktop, error) {
	screenTarget, err := mac.HasTool(ctx, "screen_target")
	if err != nil {
		return nil, err
	}
	screenClick, err := mac.HasTool(ctx, "live_click")
	if err != nil {
		return nil, err
	}
	canSave, err := mac.HasTool(ctx, "save_file")
	if err != nil {
		return nil, err
	}
	desktop := &desktop{backend: mac, screenTarget: screenTarget, screenClick: screenClick, canSave: canSave, runJXA: runJXA}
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
	//nolint:gosec // Fixed display and AppKit queries.
	return exec.CommandContext(ctx, "/bin/launchctl", "asuser", strconv.Itoa(os.Getuid()),
		"/usr/bin/osascript", "-l", "JavaScript", "-e", script).Output()
}

// Older helpers report JPEG dimensions only. Query the active display mode
// because the helper may already have shrunk the screenshot before returning it.
const displaySize = `ObjC.import('CoreGraphics');
const display = $.CGMainDisplayID();
const bounds = $.CGDisplayBounds(display);
const mode = $.CGDisplayCopyDisplayMode(display);
JSON.stringify({
    x_points: bounds.origin.x, y_points: bounds.origin.y,
    width_points: bounds.size.width, height_points: bounds.size.height,
    display_width_px: $.CGDisplayModeGetPixelWidth(mode),
    display_height_px: $.CGDisplayModeGetPixelHeight(mode)
});`

const frontmostPID = `ObjC.import('AppKit');
$.NSWorkspace.sharedWorkspace.frontmostApplication.processIdentifier;`

type geometry struct {
	X                float64 `json:"x_points"`
	Y                float64 `json:"y_points"`
	Width            float64 `json:"width_points"`
	Height           float64 `json:"height_points"`
	DisplayWidth     int     `json:"display_width_px"`
	DisplayHeight    int     `json:"display_height_px"`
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
	// samples to cover app overlays arriving or disappearing around the capture.
	after, err := mac.windowMasks(ctx, true)
	if err != nil {
		return nil, screen, err
	}
	if err := structured(result, &screen); err != nil {
		return nil, screen, errors.New("invalid screenshot_screen metadata")
	}
	if screen.DisplayWidth <= 0 || screen.DisplayHeight <= 0 || screen.Width <= 0 || screen.Height <= 0 {
		// Geometry is needed for input and masking. A failed display query
		// can still leave a usable JPEG for an unmasked stream.
		var display geometry
		if data, err := mac.runJXA(ctx, displaySize); err == nil && json.Unmarshal(data, &display) == nil {
			if screen.Width <= 0 || screen.Height <= 0 {
				screen.X, screen.Y, screen.Width, screen.Height = display.X, display.Y, display.Width, display.Height
			}
			if screen.DisplayWidth <= 0 || screen.DisplayHeight <= 0 {
				screen.DisplayWidth, screen.DisplayHeight = display.DisplayWidth, display.DisplayHeight
			}
		}
	}
	if (len(before) != 0 || len(after) != 0) && (screen.Width <= 0 || screen.Height <= 0) {
		return nil, screen, errors.New("could not read display bounds for the desktop mask")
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
			if mask := desktopMask(screen, source.Bounds(), before, after); mask != nil {
				masked := image.NewRGBA(source.Bounds())
				draw.Draw(masked, masked.Bounds(), source, source.Bounds().Min, draw.Src)
				draw.DrawMask(masked, masked.Bounds(), image.Black, image.Point{}, mask, mask.Bounds().Min, draw.Over)
				source = masked
			} else if config.Width <= 1280 {
				return data.Data, screen, nil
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
		return nil, fmt.Errorf("Mac Tools %s: %w", name, err)
	}
	if result.IsError {
		var messages []string
		for _, content := range result.Content {
			if message, ok := content.(*mcp.TextContent); ok && message.Text != "" {
				messages = append(messages, message.Text)
			}
		}
		if len(messages) != 0 {
			return nil, fmt.Errorf("Mac Tools %s: %s", name, strings.Join(messages, "\n"))
		}
		return nil, fmt.Errorf("Mac Tools %s failed without an error message", name)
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

// target resolves the app a tool action should go to and records it as the
// most recent working app, so keep-front knows which window to raise.
func (mac *desktop) target(ctx context.Context, at *point) (int32, error) {
	pid, err := mac.resolveTarget(ctx, at)
	if err == nil && pid > 0 {
		mac.lastFront.Store(pid)
	}
	return pid, err
}

// frontmost reads the current frontmost app PID without recording it, so a
// keep-front poll does not overwrite the last action target.
func (mac *desktop) frontmost(ctx context.Context) (int32, error) {
	return mac.resolveTarget(ctx, nil)
}

func (mac *desktop) resolveTarget(ctx context.Context, at *point) (int32, error) {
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
		Name, Folder, Text, Keys, Summary, Label string
		PathOrURL                                string `json:"path_or_url"`
		X, Y, DX, DY, W, H                       *int
		Seconds                                  *float64
	}
	if err := json.Unmarshal(call.Args, &args); err != nil {
		return livewire.Output{}, errors.New("invalid tool arguments")
	}
	mapped := map[string]any{}
	var native string
	var out livewire.Output
	switch call.Name {
	case "open_app":
		native, mapped["app"] = "launch_app", args.Name
	case "open_in_browser":
		err := openInBrowser(ctx, browser, args.PathOrURL)
		return livewire.Output{OK: err == nil}, err
	case "save_file":
		return mac.save(ctx, args.Name, args.Folder)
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
	case "click":
		if args.X == nil || args.Y == nil {
			return livewire.Output{}, errors.New("click requires x and y frame coordinates")
		}
		return mac.click(ctx, screen, *args.X, *args.Y)
	case "scroll", "draw_highlight":
		if screen.Width <= 0 || screen.Height <= 0 {
			return livewire.Output{}, errors.New("display point bounds are unavailable")
		}
		if args.X == nil || args.Y == nil || *args.X < 0 || *args.Y < 0 ||
			*args.X >= screen.pixelsX || *args.Y >= screen.pixelsY {
			return livewire.Output{}, errors.New("coordinates must be within the latest frame")
		}
		x := screen.X + float64(*args.X)*screen.Width/float64(screen.pixelsX)
		y := screen.Y + float64(*args.Y)*screen.Height/float64(screen.pixelsY)
		out.Position = &livewire.Position{X: x, Y: y, Unit: "point"}
		if call.Name == "draw_highlight" {
			if !mac.liveControls {
				return out, errors.New("highlight requires updated Mac Tools")
			}
			if args.W == nil || args.H == nil || *args.W <= 0 || *args.H <= 0 ||
				*args.W > screen.pixelsX-*args.X || *args.H > screen.pixelsY-*args.Y || len(args.Label) > 120 {
				return out, errors.New("highlight must fit within the latest frame and its label must be at most 120 bytes")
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
			return out, err
		}
		mapped["x"], mapped["y"], mapped["pid"] = x, y, pid
		native = call.Name
		if native == "scroll" {
			if args.DX == nil || args.DY == nil {
				return out, errors.New("scroll requires dx and dy line deltas")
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
	return mac.input(ctx, native, mapped, out)
}

func (mac *desktop) save(ctx context.Context, name, folder string) (livewire.Output, error) {
	if strings.HasPrefix(folder, "~/") || folder == "~" {
		home, err := os.UserHomeDir()
		if err != nil {
			return livewire.Output{}, err
		}
		folder = filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(folder, "~"), "/"))
	}
	if !filepath.IsAbs(folder) {
		return livewire.Output{}, errors.New("save_file requires an absolute folder path or ~/ path")
	}
	return mac.input(ctx, "save_file", map[string]any{"name": name, "folder": filepath.Clean(folder)}, livewire.Output{})
}

func (mac *desktop) click(ctx context.Context, screen geometry, x, y int) (livewire.Output, error) {
	out := livewire.Output{}
	if screen.DisplayWidth <= 0 || screen.DisplayHeight <= 0 || screen.pixelsX <= 0 || screen.pixelsY <= 0 {
		out.Position = &livewire.Position{X: float64(x), Y: float64(y), Unit: "frame_pixel"}
		return out, errors.New("display pixel dimensions are unavailable")
	}
	pixelX := float64(x) * float64(screen.DisplayWidth) / float64(screen.pixelsX)
	pixelY := float64(y) * float64(screen.DisplayHeight) / float64(screen.pixelsY)
	out.Position = &livewire.Position{X: pixelX, Y: pixelY, Unit: "display_pixel"}
	if mac.screenClick {
		return mac.input(ctx, "live_click", map[string]any{"x": pixelX, "y": pixelY}, out)
	}

	// Older Mac Tools accepts desktop points and requires a PID. If there is
	// no hit at the click location, still try the tool with the frontmost PID.
	if screen.Width <= 0 || screen.Height <= 0 {
		return out, errors.New("display point bounds are unavailable")
	}
	at := point{
		x: screen.X + pixelX*screen.Width/float64(screen.DisplayWidth),
		y: screen.Y + pixelY*screen.Height/float64(screen.DisplayHeight),
	}
	out.Position = &livewire.Position{X: at.x, Y: at.y, Unit: "point"}
	pid, err := mac.target(ctx, &at)
	if err != nil {
		pid, err = mac.target(ctx, nil)
		if err != nil {
			return out, err
		}
	}
	return mac.input(ctx, "click", map[string]any{"x": at.x, "y": at.y, "pid": pid}, out)
}

func (mac *desktop) input(ctx context.Context, name string, args map[string]any, out livewire.Output) (livewire.Output, error) {
	result, err := callMac(ctx, mac, name, args)
	if err != nil {
		return out, err
	}
	var status struct {
		OK    *bool
		Error string
	}
	if err := structured(result, &status); err != nil {
		return out, fmt.Errorf("Mac Tools %s returned an invalid status", name)
	}
	if status.OK != nil && !*status.OK {
		if status.Error != "" {
			return out, fmt.Errorf("Mac Tools %s: %s", name, status.Error)
		}
		return out, fmt.Errorf("Mac Tools %s returned ok:false without an error message", name)
	}
	out.OK, out.Position = true, nil
	return out, nil
}
