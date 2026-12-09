package main

/*
#include "native.h"
*/
import "C"

import (
	"os"
	"slices"
	"strings"
)

// agentCursor is on when the MCP server asked for the visible agent cursor: BH_AGENT_CURSOR=1 in its environment,
// which the ui-harness relay passes to this app as --agent-cursor.
var agentCursor = slices.Contains(os.Args[1:], "--agent-cursor") || enabled(os.Getenv("BH_AGENT_CURSOR"))

func enabled(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// cursorMove shows the agent cursor at a global point and returns once it has arrived there.
func cursorMove(x, y float64) {
	if agentCursor {
		C.cu_cursor_move(C.double(x), C.double(y))
	}
}

func cursorClick(x, y float64) {
	if agentCursor {
		C.cu_cursor_click(C.double(x), C.double(y))
	}
}

func cursorDrag(x, y, toX, toY float64) {
	if agentCursor {
		C.cu_cursor_drag(C.double(x), C.double(y), C.double(toX), C.double(toY))
	}
}

// cursorAtElement points the agent cursor at an accessibility element's center, when it has one.
func cursorAtElement(pid int32, index C.int) (float64, float64, bool) {
	if !agentCursor {
		return 0, 0, false
	}
	var x, y C.double
	if C.cu_element_position(C.int(pid), index, &x, &y) == 0 {
		return 0, 0, false
	}
	cursorMove(float64(x), float64(y))
	return float64(x), float64(y), true
}
