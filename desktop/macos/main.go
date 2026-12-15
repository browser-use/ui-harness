package main

/*
#cgo CFLAGS: -fobjc-arc -mmacosx-version-min=13.0
#cgo LDFLAGS: -framework AppKit -framework ApplicationServices -framework QuartzCore -framework ScreenCaptureKit
#include <stdlib.h>
#include "native.h"
*/
import "C"

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg" // screen captures
	_ "image/png"  // window captures
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"unicode/utf16"
	"unsafe"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type desktop struct {
	mu       sync.Mutex
	snapshot uint64
	observed map[int32]observedApp
}

type permissionInput struct {
	Request bool `json:"request,omitempty" jsonschema:"Open macOS permission prompts if access is missing"`
}
type permissions struct {
	Accessibility   bool `json:"accessibility"`
	ScreenRecording bool `json:"screen_recording"`
}
type window struct {
	ID       uint32 `json:"id"`
	PID      int32  `json:"pid"`
	App      string `json:"app"`
	BundleID string `json:"bundle_id"`
	Title    string `json:"title"`
	Bounds   struct {
		X      float64 `json:"X"`
		Y      float64 `json:"Y"`
		Width  float64 `json:"Width"`
		Height float64 `json:"Height"`
	} `json:"bounds"`
}

type element struct {
	Index        int      `json:"element"`
	Depth        int      `json:"depth"`
	Role         string   `json:"role,omitempty"`
	Subrole      string   `json:"subrole,omitempty"`
	Title        string   `json:"title,omitempty"`
	Description  string   `json:"description,omitempty"`
	Value        string   `json:"value,omitempty"`
	Focused      bool     `json:"focused,omitempty"`
	Disabled     bool     `json:"disabled,omitempty"`
	Filled       *bool    `json:"filled,omitempty"`
	SelectedText string   `json:"selected_text,omitempty"`
	Actions      []string `json:"actions,omitempty"`
}

type windowList struct {
	Windows  []window `json:"windows"`
	Offset   int      `json:"offset"`
	PageSize int      `json:"page_size"`
	Total    int      `json:"total"`
}
type listInput struct {
	Offset   int `json:"offset,omitempty"`
	PageSize int `json:"page_size,omitempty"`
}
type listWindowsInput struct {
	listInput
	IncludeAuxiliary bool `json:"include_auxiliary,omitempty" jsonschema:"Include visible app-owned panels and auxiliary windows"`
}
type inspectInput struct {
	PID         int32 `json:"pid" jsonschema:"Process ID from list_windows"`
	MaxDepth    int   `json:"max_depth,omitempty"`
	MaxElements int   `json:"max_elements,omitempty"`
}
type inspection struct {
	PID       int32     `json:"pid"`
	Snapshot  uint64    `json:"snapshot"`
	Elements  []element `json:"elements"`
	Truncated bool      `json:"truncated"`
}
type pressInput struct {
	Snapshot uint64 `json:"snapshot"`
	Element  int32  `json:"element"`
}
type clickInput struct {
	PID          int32    `json:"pid,omitempty"`
	WindowID     uint32   `json:"window_id,omitempty" jsonschema:"With pid, x and y: window ID from list_windows that the point must hit"`
	App          string   `json:"app,omitempty"`
	X            *float64 `json:"x,omitempty"`
	Y            *float64 `json:"y,omitempty"`
	ElementIndex *int32   `json:"element_index,omitempty"`
	Button       string   `json:"button,omitempty"`
	MouseButton  string   `json:"mouse_button,omitempty"`
	Count        int      `json:"count,omitempty"`
	ClickCount   int      `json:"click_count,omitempty"`
	Key          string   `json:"key,omitempty"`
	Duration     float64  `json:"duration,omitempty"`
}
type scrollInput struct {
	PID          int32    `json:"pid,omitempty"`
	App          string   `json:"app,omitempty"`
	X            *float64 `json:"x,omitempty"`
	Y            *float64 `json:"y,omitempty"`
	DX           int32    `json:"dx,omitempty"`
	DY           int32    `json:"dy,omitempty"`
	Direction    string   `json:"direction,omitempty"`
	Pages        int      `json:"pages,omitempty"`
	ElementIndex *int32   `json:"element_index,omitempty"`
}
type dragInput struct {
	PID   int32    `json:"pid,omitempty"`
	App   string   `json:"app,omitempty"`
	X     *float64 `json:"x,omitempty"`
	Y     *float64 `json:"y,omitempty"`
	EndX  *float64 `json:"end_x,omitempty"`
	EndY  *float64 `json:"end_y,omitempty"`
	FromX *float64 `json:"from_x,omitempty"`
	FromY *float64 `json:"from_y,omitempty"`
	ToX   *float64 `json:"to_x,omitempty"`
	ToY   *float64 `json:"to_y,omitempty"`
}
type keyInput struct {
	PID       int32    `json:"pid,omitempty"`
	App       string   `json:"app,omitempty"`
	Key       string   `json:"key" jsonschema:"Key or key chord such as super+a, Return or Control_L+Shift_L+period"`
	Modifiers []string `json:"modifiers,omitempty"`
	Duration  float64  `json:"duration,omitempty"`
	HID       bool     `json:"hid,omitempty" jsonschema:"Post the chord system-wide at the HID level, holding each modifier key, so global hot keys see it"`
}
type typeInput struct {
	PID  int32  `json:"pid,omitempty"`
	App  string `json:"app,omitempty"`
	Text string `json:"text"`
}
type launchInput struct {
	BundleID string `json:"bundle_id,omitempty"`
	App      string `json:"app,omitempty"`
}

