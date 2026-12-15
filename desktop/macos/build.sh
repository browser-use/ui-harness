#!/bin/sh
set -eu

unlock_signing_keychain() (
    set +a +x
    unset unlock_command
    # security -i accepts double-quoted fields with backslash escapes.
    unlock_command=$(/usr/bin/perl -e '
        my ($keychain) = @ARGV;
        my $password = do { local $/; <STDIN> // "" };
        $password =~ s/\n+\z//;
        for ($password, $keychain) {
            exit 1 if /[\n\0]/;
            s/([\\"])/\\$1/g;
        }
        my $command = qq{unlock-keychain -p "$password" "$keychain"};
        exit 1 if length($command) > 4094;
        print $command;
    ' "$1" < "$2") || {
        echo "Could not read a single-line signing keychain password" >&2
        exit 1
    }
    printf '%s\n' "$unlock_command" | /usr/bin/security -i
)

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
        unlock_signing_keychain "$keychain" "$signing/keychain-password"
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
