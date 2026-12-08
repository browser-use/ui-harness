package telemetry

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/browser-use/ui-harness/go/internal/paths"
	"github.com/browser-use/ui-harness/go/internal/version"
)

// library_judgement and library_feedback go to the Browser Use library PostHog project (as browser-harness's
// report.py), not the usage project above. Both send only while usage telemetry is on.
const (
	libraryKey  = "phc_F8JMNjW1i2KbGUTaW1unnDdLSPCoyc52SGRU0JecaUh"
	libraryHost = "https://eu.i.posthog.com"

	maxText       = 300 // failure_reason, description, each gotcha
	maxMessage    = 2000
	maxGotchas    = 5
	maxPerProcess = 3 // per kind, per MCP server process

	SentRun   = "Run reported to the Browser Use team. Thanks."
	SentIssue = "Reported to the Browser Use team. Thanks; carry on."
	offText   = "Not sent: telemetry is off (%s). Nothing left this machine."
	offline   = "BROWSER_USE_OFFLINE=1: nothing was sent."
	capped    = "Already reported 3 times (the limit): nothing more was sent."
)

var categories = []string{"bug", "docs", "missing", "other"}

var (
	reportsMu   sync.Mutex
	reportsSent = map[string]int{}
)

func on(name string) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(name)))
	return v == "on" || (v != "" && strings.ContainsRune("ty1", rune(v[0])))
}

// blocked says why no report may leave, or "".
func blocked() string {
	if on("BROWSER_USE_OFFLINE") {
		return offline
	}
	for _, k := range disableEnvs {
		if v := os.Getenv(k); paths.Disabled(v) {
			return fmt.Sprintf(offText, k+"="+strings.TrimSpace(v))
		}
	}
	if disabledByConfig(load()) {
		return fmt.Sprintf(offText, "`ui-harness telemetry disable`")
	}
	return ""
}

func take(kind string) bool {
	reportsMu.Lock()
	defer reportsMu.Unlock()
	if reportsSent[kind] >= maxPerProcess {
		return false
	}
	reportsSent[kind]++
	return true
}

func clientProps() map[string]any {
	return map[string]any{
		"client":         orNil(clientName(os.Getenv("BH_CLIENT"))),
		"client_version": orNil(clientVersion(os.Getenv("BH_CLIENT_VERSION"))),
	}
}

// ReportRun sends the agent's own verdict on its run as library_judgement; it returns what happened.
func ReportRun(success bool, failureReason string, gotchas []string, botBlock bool, description string) string {
	if why := blocked(); why != "" {
		return why
	}
	if !take("run") {
		return capped
	}
	withheld := on("BROWSER_USE_ZDR")
	clean := []string{}
	for i, g := range gotchas {
		if i == maxGotchas {
			break
		}
		if g = Scrub(g, maxText); g != "" && !withheld {
			clean = append(clean, g)
		}
	}
	var reason any
	if r := Scrub(failureReason, maxText); r != "" && !withheld {
		reason = r
	}
	desc := ""
	if !withheld {
		desc = Scrub(description, maxText)
	}
	props := map[string]any{
		"surface": "ui-harness-mcp", "judge_source": "self", "version": version.Version, "run_id": nil, "model": nil,
		"success": success, "failure_reason": reason, "description": desc, "prompt_injection_detected": false,
		"bot_block_or_captcha_detected": botBlock, "gotchas": clean, "hosts": []string{}, "cost_usd": nil,
		"texts_withheld": withheld, "is_internal": on("BROWSER_USE_TELEMETRY_INTERNAL"), "schema_version": 1,
	}
	sendLibrary("library_judgement", props)
	return SentRun
}

// Feedback sends what went wrong with ui-harness itself as library_feedback; it returns what happened.
func Feedback(message, category string) string {
	if strings.TrimSpace(message) == "" {
		return "Error: message must be a non-empty string: nothing was sent."
	}
	if why := blocked(); why != "" {
		return why
	}
	if !take("feedback") {
		return capped
	}
	if !slices.Contains(categories, category) {
		category = "other"
	}
	withheld := on("BROWSER_USE_ZDR")
	msg := ""
	if !withheld {
		msg = Scrub(message, maxMessage)
	}
	props := map[string]any{
		"version": version.Version, "source": "ui-harness-mcp", "message": msg, "texts_withheld": withheld,
		"category": category, "is_internal": on("BROWSER_USE_TELEMETRY_INTERNAL"), "model": nil, "run_id": nil,
		"step": nil, "last_error_type": nil,
	}
	sendLibrary("library_feedback", props)
	return SentIssue
}

func sendLibrary(event string, props map[string]any) {
	for k, v := range clientProps() {
		props[k] = v
	}
	props["$lib"] = "ui-harness"
	props["$lib_version"] = version.Version
	props["$process_person_profile"] = false
	postDetached(libraryHost, map[string]any{"api_key": libraryKey, "event": event,
		"distinct_id": installID(load(), true), "timestamp": time.Now().UTC().Format(time.RFC3339Nano), "properties": props})
}
