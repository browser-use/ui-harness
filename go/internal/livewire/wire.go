// Package livewire defines the messages exchanged by live and relay.
package livewire

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

const (
	Path            = "/v1/live"
	Rate            = 16000
	TokenEnv        = "UIH_RELAY_TOKEN"
	URLenv          = "UIH_RELAY_URL"
	BrowserHeader   = "X-UIH-Live-Browser"
	HighlightHeader = "X-UIH-Live-Highlight"
	VoiceHeader     = "X-UIH-Live-Voice"
	SaveHeader      = "X-UIH-Live-Save"
)

type Message struct {
	Type      string   `json:"type"`
	Data      []byte   `json:"data,omitempty"`
	Text      string   `json:"text,omitempty"`
	Calls     []Call   `json:"calls,omitempty"`
	Results   []Result `json:"results,omitempty"`
	IDs       []string `json:"ids,omitempty"`
	DeferDone bool     `json:"defer_done,omitempty"`
	Summary   string   `json:"summary,omitempty"`
}

type Call struct {
	ID   string          `json:"id"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

type Result struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Response Output `json:"response"`
}

type Output struct {
	OK       bool      `json:"ok"`
	Error    string    `json:"error,omitempty"`
	Summary  string    `json:"summary,omitempty"`
	Position *Position `json:"position,omitempty"`
}

type Position struct {
	X    float64 `json:"x"`
	Y    float64 `json:"y"`
	Unit string  `json:"unit"`
}

func Dial(ctx context.Context, endpoint string, header http.Header) (*websocket.Conn, error) {
	dial, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	conn, resp, err := websocket.Dial(dial, endpoint, &websocket.DialOptions{
		HTTPClient: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		HTTPHeader: header,
	})
	if err != nil {
		if resp != nil {
			_ = resp.Body.Close()
			return nil, fmt.Errorf("WebSocket upgrade HTTP %d", resp.StatusCode)
		}
		return nil, errors.New("WebSocket connection failed")
	}
	SetLimit(conn)
	return conn, nil
}

func SetLimit(conn *websocket.Conn) { conn.SetReadLimit(4 << 20) }

func Write(ctx context.Context, conn *websocket.Conn, msg any) error {
	write, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	if err := wsjson.Write(write, conn, msg); err != nil {
		return errors.New("WebSocket write failed")
	}
	return nil
}
