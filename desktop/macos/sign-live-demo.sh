#!/bin/sh
set -eu
set +x

fail() {
    printf '%s\n' "$*" >&2
    exit 1
}

bundle_id=local.ui-harness.mac-tools
[ "$#" -eq 1 ] || fail "Usage: $0 '/absolute/path/UI Harness Mac Tools.app'"
case ${1%/} in
    /*/'UI Harness Mac Tools.app') app=$(CDPATH='' cd -P -- "$1" && pwd) ;;
    *) fail 'Set BH_COMPUTER_USE_COMMAND to the absolute path of the rebuilt UI Harness Mac Tools.app.' ;;
esac
case $app in
    */'UI Harness Mac Tools.app') ;;
    *) fail "The configured Mac Tools app resolves to an unexpected bundle: $app" ;;
esac
plist="$app/Contents/Info.plist"
[ "$(/usr/libexec/PlistBuddy -c 'Print CFBundleIdentifier' "$plist")" = "$bundle_id" ] ||
    fail "The Mac Tools demo requires bundle ID $bundle_id."
executable=$(/usr/libexec/PlistBuddy -c 'Print CFBundleExecutable' "$plist")
if [ "$executable" != ui-harness-mac-tools ] || [ ! -x "$app/Contents/MacOS/$executable" ]; then
    fail 'Build the current Mac Tools helper with desktop/macos/build.sh first.'
fi
signature=$(/usr/bin/codesign -dv -- "$app" 2>&1) || :
case $signature in
    *'Authority=Developer ID Application:'*|*'Authority=Apple Distribution:'*)
        fail 'Point BH_COMPUTER_USE_COMMAND to a local build of the Mac Tools demo helper.' ;;
esac

umask 077
label='UIH Mac Tools Local Signing'
signing="$HOME/Library/Application Support/UI Harness Mac Tools/live-demo-signing"
keychain="$HOME/Library/Keychains/ui-harness-live-demo-signing.keychain-db"
password_file="$signing/keychain-password"
mkdir -p "$signing"
work=
created=0
unlocked=0
cleanup() {
    if [ "$created" = 1 ]; then
        /usr/bin/security delete-keychain "$keychain" >/dev/null 2>&1 || :
    elif [ "$unlocked" = 1 ]; then
        /usr/bin/security lock-keychain "$keychain" >/dev/null 2>&1 || :
    fi
    if [ -n "$work" ]; then
        rm -rf "$work"
    fi
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

if [ ! -f "$keychain" ]; then
    work=$(mktemp -d "$signing/setup.XXXXXX")
    /usr/bin/openssl rand -hex 32 >"$work/password"
    password=$(cat "$work/password")
    cat >"$work/openssl.cnf" <<EOF
[req]
distinguished_name = subject
prompt = no
x509_extensions = extensions
[subject]
CN = $label
[extensions]
basicConstraints = critical,CA:FALSE
keyUsage = critical,digitalSignature
extendedKeyUsage = critical,codeSigning
EOF
    /usr/bin/openssl req -new -x509 -newkey rsa:3072 -nodes -sha256 -days 3650 \
        -config "$work/openssl.cnf" -keyout "$work/key.pem" -out "$work/cert.pem"
    /usr/bin/openssl pkcs12 -export -inkey "$work/key.pem" -in "$work/cert.pem" \
        -name "$label" -passout "file:$work/password" -out "$work/identity.p12"
    /usr/bin/security create-keychain -p "$password" "$keychain"
    created=1
    /usr/bin/security unlock-keychain -p "$password" "$keychain"
    unlocked=1
    /usr/bin/security import "$work/identity.p12" -f pkcs12 -k "$keychain" \
        -P "$password" -T /usr/bin/codesign
    /usr/bin/security set-key-partition-list -S apple-tool:,apple: -s -k "$password" "$keychain" >/dev/null
    mv "$work/password" "$password_file"
    created=0
else
    [ -r "$password_file" ] || fail "Missing demo keychain password: $password_file"
    password=$(cat "$password_file")
    /usr/bin/security unlock-keychain -p "$password" "$keychain"
    unlocked=1
fi
unset password

find_identity() {
    /usr/bin/security find-identity "$@" -p codesigning "$keychain" |
        awk -v label="\"$label\"" 'length($2) == 40 && $2 ~ /^[0-9a-fA-F]+$/ && index($0, label) {
            print tolower($2)
        }'
}
identity=$(find_identity -v)
if [ -z "$identity" ]; then
    [ -n "$(find_identity)" ] || fail "No $label identity in $keychain."
    [ -n "$work" ] || work=$(mktemp -d "$signing/setup.XXXXXX")
    /usr/bin/security find-certificate -c "$label" -p "$keychain" >"$work/cert.pem"
    /usr/bin/security add-trusted-cert -r trustRoot -p codeSign -k "$keychain" "$work/cert.pem"
    identity=$(find_identity -v)
fi
case $identity in
    ''|*[!0-9a-f]*) fail "Expected one valid $label identity in $keychain." ;;
esac

requirement="identifier \"$bundle_id\" and certificate leaf = H\"$identity\""
expected=$(printf '%s' "$requirement" | tr '[:upper:]' '[:lower:]')
designated_requirement() {
    /usr/bin/codesign -d -r- -- "$app" 2>&1 |
        sed -n 's/^\(# \)\{0,1\}designated => *//p' |
        tr '[:upper:]' '[:lower:]'
}

if [ "$(designated_requirement)" != "$expected" ] ||
    ! /usr/bin/codesign --verify --deep --strict -- "$app" 2>/dev/null; then
    # Sign nested binaries and bundles depth-first. Signing the outer app signs its main executable.
    find -d "$app/Contents" \( -type f -o -type d \) -exec sh -ec '
        identity=$1 keychain=$2 main=$3
        shift 3
        for item do
            [ "$item" != "$main" ] || continue
            if [ -f "$item" ]; then
                case $(/usr/bin/file -b "$item") in
                    *Mach-O*) ;;
                    *) continue ;;
                esac
            else
                case $item in
                    *.app|*.framework|*.xpc|*.appex|*.bundle|*.plugin) ;;
                    *) continue ;;
                esac
            fi
            /usr/bin/codesign --force --sign "$identity" --keychain "$keychain" --timestamp=none -- "$item"
        done
    ' sh "$identity" "$keychain" "$app/Contents/MacOS/$executable" {} +
    /usr/bin/codesign --force --sign "$identity" --keychain "$keychain" \
        --identifier "$bundle_id" --timestamp=none --requirements "=designated => $requirement" -- "$app"
fi
/usr/bin/codesign --verify --deep --strict -- "$app"
[ "$(designated_requirement)" = "$expected" ] ||
    fail 'The signed Mac Tools app has an unexpected designated requirement.'
/usr/bin/codesign -d -r- -- "$app"