// keepFrontInputIdleSeconds is how long after the last physical keyboard or
// mouse event the focus verb refuses to raise a window, so keep-front never
// pulls focus while the user is actively typing or clicking elsewhere.
const keepFrontInputIdleSeconds = 3.0

type focusInput struct {
	PID int32 `json:"pid" jsonschema:"Process ID of the running app whose window to bring to the front"`
}
type screenInput struct {
	WindowID uint32 `json:"window_id" jsonschema:"Window ID from list_windows"`
}
type screenOutput struct {
	WindowID uint32 `json:"window_id"`
	Width    int    `json:"width_px"`
	Height   int    `json:"height_px"`
}
type screenImage struct {
	Width         int     `json:"width_px"`
	Height        int     `json:"height_px"`
	XPoints       float64 `json:"x_points"`
	YPoints       float64 `json:"y_points"`
	WidthPoints   float64 `json:"width_points"`
	HeightPoints  float64 `json:"height_points"`
	DisplayWidth  int     `json:"display_width_px"`
	DisplayHeight int     `json:"display_height_px"`
}

type screenTargetInput struct {
	X *float64 `json:"x,omitempty"`
	Y *float64 `json:"y,omitempty"`
}

type screenTarget struct {
	PID int32 `json:"pid"`
}
type status struct {
	OK bool `json:"ok"`
}

var keys = map[string]int{
	"a": 0, "s": 1, "d": 2, "f": 3, "h": 4, "g": 5, "z": 6, "x": 7, "c": 8, "v": 9, "b": 11,
	"q": 12, "w": 13, "e": 14, "r": 15, "y": 16, "t": 17, "1": 18, "2": 19, "3": 20, "4": 21,
	"6": 22, "5": 23, "=": 24, "9": 25, "7": 26, "-": 27, "8": 28, "0": 29, "]": 30, "o": 31,
	"u": 32, "[": 33, "i": 34, "p": 35, "return": 36, "l": 37, "j": 38, "'": 39, "k": 40, ";": 41,
	"\\": 42, ",": 43, "/": 44, "n": 45, "m": 46, ".": 47, "tab": 48, "space": 49, "`": 50,
	"backspace": 51, "escape": 53, "home": 115, "pageup": 116, "delete": 117,
	"end": 119, "pagedown": 121, "left": 123, "right": 124, "down": 125, "up": 126,
	"kp_0": 82, "kp_1": 83, "kp_2": 84, "kp_3": 85, "kp_4": 86, "kp_5": 87, "kp_6": 88, "kp_7": 89,
	"kp_8": 91, "kp_9": 92, "kp_decimal": 65, "kp_multiply": 67, "kp_add": 69, "kp_divide": 75, "kp_enter": 76, "kp_subtract": 78,
	"f1": 122, "f2": 120, "f3": 99, "f4": 118, "f5": 96, "f6": 97, "f7": 98, "f8": 100, "f9": 101, "f10": 109, "f11": 103, "f12": 111,
}
var modifiers = map[string]uint64{"command": 1 << 20, "control": 1 << 18, "option": 1 << 19, "shift": 1 << 17}

func decodeNative[T any](raw *C.char) (T, error) {
	var result T
	if raw == nil {
		return result, errors.New("no accessible focused or main window for this process")
	}
	defer C.free(unsafe.Pointer(raw))
	err := json.Unmarshal([]byte(C.GoString(raw)), &result)
	return result, err
}

