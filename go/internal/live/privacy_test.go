package live

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"strings"
	"testing"
	"time"

	"github.com/browser-use/ui-harness/go/internal/livewire"
)

const finderWindow = `{"owner":"Finder","pid":12,"layer":0,"bounds":{"width_points":100,"height_points":100}}`
const finderWindows = `[` + finderWindow + `]`
const notificationPanel = `{"owner":"Notification Center","layer":25,"bounds":{"x_points":900,"y_points":40,"width_points":300,"height_points":400}}`

func TestPreflightFlags(t *testing.T) {
	t.Setenv(livewire.TokenEnv, "")
	t.Setenv(livewire.URLenv, "")
	t.Setenv(proxyTokenFileEnv, "missing-proxy-token")
	t.Setenv("UIH_LIVE_BROWSER", `["/path/to/Google Chrome"]`)
	t.Setenv("UIH_LIVE_BROWSER_PID", "42")
	for _, flag := range []string{"--privacy-check", "--preflight-only"} {
		opts, path, err := parse([]string{flag})
		if err != nil || path != "" || opts.privacyCheck != (flag == "--privacy-check") ||
			opts.preflightOnly != (flag == "--preflight-only") || opts.chromePID != 42 {
			t.Fatalf("%s: options %+v, timeline %q, error %v", flag, opts, path, err)
		}
	}
}

func TestPrivacyMaskOptOut(t *testing.T) {
	t.Setenv("NO_PRIVACY_MASK", "")
	t.Setenv(livewire.TokenEnv, "test")
	t.Setenv(proxyTokenFileEnv, "")
	t.Setenv("UIH_LIVE_BROWSER", "")
	t.Setenv("UIH_LIVE_BROWSER_PID", "")
	var screenshot bytes.Buffer
	white := image.NewRGBA(image.Rect(0, 0, 640, 400))
	draw.Draw(white, white.Bounds(), image.White, image.Point{}, draw.Src)
	if err := jpeg.Encode(&screenshot, white, nil); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, value string
		raw         bool
	}{
		{name: "default"},
		{name: "raw", value: "1", raw: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(noPrivacyMaskEnv, tc.value)
			opts, _, err := parse([]string{"--text", "test", "--relay-url", "http://localhost"})
			if err != nil {
				t.Fatal(err)
			}
			overlay := `{"owner":"Unknown Overlay","layer":5,"bounds":{"width_points":100,"height_points":100}}`
			windows := "[" + overlay + "]"
			audits := 0
			mac := &desktop{backend: &fakeMac{jpeg: screenshot.Bytes()}, privacy: opts.windowPrivacy(""),
				runJXA: func(_ context.Context, script string) ([]byte, error) {
					if !strings.HasSuffix(script, onScreenWindows) {
						t.Fatalf("unexpected AppKit query: %s", script)
					}
					audits++
					return []byte(windows), nil
				}}
			data, _, err := mac.capture(t.Context())
			if err != nil || bytes.Equal(data, screenshot.Bytes()) != tc.raw {
				t.Fatalf("overlay capture: original JPEG %v, error %v", bytes.Equal(data, screenshot.Bytes()), err)
			}
			report, err := mac.prepareWindows(t.Context())
			if err != nil || report.WouldAbort || report.WouldMask == tc.raw || len(report.Flagged) != 1 {
				t.Fatalf("overlay preflight: %+v, %v", report, err)
			}
			windows = `[` + notificationPanel + `,` + overlay + `,
				{"owner":"Unknown App","pid":99,"layer":0,"bounds":{"width_points":100,"height_points":100}}]`
			report, err = mac.prepareWindows(t.Context())
			if tc.raw {
				if err != nil || report.WouldAbort || report.WouldMask || report.Verdict != "WOULD STREAM" ||
					len(report.Flagged) != 3 || report.Flagged[0].Owner != "Notification Center" ||
					report.Flagged[1].Owner != "Unknown Overlay" || report.Flagged[2].Owner != "Unknown App" {
					t.Fatalf("raw preflight: %+v, %v", report, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "Unknown App") || !report.WouldAbort ||
				report.WouldMask || report.Verdict != "WOULD REFUSE" {
				t.Fatalf("default preflight: %+v, %v", report, err)
			}
			mac.privacy.checked = time.Time{}
			before := audits
			data, _, err = mac.capture(t.Context())
			if audits == before {
				t.Fatal("capture did not audit the window list")
			}
			if tc.raw {
				if err != nil || !bytes.Equal(data, screenshot.Bytes()) {
					t.Fatalf("raw capture with an unknown app: got %d bytes, error %v", len(data), err)
				}
			} else if data != nil || err == nil || !strings.Contains(err.Error(), "Unknown App") {
				t.Fatalf("default capture with an unknown app: got %d bytes, error %v", len(data), err)
			}
		})
	}
}

