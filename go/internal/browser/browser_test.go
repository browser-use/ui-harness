package browser

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/browser-use/ui-harness/go/internal/cdp"
)

func TestWebSocketURLKeepsQuery(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/json/version" || r.URL.Query().Get("token") != "abc" {
			http.Error(w, "missing or invalid token", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"webSocketDebuggerUrl":"wss://x/devtools/browser/1?token=abc"}`))
	}))
	defer srv.Close()
	for _, base := range []string{srv.URL + "?token=abc", srv.URL + "/?token=abc"} {
		ws, err := WebSocketURL(t.Context(), base, 5*time.Second)
		if err != nil || ws != "wss://x/devtools/browser/1?token=abc" {
			t.Errorf("%s: got %q, %v", base, ws, err)
		}
	}
	if _, err := WebSocketURL(t.Context(), srv.URL, 5*time.Second); err == nil {
		t.Error("a base without the token should fail")
	}
}

func TestWebSocketURLErrorsHideToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	base := srv.URL + "?token=SECRET"
	_, err := WebSocketURL(t.Context(), base, 5*time.Second)
	if err == nil || strings.Contains(err.Error(), "SECRET") || !strings.Contains(err.Error(), srv.URL+"/json/version") {
		t.Errorf("no webSocketDebuggerUrl: %v", err)
	}
	srv.Close()
	_, err = WebSocketURL(t.Context(), base, 5*time.Second)
	if err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Errorf("refused: %v", err)
	}
}

func TestWebSocketURLRedirectErrorHidesToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "/%zz?token="+r.URL.Query().Get("token"))
		w.WriteHeader(http.StatusFound)
	}))
	defer srv.Close()
	_, err := WebSocketURL(t.Context(), srv.URL+"?token=SECRET&x=1", 5*time.Second)
	if err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Errorf("redirect: %v", err)
	}
}

func TestVersionURLKeepsEscapedPath(t *testing.T) {
	for base, want := range map[string]string{
		"http://h/a%2Fb/?token=t":       "http://h/a%2Fb/json/version?token=t",
		"http://h/a%2F?token=t":         "http://h/a%2F/json/version?token=t",
		"http://127.0.0.1:9222":         "http://127.0.0.1:9222/json/version",
		"http://127.0.0.1:9222/":        "http://127.0.0.1:9222/json/version",
		"https://x.cdp.example?token=t": "https://x.cdp.example/json/version?token=t",
	} {
		if got, err := versionURL(base); err != nil || got != want {
			t.Errorf("%s: got %q, %v", base, got, err)
		}
	}
}

func TestWebSocketURLParseErrorHidesToken(t *testing.T) {
	_, err := WebSocketURL(t.Context(), "http://127.0.0.1/%zz?token=SECRET", time.Second)
	if err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Errorf("parse: %v", err)
	}
}

func TestScrubTokenEveryQueryValue(t *testing.T) {
	base := "http://h/x&token=decoy?token=SECRET1&token=SECRET2"
	err := cdp.ScrubToken(errors.New(base+" failed"), base)
	if strings.Contains(err.Error(), "SECRET") {
		t.Errorf("got %v", err)
	}
	enc := "http://h/?token=abc%2FSECRET&token=abc&tok%65n=SECRET3"
	if err := cdp.ScrubToken(errors.New(enc+" abc/SECRET"), enc); strings.Contains(err.Error(), "SECRET") || strings.Contains(err.Error(), "abc") {
		t.Errorf("encoded: %v", err)
	}
	var hs statusError
	wrapped := fmt.Errorf("BU_CDP_URL=%s unreachable: %w", base, statusError(500))
	if got := cdp.ScrubToken(wrapped, base); strings.Contains(got.Error(), "SECRET") || !errors.As(got, &hs) || hs != 500 {
		t.Errorf("wrapped status: %v", got)
	}
	if got := cdp.ScrubToken(statusError(403), "http://h/?token=403"); !errors.As(got, &hs) || hs != 403 {
		t.Errorf("statusError lost: %v", got)
	}
	canceled := fmt.Errorf("Get %q: %w", base, context.Canceled)
	if got := cdp.ScrubToken(canceled, base); strings.Contains(got.Error(), "SECRET") || !errors.Is(got, context.Canceled) {
		t.Errorf("canceled: %v", got)
	}
}
