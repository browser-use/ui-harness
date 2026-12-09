package helpers

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/browser-use/ui-harness/go/internal/proc"
)

// wrappers are processes between an agent and the CLI that do not identify the agent.
var wrappers = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true, "fish": true, "ksh": true, "csh": true, "tcsh": true,
	"timeout": true, "env": true, "nice": true, "nohup": true, "xargs": true, "sudo": true, "time": true,
	"stdbuf": true, "ui-harness": true,
}

// AgentID names the agent running this snippet, so each agent keeps its own current tab
// across its snippets. BH_AGENT_ID wins ("none" turns this off); otherwise it is the
// nearest ancestor process that is not a shell or wrapper, e.g. the coding agent itself.
func AgentID() string {
	id, _ := AgentIdentity()
	return id
}

// ClientID names this process to the daemon: the screen lease and tool calls
// belong to it, and end when it exits. The start time guards against PID reuse.
var ClientID = sync.OnceValue(func() string {
	return fmt.Sprintf("pid:%d:%s", os.Getpid(), proc.StartTime(os.Getpid()))
})

// LeaseKey joins this process to the screen lease another process holds
// (BH_SCREEN_LEASE, from screen_lease acquire): a helper the holder starts acts
// within that lease instead of waiting for it.
var LeaseKey = strings.TrimSpace(os.Getenv("BH_SCREEN_LEASE"))

// toolCalls are the tool calls this process registered, by daemon name.
// An MCP server runs one browser tool call at a time.
var toolCalls sync.Map

// SetToolCall tags this process's requests to daemon name with its running tool call (0: none).
func SetToolCall(name string, id int64) {
	if id == 0 {
		toolCalls.Delete(name)
	} else {
		toolCalls.Store(name, id)
	}
}

// sessionAgent makes this process the agent: an MCP server is one worker's session.
var sessionAgent atomic.Bool

// UseSessionAgent makes this process (one MCP session) the agent, unless BH_AGENT_ID names one.
func UseSessionAgent() { sessionAgent.Store(true) }

// AgentIdentity is AgentID plus the agent process's name, when it was detected.
func AgentIdentity() (id, name string) {
	if v := strings.TrimSpace(os.Getenv("BH_AGENT_ID")); v != "" {
		if v == "none" {
			return "", ""
		}
		return "id:" + v, ""
	}
	if sessionAgent.Load() {
		return ClientID(), ""
	}
	pid := os.Getppid()
	for i := 0; i < 32 && pid > 1; i++ { // deep enough for nested shells and wrappers
		name, ppid, start, ok := proc.Info(pid)
		if !ok {
			return "", ""
		}
		if base := strings.TrimPrefix(filepath.Base(name), "-"); !wrappers[base] {
			return fmt.Sprintf("pid:%d:%s", pid, start), base // start time guards against PID reuse
		}
		pid = ppid
	}
	return "", ""
}
