package live

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"strings"
	"testing"
	"time"
)

const finderWindow = `{"owner":"Finder","pid":12,"layer":0,"bounds":{"width_points":100,"height_points":100}}`
const finderWindows = `[` + finderWindow + `]`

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
			err := mac.prepareWindows(t.Context())
			if tc.wantErr == "" {
				if err != nil || len(mac.privacy.masks) != 1 {
					t.Fatalf("startup: masks %v, error %v", mac.privacy.masks, err)
				}
			} else if err == nil || err.Error() != "live screen sharing blocked by on-screen windows owned by "+tc.wantErr {
				t.Fatalf("startup: %v", err)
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
			if err := mac.prepareWindows(t.Context()); err != nil {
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
				if at(200, 150) > 8 || at(700, 600) < 247 {
					t.Fatalf("frame %d: banner should be black and the rest of the display white", i)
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
			err := mac.prepareWindows(t.Context())
			if tc.refuse && (err == nil || !strings.Contains(err.Error(), "could not verify on-screen window")) {
				t.Fatalf("preflight should refuse %q, got %v", tc.data, err)
			}
			if !tc.refuse && err != nil {
				t.Fatalf("preflight should accept %q, got %v", tc.data, err)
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
	if err := mac.prepareWindows(t.Context()); err == nil || err.Error() != want {
		t.Fatalf("preflight: %v", err)
	}
	if data, _, err := mac.capture(t.Context()); data != nil || err == nil || err.Error() != want {
		t.Fatalf("capture: got %d bytes, error %v", len(data), err)
	}
}
