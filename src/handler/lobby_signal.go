package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	dbtype "viral-game-network/src/database/type"
)

// Lobby socket frames beyond chat. A signal frame carries a peer connection
// setup message (an offer, answer or ICE candidate) to one lobby member. It is
// published on that member's own channel only and never stored in history.

const (
	// LobbyChatMaxBytes bounds one chat message body.
	LobbyChatMaxBytes = 4096
	// LobbySocketMaxBytes bounds any frame read from a lobby socket; a session
	// description with its candidates fits several times over.
	LobbySocketMaxBytes = 16384
)

// Per-socket rates (messages per second) and bursts. Candidate gathering sends
// signals in bursts; chat is human paced.
var (
	LobbyChatRate     = 5.0
	LobbyChatBurst    = 10.0
	LobbySignalRate   = 50.0
	LobbySignalBurst  = 200.0
	errSignalTo       = errors.New("signal needs a recipient")
	errSignalData     = errors.New("signal needs data")
	errSignalNotFrame = errors.New("not a signal frame")
)

// memberKey addresses a member's signals: the user's bare record key, which
// clients read as id.ID in lobby JSON (the record's string form escapes some keys).
func memberKey(user *dbtype.User) string {
	if user == nil || user.ID == nil {
		return ""
	}
	return fmt.Sprint(user.ID.ID)
}

// LobbyReadyFrame follows the history replay: the member is subscribed to its signals.
const LobbyReadyFrame = `{"type":"ready"}`

// signalFrame is what a member sends: {"type":"signal","to":"<member key>","data":...}.
type signalFrame struct {
	Type string          `json:"type"`
	To   string          `json:"to"`
	Data json.RawMessage `json:"data"`
}

// signalEnvelope is what the recipient receives: {"type":"signal","from":"<member key>","data":...}.
type signalEnvelope struct {
	Type string          `json:"type"`
	From string          `json:"from"`
	Data json.RawMessage `json:"data"`
}

// lobbySignalChannel is the pub/sub channel of one member's signals in one lobby.
func lobbySignalChannel(lobbyID, member string) string {
	return "lobby:" + lobbyID + ":signal:" + member
}

// parseSignal reads a signal frame; errSignalNotFrame means the frame is chat.
func parseSignal(raw []byte) (signalFrame, error) {
	var frame signalFrame
	trimmed := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(trimmed, "{") || json.Unmarshal(raw, &frame) != nil || frame.Type != "signal" {
		return signalFrame{}, errSignalNotFrame
	}
	if frame.To == "" {
		return signalFrame{}, errSignalTo
	}
	if len(frame.Data) == 0 || string(frame.Data) == "null" {
		return signalFrame{}, errSignalData
	}
	return frame, nil
}

// signalOut is the envelope published to the recipient's channel.
func signalOut(from string, frame signalFrame) ([]byte, error) {
	return json.Marshal(signalEnvelope{Type: "signal", From: from, Data: frame.Data})
}

// tokenBucket admits rate messages per second with bursts up to burst.
type tokenBucket struct {
	rate, burst, tokens float64
	last                time.Time
}

func newTokenBucket(rate, burst float64, now time.Time) *tokenBucket {
	return &tokenBucket{rate: rate, burst: burst, tokens: burst, last: now}
}

func (b *tokenBucket) allow(now time.Time) bool {
	if elapsed := now.Sub(b.last).Seconds(); elapsed > 0 {
		b.tokens = min(b.burst, b.tokens+elapsed*b.rate)
	}
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// socketProtocolToken reads a player token a browser sends as a WebSocket
// subprotocol (browsers cannot set headers on a socket): "vgn, <token>".
func socketProtocolToken(header string) string {
	parts := strings.Split(header, ",")
	if len(parts) != 2 || strings.TrimSpace(parts[0]) != LobbySocketProtocol {
		return ""
	}
	return strings.TrimSpace(parts[1])
}

// LobbySocketProtocol is the subprotocol a browser offers with its token; the
// server selects it so the browser accepts the connection.
const LobbySocketProtocol = "vgn"