func TestNotificationCenterAudit(t *testing.T) {
	t.Setenv(noPrivacyMaskEnv, "")
	t.Setenv("NO_PRIVACY_MASK", "")
	const systemUI = `{"owner":"Notification Center","layer":25,"bounds":{"width_points":30,"height_points":24}},
		{"owner":"NotificationCenterUI","layer":25,"bounds":{"width_points":1920,"height_points":1080}},
		{"owner":"Control Center","layer":25,"bounds":{"y_points":40,"width_points":300,"height_points":400}},
		{"owner":"Do Not Disturb","layer":25,"bounds":{"width_points":20,"height_points":24}}`
	for _, owner := range []string{"Notification Center", "NotificationCenterUI"} {
		t.Run(owner, func(t *testing.T) {
			windows := "[" + systemUI + "]"
			mac := &desktop{runJXA: func(_ context.Context, script string) ([]byte, error) {
				if !strings.HasSuffix(script, onScreenWindows) {
					t.Fatalf("unexpected AppKit query: %s", script)
				}
				return []byte(windows), nil
			}}
			report, err := mac.prepareWindows(t.Context())
			if err != nil || report.WouldAbort || report.WouldMask || len(report.Flagged) != 0 {
				t.Fatalf("system UI flagged: %+v, %v", report, err)
			}
			windows = "[" + systemUI + "," + strings.Replace(notificationPanel, "Notification Center", owner, 1) + "]"
			report, err = mac.prepareWindows(t.Context())
			want := flaggedWindow{Owner: owner, Layer: 25, Bounds: geometry{X: 900, Y: 40, Width: 300, Height: 400},
				Reason: "Notification Center visible"}
			if err == nil || !report.WouldAbort || report.WouldMask || len(report.Flagged) != 1 || report.Flagged[0] != want {
				t.Fatalf("Notification Center panel: %+v, %v", report, err)
			}
		})
	}
}

func TestRawCaptureWhenNotificationCenterAppears(t *testing.T) {
	t.Setenv(noPrivacyMaskEnv, "1")
	var screenshot bytes.Buffer
	if err := jpeg.Encode(&screenshot, image.NewGray(image.Rect(0, 0, 640, 400)), nil); err != nil {
		t.Fatal(err)
	}
	windows := finderWindows
	mac := &desktop{
		backend: &fakeMac{jpeg: screenshot.Bytes(), legacy: true},
		runJXA: func(_ context.Context, script string) ([]byte, error) {
			if script == displaySize {
				// A legacy helper can still deliver frames if the display metadata query fails.
				return nil, fmt.Errorf("display metadata unavailable")
			}
			return []byte(windows), nil
		},
	}
	for _, visible := range []string{
		finderWindows,
		"[" + finderWindow + "," + notificationPanel + "]",
		"unavailable",
	} {
		windows = visible
		frame, _, err := mac.capture(t.Context())
		if err != nil || !bytes.Equal(frame, screenshot.Bytes()) {
			t.Fatalf("raw capture with %s: %d bytes, %v", windows, len(frame), err)
		}
	}
}

