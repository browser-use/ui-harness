package main

/*
#include <stdlib.h>
#include "native.h"
*/
import "C"

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"os/exec"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/yuin/goldmark"
)

type application struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
	IsRunning   bool   `json:"isRunning"`
	PID         int32  `json:"pid"`
	Path        string `json:"path"`
}

type appList struct {
	Apps     []application `json:"apps"`
	Offset   int           `json:"offset"`
	PageSize int           `json:"page_size"`
	Total    int           `json:"total"`
}

type appStateInput struct {
	App         string `json:"app,omitempty"`
	PID         int32  `json:"pid,omitempty" jsonschema:"Process ID from list_windows, instead of app"`
	DisableDiff bool   `json:"disableDiff,omitempty"`
	MaxDepth    int    `json:"max_depth,omitempty" jsonschema:"Accessibility tree depth from 1 to 20. Defaults to 8."`
}

type appState struct {
	App             string        `json:"app"`
	Text            string        `json:"text"`
	SelectedText    string        `json:"selected_text,omitempty"`
	Screenshot      *screenOutput `json:"screenshot,omitempty"`
	ScreenshotError string        `json:"screenshot_error,omitempty"`
}

type observedApp struct {
	elements   []element
	window     window
	screenshot screenOutput
}

type elementInput struct {
	App          string `json:"app,omitempty"`
	PID          int32  `json:"pid,omitempty"`
	ElementIndex *int32 `json:"element_index"`
}

type valueInput struct {
	elementInput
	Value string `json:"value"`
}

type selectionInput struct {
	elementInput
	Text          string `json:"text"`
	Prefix        string `json:"prefix,omitempty"`
	Suffix        string `json:"suffix,omitempty"`
	SelectionType string `json:"selection_type,omitempty"`
}

type actionInput struct {
	elementInput
	Action string `json:"action"`
}

type pasteInput struct {
	App       string `json:"app,omitempty"`
	PID       int32  `json:"pid,omitempty"`
	Text      string `json:"text"`
	Format    string `json:"format"`
	Sensitive bool   `json:"sensitive,omitempty" jsonschema:"Keep the temporary paste on this Mac and mark it transient and concealed"`
}

func page(in listInput) (listInput, error) {
	if in.PageSize == 0 {
		in.PageSize = 25
	}
	if in.Offset < 0 || in.Offset > 1000000 || in.PageSize < 1 || in.PageSize > 100 {
		return in, errors.New("offset must be 0–1000000 and page_size 1–100")
	}
	return in, nil
}

func resolveApp(identifier string) (application, error) {
	if identifier == "" || strings.ContainsRune(identifier, 0) {
		return application{}, errors.New("app must be a name, bundle ID, or absolute app path")
	}
	target := C.CString(identifier)
	defer C.free(unsafe.Pointer(target))
	raw := C.cu_app(target)
	if raw == nil {
		return application{}, fmt.Errorf("no uniquely identified app matches %q", identifier)
	}
	return decodeNative[application](raw)
}

func runningPID(identifier string, legacyPID int32) (int32, error) {
	if identifier == "" {
		if legacyPID <= 0 {
			return 0, errors.New("provide an app or a positive pid")
		}
		return legacyPID, nil
	}
	if legacyPID != 0 {
		return 0, errors.New("provide either app or pid")
	}
	app, err := resolveApp(identifier)
	if err != nil {
		return 0, err
	}
	if app.PID <= 0 {
		return 0, fmt.Errorf("%s is not running; call launch_app", app.DisplayName)
	}
	return app.PID, nil
}

func findWindow(pid int32, preferredID uint32, title string) (window, error) {
	name := C.CString(title)
	defer C.free(unsafe.Pointer(name))
	result := C.cu_app_window(C.int(pid), C.uint32_t(preferredID), name)
	if result == nil {
		return window{}, errors.New("no matching app window")
	}
	return decodeNative[window](result)
}