func checkAccessibility() error {
	p, err := decodeNative[permissions](C.cu_permissions(0))
	if err != nil {
		return err
	}
	if !p.Accessibility {
		return errors.New("macOS Accessibility is required; call permissions with request=true or grant it in System Settings")
	}
	return nil
}

func edit(d *desktop, pid int32, action func() C.int) (status, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return editLocked(pid, false, action)
}

// editLocked focuses pid before input. Pointer input may target an accessory app that never becomes frontmost.
func editLocked(pid int32, pointer bool, action func() C.int) (status, error) {
	if pid < 1 {
		return status{}, errors.New("pid must be positive")
	}
	if err := checkAccessibility(); err != nil {
		return status{}, err
	}
	if !cuLiveAllowsInput() {
		return status{}, errors.New("user took control before the input was sent")
	}
	if C.cu_focus(C.int(pid), C.bool(pointer)) == 0 {
		return status{}, fmt.Errorf("could not focus process %d; input was skipped", pid)
	}
	switch action() {
	case -2:
		return status{}, errors.New("the coordinates do not hit the specified window")
	case -1:
		return status{}, errors.New("the coordinates do not hit the target application")
	case 0:
		return status{}, errors.New("macOS could not create the input event")
	}
	return status{true}, nil
}

func add[I, O any](s *mcp.Server, name, description string, f func(context.Context, I) (O, error)) {
	mcp.AddTool(s, &mcp.Tool{Name: name, Description: description}, func(ctx context.Context, _ *mcp.CallToolRequest, in I) (*mcp.CallToolResult, O, error) {
		out, err := f(ctx, in)
		return nil, out, err
	})
}