func TestPrivacyStartup(t *testing.T) {
	const trusted = `
		{"owner":"Google Chrome","pid":42,"layer":0,"bounds":{"width_points":100,"height_points":100}},
		{"owner":"Mac Tools","pid":54,"helper":true,"layer":0,"bounds":{"width_points":100,"height_points":100}},
		{"owner":"TextEdit","pid":55,"layer":0,"bounds":{"width_points":100,"height_points":100}},
		{"owner":"NotificationCenter","pid":56,"layer":0,"bounds":{"width_points":100,"height_points":100}}`
	const blocked = `,{"owner":"Google Chrome","pid":43,"layer":0,"bounds":{"width_points":100,"height_points":100}},
		{"owner":"Password Manager","title":"private document","pid":99,"layer":0,"bounds":{"width_points":100,"height_points":100}}`

	for _, tc := range []struct {
		name    string
		after   string
		wantErr string
	}{
		{name: "hidden after first poll", after: trusted},
		{name: "still visible", after: trusted + blocked, wantErr: "Google Chrome, Password Manager"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			queries, hides := 0, 0
			var hideAttemptedAt time.Time
			mac := &desktop{privacy: windowPrivacy{chromePID: 42}}
			mac.runJXA = func(_ context.Context, script string) ([]byte, error) {
				switch {
				case strings.HasSuffix(script, onScreenWindows):
					queries++
					if queries <= 2 {
						return []byte("[" + trusted + blocked + "]"), nil
					}
					return []byte("[" + tc.after + "]"), nil
				case strings.HasPrefix(script, "const pids = [43,99];"):
					hides++
					hideAttemptedAt = time.Now()
					return nil, nil
				default:
					return nil, fmt.Errorf("unexpected query")
				}
			}
			report, err := mac.prepareWindows(t.Context())
			if tc.wantErr == "" {
				if err != nil || len(mac.privacy.masks) != 0 || report.Verdict != "WOULD STREAM" || len(report.AfterHide) != 4 {
					t.Fatalf("startup: report %+v, masks %v, error %v", report, mac.privacy.masks, err)
				}
			} else if err == nil || report.Verdict != "WOULD REFUSE" || len(report.AfterHide) != 6 ||
				report.Reason != "live screen sharing blocked by on-screen windows owned by "+tc.wantErr ||
				report.Reason != err.Error() {
				t.Fatalf("startup: report %+v, error %v", report, err)
			}
			initial := report.Windows
			if len(initial) != 6 || !initial[0].AllowListed || !initial[1].AllowListed || !initial[2].AllowListed ||
				!initial[3].AllowListed || initial[3].WouldMask || initial[4].AllowListed || !initial[4].WouldHide ||
				initial[5].Owner != "Password Manager" || !initial[5].WouldHide || initial[5].WouldMask {
				t.Fatalf("initial report: %+v", initial)
			}
			data, err := json.Marshal(report)
			if err != nil || bytes.Contains(data, []byte("private document")) || bytes.Contains(data, []byte(`"pid"`)) ||
				bytes.Contains(data, []byte(`"title"`)) {
				t.Fatalf("JSON report: %s, error %v", data, err)
			}
			if queries < 3 || hides != 1 {
				t.Fatalf("queries %d, hide attempts %d", queries, hides)
			}
			if elapsed := time.Since(hideAttemptedAt); tc.wantErr != "" && elapsed < 2*time.Second {
				t.Fatalf("refused before allowing two seconds for windows to hide: %v", elapsed)
			}
		})
	}
}

