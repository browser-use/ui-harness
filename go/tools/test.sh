#!/bin/sh
# Tests always run with the race detector and with the Go version of go.mod.
# The real-browser tests in internal/e2e run against BH_TEST_CDP_URL. In CI
# (CI=true, set by GitHub Actions) this script starts a headless Chrome for them;
# elsewhere it never launches a browser, so set BH_TEST_CDP_URL to run them locally.
set -eu
module=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
export GOTOOLCHAIN=go1.26.11 GORACE=atexit_sleep_ms=0
cd "$module"
if [ -z "${BH_TEST_CDP_URL:-}" ] && [ "${CI:-}" = true ]; then
	chrome=$(command -v google-chrome || command -v chromium || command -v chromium-browser || true)
	if [ -n "$chrome" ]; then
		profile=$(mktemp -d)
		port=$(( 20000 + $$ % 20000 ))
		"$chrome" --headless=new --no-sandbox --remote-debugging-address=127.0.0.1 --remote-debugging-port="$port" \
			--user-data-dir="$profile" about:blank >/dev/null 2>&1 &
		chrome_pid=$!
		# Chrome helpers outlive the main process briefly; cleanup must never fail the run.
		trap 'status=$?; set +e; kill "$chrome_pid" 2>/dev/null; wait "$chrome_pid" 2>/dev/null; sleep 1; rm -rf "$profile" 2>/dev/null; exit "$status"' EXIT
		trap 'exit 129' HUP
		trap 'exit 130' INT
		trap 'exit 143' TERM
		export BH_TEST_CDP_URL="http://127.0.0.1:$port"
	else
		echo "no Chrome found: CI must run the real-browser tests" >&2
		exit 1
	fi
elif [ -z "${BH_TEST_CDP_URL:-}" ]; then
	echo "BH_TEST_CDP_URL not set: skipping real-browser tests" >&2
fi
go vet -mod=readonly ./...
go test -mod=readonly -race -count=1 -parallel=8 -timeout=5m ./...
