package live

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"math"
	"slices"
	"strings"
	"time"
)

// The window server exposes owner, layer and bounds without Screen Recording
// access. Keep window titles out of the response entirely.
const onScreenWindows = `ObjC.import('AppKit');
ObjC.import('CoreGraphics');
let helperPIDs = new Set();
if (helperPath) {
    const helper = $(helperPath).stringByResolvingSymlinksInPath.js;
    const apps = $.NSWorkspace.sharedWorkspace.runningApplications;
    for (let i = 0; i < apps.count; i++) {
        const app = apps.objectAtIndex(i);
        const url = app.executableURL;
        if (url && !url.isNil() && url.URLByResolvingSymlinksInPath.path.js === helper) {
            helperPIDs.add(app.processIdentifier);
        }
    }
}
// OnScreenOnly (1) | ExcludeDesktopElements (16), with no reference window.
const windows = ObjC.deepUnwrap($.CGWindowListCopyWindowInfo(17, 0));
JSON.stringify(windows.map(w => ({
    owner: w.kCGWindowOwnerName,
    pid: w.kCGWindowOwnerPID,
    helper: helperPIDs.has(w.kCGWindowOwnerPID),
    layer: w.kCGWindowLayer,
    bounds: {x_points: w.kCGWindowBounds.X, y_points: w.kCGWindowBounds.Y,
             width_points: w.kCGWindowBounds.Width, height_points: w.kCGWindowBounds.Height}
})));`

type desktopWindow struct {
	Owner  string
	PID    int32
	Helper bool
	Layer  *int
	Bounds *geometry
}

type windowPrivacy struct {
	chromePID  int32
	helperPath string
	checked    time.Time
	masks      []geometry
}

func (mac *desktop) prepareWindows(ctx context.Context) error {
	windows, err := mac.screenWindows(ctx)
	if err != nil {
		return err
	}
	if blocked, _ := mac.privacy.classify(windows); len(blocked) != 0 {
		pids := make([]int32, 0, len(blocked))
		for _, w := range blocked {
			if w.PID > 0 && !slices.Contains(pids, w.PID) {
				pids = append(pids, w.PID)
			}
		}
		if len(pids) > 0 {
			encoded, _ := json.Marshal(pids) //nolint:errchkjson // A slice of PIDs always encodes.
			hide, cancel := context.WithTimeout(ctx, 3*time.Second)
			_, _ = mac.runJXA(hide, "const pids = "+string(encoded)+`;
ObjC.import('AppKit');
for (const pid of pids) {
    const app = $.NSRunningApplication.runningApplicationWithProcessIdentifier(pid);
    if (app && !app.isNil() && app.processIdentifier === pid) app.hide;
}`)
			cancel()
			if err := waitUntil(ctx, time.Now().Add(250*time.Millisecond)); err != nil {
				return err
			}
			windows, err = mac.screenWindows(ctx)
			if err != nil {
				return err
			}
		}
	}
	_, err = mac.privacy.remember(windows)
	return err
}

func (mac *desktop) screenWindows(ctx context.Context) ([]desktopWindow, error) {
	query, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	path, _ := json.Marshal(mac.privacy.helperPath) //nolint:errchkjson // Strings always encode.
	data, err := mac.runJXA(query, "const helperPath = "+string(path)+";\n"+onScreenWindows)
	var windows []desktopWindow
	if err != nil || json.Unmarshal(data, &windows) != nil || windows == nil {
		return nil, errors.New("could not verify on-screen windows with Core Graphics")
	}
	for _, w := range windows {
		if w.Layer == nil || w.Bounds == nil || w.Bounds.Width < 0 || w.Bounds.Height < 0 {
			return nil, errors.New("could not verify on-screen window bounds and layers")
		}
	}
	return windows, nil
}

func (mac *desktop) windowMasks(ctx context.Context, fresh bool) ([]geometry, error) {
	if !fresh && time.Since(mac.privacy.checked) < time.Second {
		return mac.privacy.masks, nil
	}
	windows, err := mac.screenWindows(ctx)
	if err != nil {
		return nil, err
	}
	return mac.privacy.remember(windows)
}

func (p *windowPrivacy) remember(windows []desktopWindow) ([]geometry, error) {
	blocked, masks := p.classify(windows)
	if len(blocked) != 0 {
		owners := make([]string, 0, len(blocked))
		for _, w := range blocked {
			owner := w.Owner
			if owner == "" {
				owner = "Unknown owner"
			}
			if !slices.Contains(owners, owner) {
				owners = append(owners, owner)
			}
		}
		slices.Sort(owners)
		return nil, fmt.Errorf("live screen sharing blocked by on-screen windows owned by %s", strings.Join(owners, ", "))
	}
	p.checked, p.masks = time.Now(), masks
	return masks, nil
}

func (p *windowPrivacy) classify(windows []desktopWindow) (blocked []desktopWindow, masks []geometry) {
	for _, w := range windows {
		if w.Bounds.Width == 0 || w.Bounds.Height == 0 {
			continue
		}
		switch w.Owner {
		case "Finder", "Dock", "Window Server", "WindowServer", "Control Center", "SystemUIServer", "Spotlight", "TextEdit":
			continue
		case "NotificationCenter", "Notification Center":
			masks = append(masks, *w.Bounds)
		default:
			if w.Helper || (w.Owner == "Google Chrome" && p.chromePID > 0 && w.PID == p.chromePID) {
				continue
			}
			if *w.Layer == 0 {
				blocked = append(blocked, w)
			} else {
				masks = append(masks, *w.Bounds)
			}
		}
	}
	return blocked, masks
}

func maskRect(window, screen geometry, pixels image.Rectangle) image.Rectangle {
	const padding = 16 // Cover window shadows and pixels blended by the source JPEG.
	sx := float64(pixels.Dx()) / screen.Width
	sy := float64(pixels.Dy()) / screen.Height
	left := (window.X - screen.X - padding) * sx
	top := (window.Y - screen.Y - padding) * sy
	right := (window.X + window.Width - screen.X + padding) * sx
	bottom := (window.Y + window.Height - screen.Y + padding) * sy
	return image.Rect(int(math.Floor(left)), int(math.Floor(top)),
		int(math.Ceil(right)), int(math.Ceil(bottom))).Add(pixels.Min).Intersect(pixels)
}