func launchApplication(ctx context.Context, app application, inBackground bool) error {
	if !cuLiveAllowsInput() {
		return errors.New("user took control before the app was opened")
	}
	args := []string{"-b", app.ID}
	if app.Path != "" {
		args = []string{"-a", app.Path}
	}
	if inBackground {
		args = append([]string{"-g"}, args...)
	}
	if err := exec.CommandContext(ctx, "/usr/bin/open", args...).Run(); err != nil {
		return fmt.Errorf("open %s: %w", app.DisplayName, err)
	}
	return nil
}

func observeRunningApp(ctx context.Context, app application) (application, error) {
	if app.PID > 0 {
		return app, nil
	}
	if err := launchApplication(ctx, app, true); err != nil {
		return application{}, err
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	for {
		select {
		case <-ctx.Done():
			return application{}, ctx.Err()
		case <-deadline.C:
			return application{}, fmt.Errorf("%s did not start", app.DisplayName)
		case <-ticker.C:
			if result, err := resolveApp(app.ID); err == nil && result.PID > 0 {
				return result, nil
			}
		}
	}
}

func describeElement(e element) string {
	var details []string
	for _, value := range []string{e.Title, e.Description} {
		if value != "" {
			details = append(details, strconv.Quote(value))
		}
	}
	if e.Value != "" {
		details = append(details, "Value: "+strconv.Quote(e.Value))
	}
	if e.Subrole != "" {
		details = append(details, "Subrole: "+e.Subrole)
	}
	if e.Focused {
		details = append(details, "(focused)")
	}
	if e.Disabled {
		details = append(details, "(disabled)")
	}
	if e.Filled != nil && *e.Filled {
		details = append(details, "(filled)")
	} else if e.Filled != nil {
		details = append(details, "(empty)")
	}
	if len(e.Actions) != 0 {
		details = append(details, "Actions: "+strings.Join(e.Actions, ", "))
	}
	return fmt.Sprintf("%s%d %s %s", strings.Repeat("  ", e.Depth), e.Index, e.Role, strings.Join(details, " "))
}

func appStateText(old, current []element, full bool) string {
	var lines []string
	if full {
		for _, e := range current {
			lines = append(lines, describeElement(e))
		}
	} else {
		for i, e := range current {
			switch {
			case i >= len(old):
				lines = append(lines, "+ "+describeElement(e))
			case !reflect.DeepEqual(old[i], e):
				lines = append(lines, "~ "+describeElement(e))
			}
		}
		for i := len(current); i < len(old); i++ {
			lines = append(lines, "- "+strconv.Itoa(old[i].Index))
		}
		if len(lines) == 0 {
			return "There has been no change in the accessibility tree."
		}
	}
	return strings.Join(lines, "\n")
}

func (d *desktop) observeApp(ctx context.Context, _ *mcp.CallToolRequest, in appStateInput) (*mcp.CallToolResult, appState, error) {
	depth := in.MaxDepth
	if depth == 0 {
		depth = 8
	}
	if depth < 1 || depth > 20 {
		return nil, appState{}, errors.New("max_depth must be 1–20")
	}
	app := application{PID: in.PID}
	if in.PID == 0 {
		resolved, err := resolveApp(in.App)
		if err != nil {
			return nil, appState{}, err
		}
		if app, err = observeRunningApp(ctx, resolved); err != nil {
			return nil, appState{}, err
		}
	} else if in.App != "" || in.PID < 0 {
		return nil, appState{}, errors.New("provide either app or a positive pid")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := checkAccessibility(); err != nil {
		return nil, appState{}, err
	}
	old := d.observed[app.PID]
	delete(d.observed, app.PID)
	d.snapshot++ // Native inspection replaces the legacy indexed elements.
	state, err := decodeNative[inspection](C.cu_inspect(C.int(app.PID), C.int(depth), 200))
	if err != nil {
		return nil, appState{}, err
	}
	title := ""
	if len(state.Elements) > 0 {
		title = state.Elements[0].Title
	}
	current := observedApp{elements: state.Elements}
	current.window, _ = findWindow(app.PID, 0, title)
	full := in.DisableDiff || old.elements == nil || old.window.ID != current.window.ID
	result := appState{App: cmp.Or(app.ID, current.window.BundleID), Text: appStateText(old.elements, state.Elements, full)}
	for _, e := range state.Elements {
		if e.SelectedText != "" {
			result.SelectedText = e.SelectedText
			break
		}
	}
	if state.Truncated {
		result.Text += "\n[Accessibility tree truncated]"
	}
	content := []mcp.Content{&mcp.TextContent{Text: result.Text}}
	if current.window.ID != 0 && ctx.Err() == nil {
		image, metadata, captureErr := captureWindow(current.window.ID)
		if captureErr != nil {
			result.ScreenshotError = captureErr.Error()
			content = append(content, &mcp.TextContent{Text: result.ScreenshotError})
		} else {
			current.screenshot = metadata
			result.Screenshot = &metadata
			content = append(content, image)
		}
	} else if current.window.ID == 0 {
		result.ScreenshotError = "No capturable app window was found."
		content = append(content, &mcp.TextContent{Text: result.ScreenshotError})
	}
	if len(d.observed) >= 32 {
		clear(d.observed)
	}
	d.observed[app.PID] = current
	return &mcp.CallToolResult{Content: content}, result, nil
}

func (d *desktop) snapshotElement(pid int32, index *int32) (int32, error) {
	if index == nil || *index < 0 || int(*index) >= len(d.observed[pid].elements) {
		return 0, errors.New("element_index must refer to the latest get_app_state for this app")
	}
	return *index, nil
}

func nativeAXError(operation string, code C.int) error {
	if code == 0 {
		return nil
	}
	return fmt.Errorf("%s failed (macOS accessibility error %d)", operation, code)
}

func (d *desktop) elementOperation(in elementInput, operation string, perform func(C.int, C.int) C.int) (status, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := checkAccessibility(); err != nil {
		return status{}, err
	}
	pid, err := runningPID(in.App, in.PID)
	if err != nil {
		return status{}, err
	}
	index, err := d.snapshotElement(pid, in.ElementIndex)
	if err != nil {
		return status{}, err
	}
	if err := nativeAXError(operation, perform(C.int(pid), C.int(index))); err != nil {
		return status{}, err
	}
	return status{true}, nil
}

func (d *desktop) relativePoint(pid int32, x, y float64) (float64, float64, error) {
	last := d.observed[pid]
	if last.window.ID == 0 || last.screenshot.Width <= 0 || last.screenshot.Height <= 0 {
		return 0, 0, errors.New("capture a screenshot with get_app_state before using app-relative coordinates")
	}
	if math.IsNaN(x) || math.IsNaN(y) || x < 0 || y < 0 || x >= float64(last.screenshot.Width) || y >= float64(last.screenshot.Height) {
		return 0, 0, errors.New("coordinates are outside the latest app screenshot")
	}
	current, err := findWindow(pid, last.window.ID, "")
	if err != nil {
		return 0, 0, err
	}
	if current.Bounds.Width != last.window.Bounds.Width || current.Bounds.Height != last.window.Bounds.Height {
		return 0, 0, errors.New("window size changed; call get_app_state again")
	}
	return current.Bounds.X + x*current.Bounds.Width/float64(last.screenshot.Width),
		current.Bounds.Y + y*current.Bounds.Height/float64(last.screenshot.Height), nil
}

func durationMillis(seconds float64) (C.uint32_t, error) {
	if seconds < 0 || seconds > 5 || math.IsNaN(seconds) {
		return 0, errors.New("duration must be 0–5 seconds")
	}
	return C.uint32_t(math.Round(seconds * 1000)), nil
}

var modifierAliases = map[string]string{
	"cmd": "command", "meta": "command", "super": "command", "super_l": "command", "super_r": "command",
	"ctrl": "control", "control_l": "control", "control_r": "control",
	"alt": "option", "alt_l": "option", "alt_r": "option",
	"shift_l": "shift", "shift_r": "shift",
}
var keyAliases = map[string]string{
	"enter": "return", "esc": "escape", "back_space": "backspace", "page_up": "pageup", "page_down": "pagedown",
	"period": ".", "comma": ",", "slash": "/", "minus": "-", "equal": "=", "backslash": "\\",
	"semicolon": ";", "apostrophe": "'", "grave": "`", "bracketleft": "[", "bracketright": "]",
}
var shifted = map[string]string{
	"greater": ".", "less": ",", "question": "/", "underscore": "-", "plus": "=", "colon": ";",
	"quotedbl": "'", "bar": "\\", "braceleft": "[", "braceright": "]", "asciitilde": "`",
	"exclam": "1", "at": "2", "numbersign": "3", "dollar": "4", "percent": "5",
	"asciicircum": "6", "ampersand": "7", "asterisk": "8", "parenleft": "9", "parenright": "0",
}

func modifierFlag(token string) (uint64, bool) {
	token = strings.ToLower(strings.TrimSpace(token))
	if normalized, ok := modifierAliases[token]; ok {
		token = normalized
	}
	flag, ok := modifiers[token]
	return flag, ok
}

func parseChord(chord string, additional []string) (int, uint64, error) {
	parts := strings.Split(chord, "+")
	var flags uint64
	for _, token := range append(parts[:len(parts)-1], additional...) {
		flag, ok := modifierFlag(token)
		if !ok {
			return 0, 0, fmt.Errorf("unknown modifier %q", token)
		}
		flags |= flag
	}
	key := strings.ToLower(strings.TrimSpace(parts[len(parts)-1]))
	if mapped, ok := keyAliases[key]; ok {
		key = mapped
	}
	if mapped, ok := shifted[key]; ok {
		key, flags = mapped, flags|modifiers["shift"]
	}
	if strings.HasPrefix(key, "numpad_") {
		key = "kp_" + strings.TrimPrefix(key, "numpad_")
	}
	code, ok := keys[key]
	if !ok {
		return 0, 0, fmt.Errorf("unknown key %q", key)
	}
	return code, flags, nil
}

func (d *desktop) registerMac(s *mcp.Server) {
	add(s, "list_apps", "List installed macOS apps and running state. Results include offset, page size, and total.", func(_ context.Context, in listInput) (appList, error) {
		in, err := page(in)
		if err != nil {
			return appList{}, err
		}
		return decodeNative[appList](C.cu_apps(C.int(in.Offset), C.int(in.PageSize)))
	})
	mcp.AddTool(s, &mcp.Tool{Name: "get_app_state", Description: "Observe an app by name, bundle ID, path, or PID. Returns indexed accessibility text and a window screenshot when available. Use disableDiff for a full tree."}, d.observeApp)
	add(s, "set_value", "Replace the AX value of an indexed editable element from get_app_state.", func(_ context.Context, in valueInput) (status, error) {
		if strings.ContainsRune(in.Value, 0) {
			return status{}, errors.New("value must not contain NUL")
		}
		value := C.CString(in.Value)
		defer C.free(unsafe.Pointer(value))
		return d.elementOperation(in.elementInput, "set_value", func(pid, index C.int) C.int {
			return C.cu_set_value(pid, index, value)
		})
	})
	add(s, "select_text", "Select matching text in an indexed editable control. Optional prefix and suffix disambiguate matches.", func(_ context.Context, in selectionInput) (status, error) {
		var mode C.int
		switch in.SelectionType {
		case "", "text":
		case "cursor_before":
			mode = 1
		case "cursor_after":
			mode = 2
		default:
			return status{}, errors.New("selection_type must be text, cursor_before, or cursor_after")
		}
		if in.Text == "" || strings.ContainsRune(in.Text+in.Prefix+in.Suffix, 0) {
			return status{}, errors.New("text must be nonempty and inputs must not contain NUL")
		}
		text, before, after := C.CString(in.Text), C.CString(in.Prefix), C.CString(in.Suffix)
		defer C.free(unsafe.Pointer(text))
		defer C.free(unsafe.Pointer(before))
		defer C.free(unsafe.Pointer(after))
		return d.elementOperation(in.elementInput, "select_text", func(pid, index C.int) C.int {
			return C.cu_select_text(pid, index, text, before, after, mode)
		})
	})
	add(s, "perform_secondary_action", "Invoke a named action listed on an indexed accessibility element.", func(_ context.Context, in actionInput) (status, error) {
		if in.Action == "" || strings.ContainsRune(in.Action, 0) {
			return status{}, errors.New("provide a named accessibility action")
		}
		action := C.CString(in.Action)
		defer C.free(unsafe.Pointer(action))
		return d.elementOperation(in.elementInput, in.Action, func(pid, index C.int) C.int {
			return C.cu_action(pid, index, action)
		})
	})
	add(s, "paste", "Paste text, Markdown, or HTML into the app and restore the previous clipboard contents. Use sensitive=true for host-only, transient clipboard contents.", func(_ context.Context, in pasteInput) (status, error) {
		if in.Format != "text" && in.Format != "md" && in.Format != "html" {
			return status{}, errors.New("format must be text, md, or html")
		}
		if strings.ContainsRune(in.Text, 0) || len(in.Text) > 256*1024 {
			return status{}, errors.New("paste text must be at most 256 KiB and contain no NUL")
		}
		pid, err := runningPID(in.App, in.PID)
		if err != nil {
			return status{}, err
		}
		var html bytes.Buffer
		switch in.Format {
		case "html":
			html.WriteString(in.Text)
		case "md":
			if err := goldmark.Convert([]byte(in.Text), &html); err != nil {
				return status{}, fmt.Errorf("render Markdown for paste: %w", err)
			}
		}
		text, format, rich := C.CString(in.Text), C.CString(in.Format), C.CString(html.String())
		defer C.free(unsafe.Pointer(text))
		defer C.free(unsafe.Pointer(format))
		defer C.free(unsafe.Pointer(rich))
		return edit(d, pid, func() C.int { return C.cu_paste(C.int(pid), text, format, rich, C.bool(in.Sensitive)) })
	})
}

func (d *desktop) coordinates(pid int32, app string, x, y *float64, index *int32) (float64, float64, error) {
	if index != nil {
		if x != nil || y != nil {
			return 0, 0, errors.New("provide an element index or coordinates")
		}
		target, err := d.snapshotElement(pid, index)
		if err != nil {
			return 0, 0, err
		}
		var px, py C.double
		if C.cu_element_position(C.int(pid), C.int(target), &px, &py) == 0 {
			return 0, 0, errors.New("accessibility element has no screen position")
		}
		return float64(px), float64(py), nil
	}
	if x == nil || y == nil {
		return 0, 0, errors.New("provide both x and y")
	}
	if app != "" {
		return d.relativePoint(pid, *x, *y)
	}
	return *x, *y, nil
}

func (d *desktop) click(_ context.Context, in clickInput) (status, error) {
	pid, err := runningPID(in.App, in.PID)
	if err != nil {
		return status{}, err
	}
	if in.WindowID != 0 && (in.PID == 0 || in.X == nil || in.Y == nil) {
		return status{}, errors.New("window_id requires pid, x and y")
	}
	if in.Count == 0 {
		in.Count = in.ClickCount
	}
	if in.Count == 0 {
		in.Count = 1
	}
	if in.Count < 1 || in.Count > 3 {
		return status{}, errors.New("click count must be 1–3")
	}
	if in.Button == "" {
		in.Button = in.MouseButton
	}
	var button C.int
	switch strings.ToLower(in.Button) {
	case "", "left", "l":
	case "right", "r":
		button = 1
	case "middle", "m":
		button = 2
	default:
		return status{}, errors.New("mouse button must be left, right, or middle")
	}
	delay, err := durationMillis(in.Duration)
	if err != nil {
		return status{}, err
	}
	var flags uint64
	if in.Key != "" {
		for _, token := range strings.Split(in.Key, "+") {
			flag, ok := modifierFlag(token)
			if !ok {
				return status{}, fmt.Errorf("click key must be a modifier, got %q", token)
			}
			flags |= flag
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := checkAccessibility(); err != nil {
		return status{}, err
	}
	if in.ElementIndex != nil && in.X == nil && in.Y == nil && button == 0 && flags == 0 && delay == 0 && in.Count == 1 {
		index, err := d.snapshotElement(pid, in.ElementIndex)
		if err != nil {
			return status{}, err
		}
		press := C.CString("AXPress")
		defer C.free(unsafe.Pointer(press))
		x, y, shown := cursorAtElement(pid, C.int(index))
		if C.cu_action(C.int(pid), C.int(index), press) == 0 {
			if shown {
				cursorClick(x, y)
			}
			return status{true}, nil
		}
	}
	x, y, err := d.coordinates(pid, in.App, in.X, in.Y, in.ElementIndex)
	if err != nil {
		return status{}, err
	}
	return editLocked(pid, true, func() C.int {
		cursorMove(x, y)
		result := C.cu_options_click(C.int(pid), C.uint32_t(in.WindowID), C.double(x), C.double(y), button, C.int(in.Count), C.uint64_t(flags), delay)
		if result == 1 {
			cursorClick(x, y)
		}
		return result
	})
}

func (d *desktop) scroll(_ context.Context, in scrollInput) (status, error) {
	pid, err := runningPID(in.App, in.PID)
	if err != nil {
		return status{}, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if in.App != "" {
		if in.Pages == 0 {
			in.Pages = 1
		}
		if in.Pages < 1 || in.Pages > 10 {
			return status{}, errors.New("pages must be 1–10")
		}
		var actionName string
		switch strings.ToLower(in.Direction) {
		case "up", "u":
			in.DY, actionName = 1, "AXScrollUp"
		case "down", "d":
			in.DY, actionName = -1, "AXScrollDown"
		case "left", "l":
			in.DX, actionName = 1, "AXScrollLeft"
		case "right", "r":
			in.DX, actionName = -1, "AXScrollRight"
		default:
			return status{}, errors.New("direction must be up, down, left, or right")
		}
		if in.ElementIndex != nil && in.X == nil && in.Y == nil {
			if err := checkAccessibility(); err != nil {
				return status{}, err
			}
			index, err := d.snapshotElement(pid, in.ElementIndex)
			if err != nil {
				return status{}, err
			}
			action := C.CString(actionName)
			defer C.free(unsafe.Pointer(action))
			cursorAtElement(pid, C.int(index))
			for i := 0; i < in.Pages; i++ {
				code := C.cu_action(C.int(pid), C.int(index), action)
				if code != 0 {
					if i > 0 {
						return status{}, nativeAXError(actionName, code)
					}
					break
				}
				if i+1 == in.Pages {
					return status{true}, nil
				}
			}
		}
	}
	if in.DX < -100 || in.DX > 100 || in.DY < -100 || in.DY > 100 {
		return status{}, errors.New("scroll offsets must be within ±100 lines")
	}
	x, y, err := d.coordinates(pid, in.App, in.X, in.Y, in.ElementIndex)
	if err != nil {
		return status{}, err
	}
	var pixels C.int
	if in.App != "" {
		window := d.observed[pid].window
		if window.ID == 0 {
			return status{}, errors.New("call get_app_state for the scroll target first")
		}
		in.DX *= int32(math.Max(1, window.Bounds.Width)) * int32(in.Pages)
		in.DY *= int32(math.Max(1, window.Bounds.Height)) * int32(in.Pages)
		pixels = 1
	}
	return editLocked(pid, false, func() C.int {
		cursorMove(x, y)
		return C.cu_scroll_units(C.int(pid), C.double(x), C.double(y), C.int(in.DX), C.int(in.DY), pixels)
	})
}

func (d *desktop) drag(_ context.Context, in dragInput) (status, error) {
	pid, err := runningPID(in.App, in.PID)
	if err != nil {
		return status{}, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if in.App != "" {
		in.X, in.Y, in.EndX, in.EndY = in.FromX, in.FromY, in.ToX, in.ToY
	}
	x, y, err := d.coordinates(pid, in.App, in.X, in.Y, nil)
	if err != nil {
		return status{}, err
	}
	endX, endY, err := d.coordinates(pid, in.App, in.EndX, in.EndY, nil)
	if err != nil {
		return status{}, err
	}
	return editLocked(pid, false, func() C.int {
		if agentCursor {
			cursorMove(x, y)
			return C.cu_drag_glide(C.int(pid), C.double(x), C.double(y), C.double(endX), C.double(endY))
		}
		return C.cu_drag(C.int(pid), C.double(x), C.double(y), C.double(endX), C.double(endY))
	})
}
