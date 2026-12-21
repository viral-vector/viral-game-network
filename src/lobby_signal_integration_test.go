//go:build integration

package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"testing"
	"time"
	"viral-game-network/src/auth"
	"viral-game-network/src/cache"
	"viral-game-network/src/database/repository"
	dbtype "viral-game-network/src/database/type"
	"viral-game-network/src/handler"
	"viral-game-network/tests/support"

	"github.com/fasthttp/websocket"
)

// A signal reaches only its recipient, is never stored in the lobby history,
// and a browser can authenticate the socket with its token as a subprotocol.
func TestLobbySocketRoutesSignalsToOneMember(t *testing.T) {
	redis := support.Storage(t)
	t.Setenv("CACHE_ENDPOINT", redis.Addr())
	t.Setenv("VNET_TOKEN_EXPIRE", "60")
	player := func(name string) (*dbtype.User, string) {
		user, err := repository.PutUser(&dbtype.User{Name: name})
		if err != nil {
			t.Fatal(err)
		}
		token, err := auth.GenerateToken(name, user.ModelID(), auth.UserAudience)
		if err != nil {
			t.Fatal(err)
		}
		return user, token
	}
	host, hostToken := player("Host")
	guest, guestToken := player("Guest")
	third, thirdToken := player("Third")
	game, err := repository.PutApplication(&dbtype.Application{Name: "Game", Guid: "game", Image: "game", Version: "1", Port: "4000", Command: "server", Lobby_Max_Players: "4", Lobby_Max_Persist: "30"})
	if err != nil {
		t.Fatal(err)
	}
	room, err := repository.PutLobby(&dbtype.Lobby{Name: "Room"}, game, host)
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range []*dbtype.User{guest, third} {
		if _, err := repository.JoinLobby(room.ModelID(), member, ""); err != nil {
			t.Fatal(err)
		}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp("../views", "../public")
	appDone := make(chan error, 1)
	go func() { appDone <- app.Listener(listener) }()
	t.Cleanup(func() {
		app.Shutdown()
		if err := <-appDone; err != nil {
			t.Error(err)
		}
	})
	url := "ws://" + listener.Addr().String() + "/api/lobby/" + room.ModelID() + "/socket"
	dial := func(token string, header http.Header) *websocket.Conn {
		dialer := *websocket.DefaultDialer
		if header == nil {
			// The browser way: the token as the second subprotocol.
			dialer.Subprotocols = []string{"vgn", token}
		}
		connection, response, err := dialer.Dial(url, header)
		if err != nil {
			t.Fatal(err)
		}
		if header == nil && response.Header.Get("Sec-WebSocket-Protocol") != "vgn" {
			t.Fatalf("subprotocol not selected: %q", response.Header.Get("Sec-WebSocket-Protocol"))
		}
		t.Cleanup(func() { connection.Close() })
		connection.SetReadDeadline(time.Now().Add(3 * time.Second))
		if _, message, err := connection.ReadMessage(); err != nil || string(message) != handler.LobbyReadyFrame {
			t.Fatalf("ready frame: %s %v", message, err)
		}
		return connection
	}
	hostSocket := dial(hostToken, http.Header{"Viral-Game-Network-Token": []string{hostToken}})
	guestSocket := dial(guestToken, nil)
	thirdSocket := dial(thirdToken, nil)

	key := func(user *dbtype.User) string { return fmt.Sprint(user.ID.ID) }
	signal := `{"type":"signal","to":"` + key(guest) + `","data":{"sdp":"offer"}}`
	if err := hostSocket.WriteMessage(websocket.TextMessage, []byte(signal)); err != nil {
		t.Fatal(err)
	}
	guestSocket.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, message, err := guestSocket.ReadMessage()
	if err != nil {
		t.Fatal("signal was not delivered", err)
	}
	var envelope struct {
		Type string          `json:"type"`
		From string          `json:"from"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(message, &envelope); err != nil || envelope.Type != "signal" || envelope.From != key(host) || string(envelope.Data) != `{"sdp":"offer"}` {
		t.Fatalf("signal envelope: %s %v", message, err)
	}
	thirdSocket.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	if _, message, err := thirdSocket.ReadMessage(); err == nil {
		t.Fatalf("another member received the signal: %s", message)
	}
	history, err := cache.List("lobby:" + room.ModelID() + ":channel")
	if err != nil || len(history) != 0 {
		t.Fatalf("signal stored in history: %v %v", history, err)
	}

	bad := `{"type":"signal","data":{}}`
	if err := hostSocket.WriteMessage(websocket.TextMessage, []byte(bad)); err != nil {
		t.Fatal(err)
	}
	hostSocket.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, message, err = hostSocket.ReadMessage(); err != nil || string(message) != `{"error":"Bad signal: signal needs a recipient"}` {
		t.Fatalf("bad signal: %s %v", message, err)
	}
}
