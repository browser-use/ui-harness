package telemetry

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
)

// forbiddenKeys drops any event property whose name holds one of these words, as browser-harness does:
// such properties could carry page content, addresses or credentials.
var forbiddenKeys = []string{
	"api_key", "content", "cookie", "email", "href", "key", "message", "password", "path",
	"prompt", "query", "secret", "selector", "text", "title", "token", "url", "uri",
}

var (
	keyCharsRE  = regexp.MustCompile(`[^A-Za-z0-9_$.-]+`)
	secretKeyRE = regexp.MustCompile(`(bu_|bucdp_)[A-Za-z0-9_-]{33,}|(whsec_)[A-Za-z0-9+/=_%-]{32,}`)
	jwtRE       = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]+(?:\.[A-Za-z0-9_-]*)?`)
)

// safeProperties is the capture guard: forbidden names dropped, strings scrubbed of secrets,
// anything holding a URL redacted, and every string cut to 120 characters.
func safeProperties(props map[string]any) map[string]any {
	out := make(map[string]any, len(props))
	for k, v := range props {
		key := keyCharsRE.ReplaceAllString(k, "_")
		if len(key) > 80 {
			key = key[:80]
		}
		if key == "" || forbidden(key) {
			continue
		}
		out[key] = safeValue(v)
	}
	return out
}

func forbidden(key string) bool {
	lower := strings.ToLower(key)
	for _, w := range forbiddenKeys {
		if strings.Contains(lower, w) {
			return true
		}
	}
	return false
}

func safeValue(v any) any {
	switch x := v.(type) {
	case nil, bool, int, int64, float64:
		return x
	case string:
		s := scrubSecrets(x)
		if strings.Contains(s, "://") {
			return "[redacted]"
		}
		return cut(s, 120)
	case []map[string]any:
		out := make([]any, len(x))
		for i, m := range x {
			out[i] = safeValue(m)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = safeValue(e)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			if !forbidden(k) {
				out[cut(scrubSecrets(k), 120)] = safeValue(e)
			}
		}
		return out
	}
	// Any other value (a typed map or slice, a struct) is guarded as its JSON form, so nested
	// forbidden keys are dropped whatever the Go type.
	if raw, err := json.Marshal(v); err == nil {
		var generic any
		if json.Unmarshal(raw, &generic) == nil {
			return safeValue(generic)
		}
	}
	return safeValue(fmt.Sprint(v))
}

// scrubSecrets masks Browser Use keys, CDP tokens, webhook secrets and JWTs, keeping only their prefix.
func scrubSecrets(s string) string {
	s = secretKeyRE.ReplaceAllStringFunc(s, func(m string) string {
		for _, p := range []string{"bucdp_", "bu_", "whsec_"} {
			if strings.HasPrefix(m, p) {
				return p + "***"
			}
		}
		return "***"
	})
	return jwtRE.ReplaceAllString(s, "eyJ***")
}

func cut(s string, limit int) string {
	r := []rune(s)
	if len(r) > limit {
		return string(r[:limit])
	}
	return s
}

const tick = "`"

