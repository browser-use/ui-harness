#!/bin/sh
set -eu

bundle_id=${MAC_TOOLS_BUNDLE_ID:-local.ui-harness.mac-tools}
case $bundle_id in
    *[!a-zA-Z0-9.-]*) echo "Invalid MAC_TOOLS_BUNDLE_ID" >&2; exit 1 ;;
esac
requirement=
if [ -n "${MAC_TOOLS_REQUIREMENTS_FROM:-}" ]; then
    signature=$(/usr/bin/codesign -d -r- -- "$MAC_TOOLS_REQUIREMENTS_FROM" 2>&1) || {
        printf '%s\n' "$signature" >&2
        exit 1
    }
    requirement=$(printf '%s\n' "$signature" | sed -n 's/^\(# \)\{0,1\}designated => *//p')
    if [ -z "$requirement" ]; then
        echo "No designated requirement found in MAC_TOOLS_REQUIREMENTS_FROM" >&2
        exit 1
    fi
fi

cd "$(dirname "$0")"
app="$PWD/UI Harness Mac Tools.app"
mkdir -p "$app/Contents/MacOS"
cat > "$app/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>CFBundleDisplayName</key><string>UI Harness Mac Tools</string>
<key>CFBundleName</key><string>UI Harness Mac Tools</string>
<key>CFBundleIdentifier</key><string>$bundle_id</string>
<key>CFBundleExecutable</key><string>ui-harness-mac-tools</string>
<key>CFBundlePackageType</key><string>APPL</string>
<key>CFBundleVersion</key><string>1</string>
<key>CFBundleShortVersionString</key><string>0.2.0</string>
<key>LSUIElement</key><true/>
<key>LSMinimumSystemVersion</key><string>14.0</string>
<key>NSMicrophoneUsageDescription</key><string>Stream your microphone to the model during a live session.</string>
<key>NSScreenCaptureUsageDescription</key><string>Capture the window requested by Codex.</string>
</dict></plist>
PLIST
go build -trimpath -o "$app/Contents/MacOS/ui-harness-mac-tools" .
set --
if [ -n "$requirement" ]; then
    set -- --requirements "=designated => $requirement"
fi
if [ -n "${CODE_SIGN_IDENTITY:-}" ]; then
    /usr/bin/codesign --force --sign "$CODE_SIGN_IDENTITY" "$@" "$app"
else
    signing="$HOME/Library/Application Support/UI Harness Mac Tools/signing"
    keychain="$HOME/Library/Keychains/ui-harness-mac-tools-signing.keychain-db"
    if [ -f "$keychain" ]; then
        identity=$(cat "$signing/certificate-sha1")
        /usr/bin/security unlock-keychain -p "$(cat "$signing/keychain-password")" "$keychain"
        trap '/usr/bin/security lock-keychain "$keychain" >/dev/null 2>&1 || :' EXIT
        if [ -z "$requirement" ]; then
            set -- --requirements "$signing/requirements"
        fi
        /usr/bin/codesign --force --sign "$identity" --keychain "$keychain" \
            --timestamp=none "$@" "$app"
    else
        /usr/bin/codesign --force --sign - "$@" "$app"
    fi
fi
set --
if [ -n "$requirement" ]; then
    set -- --test-requirement "=$requirement"
fi
/usr/bin/codesign --verify --strict "$@" "$app"
