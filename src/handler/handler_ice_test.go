package handler

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"testing"
	"time"
)

func TestTurnCredentialFollowsCoturnRestScheme(t *testing.T) {
	expires := time.Unix(1700000000, 0)
	username, credential := turnCredential("secret", "User:a", expires)
	if username != "1700000000:User:a" {
		t.Fatalf("username %q", username)
	}
	mac := hmac.New(sha1.New, []byte("secret"))
	mac.Write([]byte(username))
	if credential != base64.StdEncoding.EncodeToString(mac.Sum(nil)) {
		t.Fatalf("credential %q", credential)
	}
}

func TestIceServersFromEnvironment(t *testing.T) {
	now := time.Unix(1700000000, 0)
	t.Setenv("VNET_STUN_URLS", "stun:stun.example:3478, ")
	t.Setenv("VNET_TURN_URLS", "")
	t.Setenv("VNET_TURN_SECRET", "")
	if servers := iceServers("User:a", now); len(servers) != 1 || servers[0].URLs[0] != "stun:stun.example:3478" || servers[0].Username != "" {
		t.Fatalf("STUN only: %+v", servers)
	}
	t.Setenv("VNET_TURN_URLS", "turn:turn.example:3478?transport=udp,turns:turn.example:5349")
	t.Setenv("VNET_TURN_SECRET", "secret")
	t.Setenv("VNET_TURN_TTL", "600")
	servers := iceServers("User:a", now)
	if len(servers) != 2 || len(servers[1].URLs) != 2 || servers[1].Username != "1700000600:User:a" || servers[1].Credential == "" {
		t.Fatalf("with TURN: %+v", servers)
	}
	t.Setenv("VNET_TURN_SECRET", "")
	if servers := iceServers("User:a", now); len(servers) != 1 {
		t.Fatalf("TURN without a secret is left out: %+v", servers)
	}
}