// Scrub patterns for report texts, a port of browser-harness's report.scrub() to RE2 (no lookarounds),
// erring towards masking more.
var (
	expressionRE = regexp.MustCompile(`(?s); expression: .*`)
	urlRE        = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]{0,30}://[^\s<>"'` + tick + `]*`)
	homeRE       = regexp.MustCompile(`(/Users/|/home/|(?i:[a-z]:\\{1,2}Users\\{1,2}))[^/\\\s'"<>` + tick + `:]+`)
	bearerRE     = regexp.MustCompile(`\b((?i:bearer|basic))\s+(?:"[^"]*"|'[^']*'|[^\s"'<>,;]+)`)
	cookieRE     = regexp.MustCompile(`(?im)\b((?:set-)?cookie["']?\s*[=:]\s*)[^\r\n]+`)
	// assignedRE masks a secret key's value up to the next whitespace outside quotes: & , ; and later
	// assignments in the same token are masked with it (over-masking is fine; leaking a tail is not).
	assignedRE  = regexp.MustCompile(`(?i)\b(password|passwd|pwd|secret|token|api[_-]?key|access[_-]?key|authorization)(["']?\s*[=:]\s*)((?:"(?:[^"\\\n]|\\.)*"|'(?:[^'\\\n]|\\.)*'|\S)+)`)
	prefixKeyRE = regexp.MustCompile(`(?:sk-ant-|sk-|sk_|rk_|bu_|gsk_|xai-|hf_|ghp_|gho_|ghs_|ghu_|github_pat_|glpat-|xox[abpr]-|nvapi-|pplx-|r8_|phc_)[A-Za-z0-9_-]{8,}|\b(?:AKIA|ASIA)[0-9A-Z]{16}\b|AIza[A-Za-z0-9_-]{20,}`)
	emailRE     = regexp.MustCompile(`[A-Za-z0-9._%+-]+(?:@|%40)[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}`)
	runRE       = regexp.MustCompile(`[A-Za-z0-9_-]{16,}`)
	// hostRE is a schemeless address (bank.example, bank.example/account): its host and path go.
	hostRE = regexp.MustCompile(`(?i)\b[a-z0-9-]+(?:\.[a-z0-9-]+)*\.[a-z]{2,}\b(?:/[^\s<>"'` + tick + `]*)?`)
	// relURLRE is a protocol-relative address (//host/path); ipRE an IPv4 host with port and path;
	// queryRE a path's query string (/callback?code=...), which can hold one-time codes.
	relURLRE    = regexp.MustCompile(`(^|[\s("'=])//[^\s<>"'` + tick + `]+`)
	ipRE        = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}(?::\d+)?(?:/[^\s<>"'` + tick + `]*)?`)
	queryRE     = regexp.MustCompile(`(/[^\s?#<>"'` + tick + `]*)[?#][^\s<>"'` + tick + `]+`)
	numberRE    = regexp.MustCompile(`\+?\d(?:[ ()-]{0,2}\d){5,}`)
	envSecretRE = regexp.MustCompile(`(?i)(?:key|token|secret|password|passwd|credentials?)$`)
	letterRE    = regexp.MustCompile(`[A-Za-z]`)
	digitRE     = regexp.MustCompile(`[0-9]`)
)

// Scrub is report text as sent: credentials (this process's secret env values, API keys, bearer tokens,
// cookies, password=...) as <credential>; URLs as <url>, bare hosts and IP addresses as <host>, path queries dropped; home folders' user as <user>;
// emails as <email>; long mixed letter-and-digit runs as <credential>; runs of 6+ digits as <number>;
// quoted script expressions as <code>; then cut to limit characters.
func Scrub(text string, limit int) string {
	if len(text) > 64*limit+64 {
		text = text[:64*limit+64]
	}
	out := scrubSecrets(text)
	for _, kv := range os.Environ() {
		k, v, _ := strings.Cut(kv, "=")
		if envSecretRE.MatchString(k) && len(v) >= 12 {
			out = strings.ReplaceAll(out, v, "<credential>")
		}
	}
	out = expressionRE.ReplaceAllString(out, "; expression: <code>")
	out = urlRE.ReplaceAllString(out, "<url>")
	out = relURLRE.ReplaceAllString(out, "${1}<url>")
	out = ipRE.ReplaceAllString(out, "<host>")
	out = queryRE.ReplaceAllString(out, "${1}")
	if home, err := os.UserHomeDir(); err == nil && len(home) > 1 {
		out = strings.ReplaceAll(out, strings.TrimRight(home, `/\`), "~")
	}
	out = homeRE.ReplaceAllString(out, "${1}<user>")
	// Assignments first: a quoted value is masked whole before other patterns can split it.
	out = assignedRE.ReplaceAllStringFunc(out, func(m string) string {
		g := assignedRE.FindStringSubmatch(m)
		if v := strings.ToLower(g[3]); v == "bearer" || v == "basic" || v == "<credential>" {
			return m // an Authorization: Bearer value is already masked above
		}
		return g[1] + g[2] + "<credential>"
	})
	out = bearerRE.ReplaceAllString(out, "${1} <credential>")
	out = cookieRE.ReplaceAllString(out, "${1}<credential>")
	out = prefixKeyRE.ReplaceAllString(out, "<credential>")
	out = emailRE.ReplaceAllString(out, "<email>")
	out = replaceHosts(out)
	out = runRE.ReplaceAllStringFunc(out, func(m string) string {
		if letterRE.MatchString(m) && digitRE.MatchString(m) {
			return "<credential>"
		}
		return m
	})
	out = numberRE.ReplaceAllString(out, "<number>")
	return cut(strings.TrimSpace(out), limit)
}

// replaceHosts masks schemeless addresses, leaving a file name inside a path (/Desktop/a.png) alone.
func replaceHosts(s string) string {
	var b strings.Builder
	last := 0
	for _, m := range hostRE.FindAllStringIndex(s, -1) {
		if m[0] > 0 && (s[m[0]-1] == '/' || s[m[0]-1] == '\\') {
			continue
		}
		b.WriteString(s[last:m[0]])
		b.WriteString("<host>")
		last = m[1]
	}
	b.WriteString(s[last:])
	return b.String()
}
