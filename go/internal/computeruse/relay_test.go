//go:build unix

package computeruse

import (
	"encoding/xml"
	"strings"
	"testing"
)

func TestPlistIsValidXMLAndEscapesPaths(t *testing.T) {
	b := plist("local.ui-harness.mac-tools.session.x", "/a/UI Harness Mac Tools.app/Contents/MacOS/ui-harness-mac-tools", "/t/in&put", "/t/out<put", "/t/err", false)
	var v struct{}
	if err := xml.Unmarshal(b, &v); err != nil {
		t.Fatalf("plist is not XML: %v\n%s", err, b)
	}
	for _, want := range []string{"<string>Aqua</string>", "/t/in&amp;put", "/t/out&lt;put", "<key>ExitTimeOut</key><integer>2</integer>", "UI Harness Mac Tools.app"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("plist lacks %q:\n%s", want, b)
		}
	}
}

func TestPlistPassesAgentCursor(t *testing.T) {
	const flag = "<string>--agent-cursor</string>"
	if b := plist("l", "/s", "/i", "/o", "/e", false); strings.Contains(string(b), flag) {
		t.Fatalf("cursor off but plist has %s:\n%s", flag, b)
	}
	if b := plist("l", "/s", "/i", "/o", "/e", true); !strings.Contains(string(b), "<string>/s</string>"+flag+"</array>") {
		t.Fatalf("cursor on but plist lacks %s after the program:\n%s", flag, b)
	}
}

func TestRelayRejectsMissingApp(t *testing.T) {
	started := false
	err := relay(t.TempDir()+"/Missing.app", t.TempDir(), "x", func(string) error { started = true; return nil })
	if err == nil || started || !strings.Contains(err.Error(), "build.sh") {
		t.Fatalf("got %v started=%v", err, started)
	}
}

func TestCommandForApp(t *testing.T) {
	name, args, err := command("/Users/x/desktop/macos/UI Harness Mac Tools.app")
	if err != nil || len(args) != 2 || args[0] != "__mac-tools-stdio" || args[1] != "/Users/x/desktop/macos/UI Harness Mac Tools.app" || name == "" {
		t.Fatalf("app: %q %q %v", name, args, err)
	}
	name, args, err = command("/opt/mac-tools")
	if err != nil || name != "/opt/mac-tools" || len(args) != 0 {
		t.Fatalf("executable: %q %q %v", name, args, err)
	}
	if _, _, err = command("relative.app"); err == nil {
		t.Fatal("relative path accepted")
	}
}

func TestCommandExplainsRemovedLauncher(t *testing.T) {
	_, _, err := command(t.TempDir() + "/mac-tools-stdio")
	if err == nil || !strings.Contains(err.Error(), "UI Harness Mac Tools.app") {
		t.Fatalf("got %v", err)
	}
}