func TestPrivacyFrameMasks(t *testing.T) {
	const banner = `[{"owner":"NotificationCenter","pid":99,"layer":0,
		"bounds":{"x_points":112,"y_points":108,"width_points":200,"height_points":160}}]`
	const overlay = `[{"owner":"Other App","pid":80,"layer":5,
		"bounds":{"x_points":-30,"y_points":408,"width_points":100,"height_points":160}}]`
	const blocked = `[{"owner":"Other App","pid":80,"layer":0,
		"bounds":{"width_points":100,"height_points":100}}]`
	for _, width := range []int{640, 2560} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			var screenshot bytes.Buffer
			white := image.NewRGBA(image.Rect(0, 0, width, width*5/8))
			draw.Draw(white, white.Bounds(), image.White, image.Point{}, draw.Src)
			if err := jpeg.Encode(&screenshot, white, nil); err != nil {
				t.Fatal(err)
			}
			snapshots := []string{finderWindows, finderWindows, banner, banner, overlay, overlay, blocked}
			mac := &desktop{backend: &fakeMac{jpeg: screenshot.Bytes()}}
			mac.runJXA = func(_ context.Context, script string) ([]byte, error) {
				if !strings.HasSuffix(script, onScreenWindows) || len(snapshots) == 0 {
					t.Fatal("unexpected window list query")
				}
				data := snapshots[0]
				snapshots = snapshots[1:]
				return []byte(data), nil
			}
			if _, err := mac.prepareWindows(t.Context()); err != nil {
				t.Fatal(err)
			}
			for i := range 2 {
				mac.privacy.checked = time.Time{}
				data, screen, err := mac.capture(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				frame, err := jpeg.Decode(bytes.NewReader(data))
				if err != nil {
					t.Fatal(err)
				}
				at := func(x, y int) uint8 {
					pixel := frame.At(x*screen.pixelsX/1440, y*screen.pixelsY/900)
					return color.GrayModel.Convert(pixel).(color.Gray).Y
				}
				if at(200, 150) < 247 || at(700, 600) < 247 {
					t.Fatalf("frame %d: notification banner and the rest of the display should stay visible", i)
				}
				if i == 1 && at(10, 450) > 8 {
					t.Fatal("the overlay should be black where it overlaps the display")
				}
			}
			mac.privacy.checked = time.Time{}
			if data, _, err := mac.capture(t.Context()); err == nil || data != nil || !strings.Contains(err.Error(), "Other App") {
				t.Fatalf("captured a frame with a blocked owner: %v", err)
			}
		})
	}
}

func TestPrivacyKeepsChromeVisibleUnderFullDisplayNotification(t *testing.T) {
	const windows = `[
		{"owner":"NotificationCenter","pid":99,"layer":25,"bounds":{"width_points":1920,"height_points":1080}},
		{"owner":"Google Chrome","pid":42,"layer":0,"bounds":{"x_points":110,"y_points":80,"width_points":1000,"height_points":680}}
	]`
	var screenshot bytes.Buffer
	frame := image.NewRGBA(image.Rect(0, 0, 960, 540))
	draw.Draw(frame, frame.Bounds(), image.White, image.Point{}, draw.Src)
	if err := jpeg.Encode(&screenshot, frame, nil); err != nil {
		t.Fatal(err)
	}
	mac := &desktop{backend: &fakeMac{jpeg: screenshot.Bytes(), legacy: true}, privacy: windowPrivacy{chromePID: 42}}
	mac.runJXA = func(_ context.Context, script string) ([]byte, error) {
		switch {
		case strings.HasSuffix(script, onScreenWindows):
			return []byte(windows), nil
		case script == displaySize:
			return []byte(`{"width_points":1920,"height_points":1080}`), nil
		default:
			t.Fatalf("unexpected AppKit query: %s", script)
			return nil, nil
		}
	}
	report, err := mac.prepareWindows(t.Context())
	if err != nil || report.Verdict != "WOULD STREAM" || report.Windows[0].WouldMask {
		t.Fatalf("preflight: %+v, %v", report, err)
	}
	data, _, err := mac.capture(t.Context())
	if err != nil || !bytes.Equal(data, screenshot.Bytes()) {
		t.Fatalf("expected the original frame with Chrome visible, got %d bytes, error %v", len(data), err)
	}
}