func (d *desktop) register(s *mcp.Server) {
	add(s, "permissions", "Check macOS Accessibility and Screen Recording permissions. Optionally request access.", func(_ context.Context, in permissionInput) (permissions, error) {
		d.mu.Lock()
		defer d.mu.Unlock()
		var request C.int
		if in.Request {
			request = 1
		}
		return decodeNative[permissions](C.cu_permissions(request))
	})
	add(s, "list_windows", "List visible macOS app windows from front to back, with window IDs, process IDs and global bounds in points. Opt in to include app-owned auxiliary windows and panels.", func(_ context.Context, in listWindowsInput) (windowList, error) {
		pagination, err := page(in.listInput)
		if err != nil {
			return windowList{}, err
		}
		includeAuxiliary := C.int(0)
		if in.IncludeAuxiliary {
			includeAuxiliary = 1
		}
		return decodeNative[windowList](C.cu_windows(C.int(pagination.Offset), C.int(pagination.PageSize), includeAuxiliary))
	})
	add(s, "launch_app", "Open an installed macOS app by bundle ID. Then use list_windows to get its process ID.", func(ctx context.Context, in launchInput) (status, error) {
		if in.App != "" {
			if in.BundleID != "" {
				return status{}, errors.New("provide either app or bundle_id")
			}
			app, err := resolveApp(in.App)
			if err != nil {
				return status{}, err
			}
			d.mu.Lock()
			defer d.mu.Unlock()
			if err := launchApplication(ctx, app, false); err != nil {
				return status{}, err
			}
			return status{true}, nil
		}
		if in.BundleID == "" || strings.ContainsAny(in.BundleID, "/\\ \t\r\n") || strings.HasPrefix(in.BundleID, "-") {
			return status{}, errors.New("expected an installed application bundle ID")
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		if err := exec.CommandContext(ctx, "/usr/bin/open", "-b", in.BundleID).Run(); err != nil {
			return status{}, fmt.Errorf("open %s: %w", in.BundleID, err)
		}
		return status{true}, nil
	})
	add(s, "inspect_window", "Read a bounded accessibility tree for an app's focused or main window. Use the returned snapshot and element IDs for press_element.", func(_ context.Context, in inspectInput) (inspection, error) {
		if in.MaxDepth == 0 {
			in.MaxDepth = 5
		}
		if in.MaxElements == 0 {
			in.MaxElements = 75
		}
		if in.PID < 1 || in.MaxDepth < 1 || in.MaxDepth > 8 || in.MaxElements < 1 || in.MaxElements > 200 {
			return inspection{}, errors.New("expected a positive pid, max_depth 1–8 and max_elements 1–200")
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		if err := checkAccessibility(); err != nil {
			return inspection{}, err
		}
		d.snapshot++
		delete(d.observed, in.PID)
		result, err := decodeNative[inspection](C.cu_inspect(C.int(in.PID), C.int(in.MaxDepth), C.int(in.MaxElements)))
		result.Snapshot = d.snapshot
		return result, err
	})
	add(s, "press_element", "Perform AXPress on an accessibility element from the latest inspect_window snapshot.", func(_ context.Context, in pressInput) (status, error) {
		d.mu.Lock()
		defer d.mu.Unlock()
		if in.Snapshot == 0 || in.Snapshot != d.snapshot || in.Element < 0 {
			return status{}, errors.New("element or snapshot is stale; call inspect_window again")
		}
		if err := checkAccessibility(); err != nil {
			return status{}, err
		}
		if result := C.cu_press(C.int(in.Element)); result != 0 {
			return status{}, fmt.Errorf("AXPress failed (macOS accessibility error %d)", result)
		}
		return status{true}, nil
	})
	add(s, "save_file", "Set the exact filename and destination of the frontmost Save dialog and press Save using Accessibility.", func(_ context.Context, in struct {
		Name   string `json:"name" jsonschema:"Exact filename including extension"`
		Folder string `json:"folder" jsonschema:"Absolute destination folder path"`
	}) (status, error) {
		if in.Name == "" || in.Name == "." || in.Name == ".." || strings.ContainsAny(in.Name, "/:\x00") ||
			!filepath.IsAbs(in.Folder) || strings.ContainsRune(in.Folder, 0) {
			return status{}, errors.New("expected a filename without path separators and an absolute destination folder")
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		if err := checkAccessibility(); err != nil {
			return status{}, err
		}
		name, folder := C.CString(in.Name), C.CString(filepath.Clean(in.Folder))
		defer C.free(unsafe.Pointer(name))
		defer C.free(unsafe.Pointer(folder))
		if failure := C.cu_save_file(name, folder); failure != nil {
			return status{}, errors.New(C.GoString(failure))
		}
		return status{true}, nil
	})
	add(s, "focus", "Bring a running app's window to the front (activate and raise) by process ID. A no-op while the live user has taken over input.", func(_ context.Context, in focusInput) (status, error) {
		if in.PID < 1 {
			return status{}, errors.New("pid must be positive")
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		if err := checkAccessibility(); err != nil {
			return status{}, err
		}
		if !cuLiveAllowsInput() {
			return status{true}, nil // the user took over control; leave focus alone
		}
		if float64(C.cu_seconds_since_input()) < keepFrontInputIdleSeconds {
			return status{true}, nil // recent keyboard/mouse input; don't fight the user
		}
		if C.cu_focus(C.int(in.PID), C.bool(false)) == 0 {
			return status{}, fmt.Errorf("could not focus process %d", in.PID)
		}
		return status{true}, nil
	})
	add(s, "click", "Click an app-relative screenshot point or accessibility element. With pid, coordinates are desktop points. Optional window_id requires the point to hit that visible window.", d.click)
	add(s, "scroll", "Scroll in an app screenshot or over an indexed element by direction and pages. With pid, supply desktop points and line deltas.", d.scroll)
	add(s, "drag", "Drag between app-relative screenshot points. With pid, supply desktop start and end points.", d.drag)
	add(s, "press_key", "Send a key or chord to the app's focused window.", func(_ context.Context, in keyInput) (status, error) {
		pid, err := runningPID(in.App, in.PID)
		if err != nil {
			return status{}, err
		}
		code, flags, err := parseChord(in.Key, in.Modifiers)
		if err != nil {
			return status{}, err
		}
		delay, err := durationMillis(in.Duration)
		if err != nil {
			return status{}, err
		}
		return edit(d, pid, func() C.int {
			if in.HID {
				return C.cu_hid_key(C.int(code), C.uint64_t(flags), delay)
			}
			return C.cu_options_key(C.int(pid), C.int(code), C.uint64_t(flags), delay)
		})
	})
	add(s, "type_text", "Type Unicode into the app's focused control.", func(_ context.Context, in typeInput) (status, error) {
		pid, err := runningPID(in.App, in.PID)
		if err != nil {
			return status{}, err
		}
		units := utf16.Encode([]rune(strings.ReplaceAll(in.Text, "\r\n", "\n")))
		if len(units) == 0 || len(units) > 2048 || strings.ContainsRune(in.Text, 0) {
			return status{}, errors.New("text must contain 1–2048 UTF-16 units and no NUL")
		}
		return edit(d, pid, func() C.int {
			return C.cu_type(C.int(pid), (*C.uint16_t)(unsafe.Pointer(&units[0])), C.int(len(units)))
		})
	})

	add(s, "screen_target", "Get the frontmost app PID, or the PID under x and y in desktop points.", func(_ context.Context, in screenTargetInput) (screenTarget, error) {
		var pid C.int
		switch {
		case in.X == nil && in.Y == nil:
			pid = C.cu_frontmost_pid()
		case in.X != nil && in.Y != nil:
			if err := checkAccessibility(); err != nil {
				return screenTarget{}, err
			}
			pid = C.cu_point_pid(C.double(*in.X), C.double(*in.Y))
		default:
			return screenTarget{}, errors.New("provide both x and y, or neither")
		}
		if pid <= 0 {
			return screenTarget{}, errors.New("no application at the requested target")
		}
		return screenTarget{int32(pid)}, nil
	})
	mcp.AddTool(s, &mcp.Tool{Name: "screenshot", Description: "Capture the specified macOS window as a PNG image. Use a window ID from list_windows."}, d.screenshot)
	mcp.AddTool(s, &mcp.Tool{Name: "screenshot_screen", Description: "Capture the whole main display as a JPEG image, at most 2560 pixels wide."}, d.screenshotScreen)
}

func (d *desktop) screenshot(ctx context.Context, _ *mcp.CallToolRequest, in screenInput) (*mcp.CallToolResult, screenOutput, error) {
	if in.WindowID == 0 {
		return nil, screenOutput{}, errors.New("window_id must be positive")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, screenOutput{}, err
	}
	image, info, err := captureWindow(in.WindowID)
	if err != nil {
		return nil, info, err
	}
	return &mcp.CallToolResult{Content: []mcp.Content{image}}, info, nil
}

func captureWindow(windowID uint32) (*mcp.ImageContent, screenOutput, error) {
	var length C.size_t
	var failure *C.char
	image, width, height, err := decodeCapture("window", C.cu_capture(C.uint32_t(windowID), &length, &failure), length, failure)
	return image, screenOutput{windowID, width, height}, err
}

func (d *desktop) screenshotScreen(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, screenImage, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, screenImage{}, err
	}
	var length C.size_t
	var failure *C.char
	var x, y, widthPoints, heightPoints C.double
	var pixelWidth, pixelHeight C.size_t
	C.cu_main_display_bounds(&x, &y, &widthPoints, &heightPoints, &pixelWidth, &pixelHeight)
	raw := C.cu_capture_screen(&length, &failure)
	image, width, height, err := decodeCapture("screen", raw, length, failure)
	if err != nil {
		return nil, screenImage{}, err
	}
	return &mcp.CallToolResult{Content: []mcp.Content{image}}, screenImage{width, height, float64(x), float64(y), float64(widthPoints), float64(heightPoints), int(pixelWidth), int(pixelHeight)}, nil
}

// decodeCapture takes ownership of a native capture's image buffer or failure message.
func decodeCapture(what string, raw *C.uchar, length C.size_t, failure *C.char) (*mcp.ImageContent, int, int, error) {
	if raw == nil {
		if failure == nil {
			return nil, 0, 0, errors.New(what + " screenshot failed")
		}
		defer C.free(unsafe.Pointer(failure))
		return nil, 0, 0, errors.New(C.GoString(failure))
	}
	defer C.free(unsafe.Pointer(raw))
	data := C.GoBytes(unsafe.Pointer(raw), C.int(length))
	config, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, 0, 0, err
	}
	return &mcp.ImageContent{Data: data, MIMEType: "image/" + format}, config.Width, config.Height, nil
}

// The agent cursor draws on the main thread, so main keeps it.
func init() { runtime.LockOSThread() }

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--request-permissions" {
		result, err := decodeNative[permissions](C.cu_permissions(1))
		if err != nil {
			log.Fatal(err)
		}
		if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
			log.Fatal(err)
		}
		return
	}

	server := mcp.NewServer(&mcp.Implementation{Name: "ui-harness-mac-tools", Version: "0.2.0"}, nil)
	desktop := &desktop{observed: make(map[int32]observedApp)}
	desktop.register(server)
	desktop.registerMac(server)
	desktop.registerLive(server)
	go func() {
		if err := server.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
			log.Fatal(err)
		}
		os.Exit(0)
	}()
	C.cu_cursor_run(C.bool(agentCursor))
}
