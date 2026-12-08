#!/bin/sh
# Fails if the tree names deployment-specific hosts or accounts.
# The pattern lives outside the repo: CI passes it from the STANDALONE_PATTERN repository variable.

pattern=${STANDALONE_PATTERN:-}
if [ -z "$pattern" ]; then
    printf "%s\n" "Standalone check skipped: STANDALONE_PATTERN is not set."
    exit 0
fi

if git -C "$(dirname "$0")/.." grep --no-color -nIE -e "$pattern" -- .; then
    printf "%s\n" "Standalone check failed: deployment-specific references found." >&2
    exit 1
else
    status=$?
    if [ "$status" -ne 1 ]; then
        exit "$status"
    fi
fi

printf "%s\n" "Standalone check passed: no deployment-specific references found."
