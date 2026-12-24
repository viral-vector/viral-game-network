package handler

import (
	"encoding/json"
	"testing"
	"time"
)

func TestParseSignalFrames(t *testing.T) {
	frame, err := parseSignal([]byte(`{"type":"signal","to":"User:b","data":{"sdp":"v=0"}}`))
	if err != nil || frame.To != "User:b" || string(frame.Data) != `{"sdp":"v=0"}` {
		t.Fatalf("signal: %+v %v", frame, err)
	}
	for _, chat := range []string{"Hello there", `{"type":"chat","body":"x"}`, `{"no":"type"}`, `[1,2]`, `{"type":"signal"`} {
		if _, err := parseSignal([]byte(chat)); err != errSignalNotFrame {
			t.Fatalf("%q read as a signal: %v", chat, err)
		}
	}
	// A malformed signal is refused: as chat it would go to everyone and be stored.
	for _, bad := range []string{`{"type":"signal","to":5,"data":{"sdp":"v=0"}}`, `{"type":"signal","to":["User:b"],"data":{}}`} {
		if _, err := parseSignal([]byte(bad)); err != errSignalFields {
			t.Fatalf("%s: %v", bad, err)
		}
	}
	if _, err := parseSignal([]byte(`{"type":"signal","data":{}}`)); err != errSignalTo {
		t.Fatalf("missing recipient: %v", err)
	}
	if _, err := parseSignal([]byte(`{"type":"signal","to":"User:b","data":null}`)); err != errSignalData {
		t.Fatalf("missing data: %v", err)
	}
}

func TestSignalOutNamesTheSender(t *testing.T) {
	frame, _ := parseSignal([]byte(`{"type":"signal","to":"User:b","data":{"candidate":"c"}}`))
	raw, err := signalOut("User:a", frame)
	if err != nil {
		t.Fatal(err)
	}
	var out signalEnvelope
	if err := json.Unmarshal(raw, &out); err != nil || out.Type != "signal" || out.From != "User:a" || string(out.Data) != `{"candidate":"c"}` {
		t.Fatalf("envelope: %s %v", raw, err)
	}
	if lobbySignalChannel("Lobby:1", "User:b") != "lobby:Lobby:1:signal:User:b" {
		t.Fatal("signal channel name changed")
	}
}

func TestTokenBucketRateAndBurst(t *testing.T) {
	now := time.Unix(1000, 0)
	bucket := newTokenBucket(5, 10, now)
	allowed := 0
	for range 20 {
		if bucket.allow(now) {
			allowed++
		}
	}
	if allowed != 10 {
		t.Fatalf("burst: %d allowed, want 10", allowed)
	}
	if !bucket.allow(now.Add(200*time.Millisecond)) || bucket.allow(now.Add(200*time.Millisecond)) {
		t.Fatal("one token per 1/rate seconds")
	}
	allowed = 0
	later := now.Add(time.Hour)
	for range 20 {
		if bucket.allow(later) {
			allowed++
		}
	}
	if allowed != 10 {
		t.Fatalf("refill capped at burst: %d", allowed)
	}
}

func TestChatLimitFromEnvironment(t *testing.T) {
	for value, want := range map[string]float64{"": LobbyChatRate, "60": 60, "0": LobbyChatRate, "-3": LobbyChatRate, "NaN": LobbyChatRate, "fast": LobbyChatRate, "1e9": LobbyChatRate} {
		t.Setenv("VNET_LOBBY_CHAT_RATE", value)
		if rate, burst := chatLimit(); rate != want || burst != LobbyChatBurst {
			t.Fatalf("%q: %v a second, burst %v", value, rate, burst)
		}
	}
}

func TestSocketProtocolToken(t *testing.T) {
	cases := map[string]string{
		"vgn, abc.def.ghi": "abc.def.ghi",
		"vgn,abc":          "abc",
		"other, abc":       "",
		"vgn":              "",
		"vgn, a, b":        "",
		"":                 "",
	}
	for header, want := range cases {
		if got := socketProtocolToken(header); got != want {
			t.Fatalf("%q: %q, want %q", header, got, want)
		}
	}
}