func TestDesktopMaskCoverage(t *testing.T) {
	screen := geometry{Width: 1920, Height: 1080}
	pixels := image.Rect(0, 0, 960, 540)
	left := []geometry{{Width: 960, Height: 1080}}
	right := []geometry{{X: 960, Width: 800, Height: 1080}}
	if mask := desktopMask(screen, pixels, left, right); mask != nil {
		t.Fatal("expected to skip masks whose combined coverage exceeds 90%")
	}
	if mask := desktopMask(screen, pixels, left, left); mask == nil || mask.AlphaAt(100, 100).A != 255 || mask.AlphaAt(800, 100).A != 0 {
		t.Fatal("expected overlapping samples to cover only the left side")
	}
}

func TestPrivacyWindowListShapes(t *testing.T) {
	for _, tc := range []struct {
		name, data string
		refuse     bool
	}{
		{name: "array", data: finderWindows},
		{name: "single object", data: " \n" + finderWindow + "\n"},
		{name: "no output", refuse: true},
		{name: "null", data: "null", refuse: true},
		{name: "empty array", data: "[]", refuse: true},
		{name: "bad shape", data: `{"windows":[]}`, refuse: true},
		{name: "bad JSON", data: "undefined", refuse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mac := &desktop{runJXA: func(context.Context, string) ([]byte, error) { return []byte(tc.data), nil }}
			report, err := mac.prepareWindows(t.Context())
			if tc.refuse {
				if err == nil || report.Verdict != "WOULD REFUSE" || report.Windows == nil || len(report.Windows) != 0 ||
					!strings.Contains(report.Reason, "could not verify on-screen window") {
					t.Fatalf("preflight should refuse %q, got %+v, %v", tc.data, report, err)
				}
				return
			}
			want := privacyWindow{Owner: "Finder", Layer: 0, Bounds: geometry{Width: 100, Height: 100}, AllowListed: true}
			if err != nil || report.Verdict != "WOULD STREAM" || report.Reason == "" || len(report.AfterHide) != 0 ||
				len(report.Windows) != 1 || report.Windows[0] != want {
				t.Fatalf("preflight should accept %q, got %+v, %v", tc.data, report, err)
			}
		})
	}
}

func TestPrivacyRefusesPasswordManagers(t *testing.T) {
	const passwords = `[
		{"owner":"1Password","pid":91,"layer":3,"bounds":{"width_points":100,"height_points":100}},
		{"owner":"Passwords","pid":92,"layer":0,"bounds":{"width_points":100,"height_points":100}},
		{"owner":"Keychain Access","pid":93,"layer":8,"bounds":{"width_points":100,"height_points":100}}]`
	const want = "live screen sharing blocked by on-screen windows owned by 1Password, Keychain Access, Passwords"
	mac := &desktop{backend: &fakeMac{}, runJXA: func(_ context.Context, script string) ([]byte, error) {
		if !strings.HasSuffix(script, onScreenWindows) {
			t.Fatal("expected a window list query")
		}
		return []byte(passwords), nil
	}}
	report, err := mac.prepareWindows(t.Context())
	if err == nil || err.Error() != want || report.Verdict != "WOULD REFUSE" || report.Reason != want ||
		len(report.AfterHide) != 0 || len(report.Windows) != 3 || report.Windows[0].Owner != "1Password" ||
		report.Windows[0].Layer != 3 {
		t.Fatalf("preflight: %+v, %v", report, err)
	}
	for _, w := range report.Windows {
		if w.AllowListed || w.WouldHide || w.WouldMask {
			t.Fatalf("deny-listed window: %+v", w)
		}
	}
	if data, _, err := mac.capture(t.Context()); data != nil || err == nil || err.Error() != want {
		t.Fatalf("capture: got %d bytes, error %v", len(data), err)
	}
}
