//go:build integration

package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"viral-game-network/src/auth"
	"viral-game-network/src/cache"
	"viral-game-network/src/database"
	"viral-game-network/src/database/repository"
	dbtype "viral-game-network/src/database/type"
	"viral-game-network/src/handler"
	"viral-game-network/tests/support"

	"github.com/fasthttp/websocket"
	"github.com/gofiber/fiber/v3"
)

// A signal reaches only its recipient, is never stored in the lobby history,
// and a browser can authenticate the socket with its token as a subprotocol.
func TestLobbySocketRoutesSignalsToOneMember(t *testing.T) {
	redis := support.Storage(t)
	t.Setenv("CACHE_ENDPOINT", redis.Addr())
	t.Setenv("VNET_TOKEN_EXPIRE", "60")
	t.Setenv("VNET_LOBBY_CHAT_RATE", "1")
	t.Setenv("VNET_LOBBY_CHAT_BURST", "1")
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
		// Only a client that speaks the subprotocol is told; the others hear chat alone.
		if header == nil {
			connection.SetReadDeadline(time.Now().Add(3 * time.Second))
			if _, message, err := connection.ReadMessage(); err != nil || string(message) != handler.LobbyReadyFrame {
				t.Fatalf("ready frame: %s %v", message, err)
			}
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

	// A flood of refused frames closes the socket.
	hostSocket.SetReadDeadline(time.Now().Add(60 * time.Second))
	go func() {
		for range 5000 {
			if hostSocket.WriteMessage(websocket.TextMessage, []byte(bad)) != nil {
				return
			}
		}
	}()
	for {
		if _, _, err := hostSocket.ReadMessage(); err != nil {
			if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
				t.Fatal("a flooding socket stays open")
			}
			break
		}
	}
}

// Wrong codes are few a minute, by either route; joins that work do not count.
func TestCodeGuessesAreLimited(t *testing.T) {
	redis := support.Storage(t)
	t.Setenv("CACHE_ENDPOINT", redis.Addr())
	t.Setenv("VNET_TOKEN_EXPIRE", "60")
	user := func(name string) (*dbtype.User, string) {
		made, err := repository.PutUser(&dbtype.User{Name: name})
		if err != nil {
			t.Fatal(err)
		}
		token, err := auth.GenerateToken(name, made.ModelID(), auth.UserAudience)
		if err != nil {
			t.Fatal(err)
		}
		return made, token
	}
	host, _ := user("Host")
	_, guest := user("Guest")
	game, err := repository.PutApplication(&dbtype.Application{Name: "Game", Guid: "game", Image: "game", Version: "1", Port: "4000", Command: "server", Lobby_Max_Players: "4", Lobby_Max_Persist: "30"})
	if err != nil {
		t.Fatal(err)
	}
	room, err := repository.PutLobby(&dbtype.Lobby{Name: "Room", Private: true, Code: "ABC234"}, game, host)
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp("../views", "../public")
	defer app.Shutdown()
	post := func(path, body string) int {
		request := httptest.NewRequest("POST", path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Viral-Game-Network-Token", guest)
		response, err := app.Test(request, fiber.TestConfig{Timeout: 10 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		return response.StatusCode
	}
	for i := range 30 {
		if status := post("/api/lobby/join", `{"code":"ABC234","app":"game"}`); status != 200 {
			t.Fatalf("join %d: status %d", i, status)
		}
	}
	refused := 0
	for i := range 25 {
		// However the field is written, it is a guess.
		path, body := "/api/lobby/"+room.ModelID()+"/join", []string{`{"code":"WRONG1"}`, `{"CODE":"WRONG1"}`, `{"\u0063ode":"WRONG1"}`}[i%3]
		if i%2 == 0 {
			path, body = "/api/lobby/join", `{"code":"WRONG1","app":"game"}`
		}
		// A member's own lobby takes no code: leave it first.
		if i == 0 {
			if err := repository.LeaveLobby(room.ModelID(), mustUser(t, guest)); err != nil {
				t.Fatal(err)
			}
		}
		if post(path, body) == 429 {
			refused++
		}
	}
	if refused != 5 {
		t.Fatalf("%d of 25 wrong codes refused, want the last 5", refused)
	}
}

// A heartbeat keeps the lobby open, unless the server says it is empty.
func TestHeartbeatKeepsAPlayedLobbyOpen(t *testing.T) {
	redis := support.Storage(t)
	t.Setenv("CACHE_ENDPOINT", redis.Addr())
	t.Setenv("VNET_TOKEN_EXPIRE", "60")
	game, err := repository.PutApplication(&dbtype.Application{Name: "Game", Guid: "game", Image: "game", Version: "1", Port: "4000", Command: "server", Lobby_Max_Players: "4", Lobby_Max_Persist: "30"})
	if err != nil {
		t.Fatal(err)
	}
	room, err := repository.PutLobby(&dbtype.Lobby{Name: "Room"}, game, nil)
	if err != nil {
		t.Fatal(err)
	}
	server, err := repository.PutServer(&dbtype.Server{Name: "Server", Guid: "server", Status: "Running", Port: 30000}, room)
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.LinkLobbyServer(room, server); err != nil {
		t.Fatal(err)
	}
	token, err := auth.GenerateToken("server", room.ModelID(), auth.ServerAudience)
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp("../views", "../public")
	defer app.Shutdown()
	const long = "2020-01-01T00:00:00Z"
	for query, kept := range map[string]bool{"": true, "?players=3": true, "?players=0": false} {
		if _, err := database.Query[any](`UPDATE type::record($id) SET date_updated=$old;`, map[string]interface{}{"id": room.ModelID(), "old": long}); err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest("GET", "/api/host/"+room.ModelID()+"/tick"+query, nil)
		request.Header.Set("Viral-Game-Network-Token", token)
		response, err := app.Test(request, fiber.TestConfig{Timeout: 10 * time.Second})
		if err != nil || response.StatusCode != 200 {
			t.Fatalf("tick %q: %+v %v", query, response, err)
		}
		response.Body.Close()
		now, err := repository.GetLobby(room.ModelID())
		if err != nil || now.Lobby_Server.Status != "Online" || (now.Date_Updated != long) != kept {
			t.Fatalf("tick %q: %+v %v", query, now, err)
		}
	}
}

func mustUser(t *testing.T, token string) *dbtype.User {
	t.Helper()
	claims, err := auth.ValidateTokenFor(token, auth.UserAudience)
	if err != nil {
		t.Fatal(err)
	}
	user, err := repository.GetUser(claims.Subject)
	if err != nil || user == nil {
		t.Fatal("no user", err)
	}
	return user
}
