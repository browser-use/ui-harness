#!/bin/sh
set -eu

if [ "$#" -ne 1 ]; then
    printf 'Usage: %s <output-directory>\n' "$0" >&2
    exit 2
fi
root=$(CDPATH= cd -- "$(dirname "$0")" && pwd)
exec python3 "$root/live-demo.py" check "$1"
