package handler

import (
	"context"
	"encoding/json"
	"log"
	"time"
	"viral-game-network/src/cache"
	"viral-game-network/src/database/repository"
	dbtype "viral-game-network/src/database/type"
	"viral-game-network/src/ministration"
	"viral-game-network/src/pubsub"
	"viral-game-network/src/serverevents"
	"viral-game-network/src/utils/pagination"

	"github.com/gofiber/contrib/v3/websocket"
	"github.com/gofiber/fiber/v3"
	"github.com/surrealdb/surrealdb.go/pkg/models"
)

type HostLobbyRequestDTO struct {
	Name string `json:"name" xml:"name" form:"name"`
	App  string `json:"app" xml:"guid" form:"app"`
}

// Handle_AllLobby
func Handle_AllLobby(c fiber.Ctx) error {
	search := c.Query("search", "")
	perPage, err := pagination.Size(c.Query("show", "100"), 100)
	if err != nil {
		return fiber.ErrBadRequest
	}
	curPage, err := pagination.Page(c.Query("page", "1"), perPage)
	if err != nil {
		return fiber.ErrBadRequest
	}

	data, total, err := repository.AllLobby(perPage, curPage, search)

	if err != nil {
		c.Status(fiber.StatusBadRequest)
		return c.JSON(fiber.Map{
			"status":  "error",
			"message": "Error fetching lobbies",
		})
	}

	user := c.Locals("user").(*dbtype.User)
	for i := range data {
		redactLobbyCode(&data[i], user)
	}
	return c.JSON(fiber.Map{
		"status": "success",
		"data":   data,
		"total":  total,
	})
}

// Handle_SetLobby
func Handle_SetLobby(c fiber.Ctx) error {
	record := new(repository.LobbyPatch)
	err := json.Unmarshal(c.Body(), record)

	if err != nil {
		c.Status(fiber.StatusBadRequest)
		return c.JSON(fiber.Map{
			"status":  "error",
			"message": "Bad set lobby request",
		})
	}

	lobby, err := repository.PatchLobby(c.Params("id"), record)

	if err != nil {
		c.Status(fiber.StatusBadRequest)
		return c.JSON(fiber.Map{
			"status":  "error",
			"message": "Error setting lobby",
		})
	}
	// Another game may want a server, or none.
	serverevents.Look(c.Params("id"))

	return c.JSON(fiber.Map{
		"status": "success",
		"data":   lobby,
	})
}

// Handle_GetLobby
func redactLobbyCode(lobby *dbtype.Lobby, user *dbtype.User) {
	if lobby != nil && (lobby.Lobby_Host == nil || user == nil || lobby.Lobby_Host.ModelID() != user.ModelID()) {
		lobby.Code = ""
	}
}

func Handle_GetLobby(c fiber.Ctx) error {
	lobby, err := repository.GetLobby(c.Params("id"))
	if err != nil {
		return fiber.ErrBadRequest
	}
	if lobby == nil {
		return c.Status(fiber.StatusNotFound).JSON(fiber.Map{"status": "error", "message": "Lobby not found"})
	}
	redactLobbyCode(lobby, c.Locals("user").(*dbtype.User))
	return c.JSON(fiber.Map{"status": "success", "data": lobby})
}

// Handle_JoinLobby accepts an optional JSON/form invitation code.
func Handle_JoinLobby(c fiber.Ctx) error {
	var dto struct {
		Code string `json:"code" form:"code"`
	}
	if len(c.Body()) > 0 {
		if err := c.Bind().Body(&dto); err != nil {
			return fiber.ErrBadRequest
		}
	}
	user := c.Locals("user").(*dbtype.User)
	lobby, err := repository.JoinLobby(c.Params("id"), user, dto.Code)
	if err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"status": "error", "message": "Error joining lobby: " + err.Error()})
	}
	redactLobbyCode(lobby, user)
	return c.JSON(fiber.Map{"status": "success", "data": lobby})
}

// Handle_JoinLobbyByCode joins an application's private lobby by its invitation
// code alone.
func Handle_JoinLobbyByCode(c fiber.Ctx) error {
	var dto struct {
		Code string `json:"code" form:"code"`
		App  string `json:"app" form:"app"`
	}
	if err := c.Bind().Body(&dto); err != nil {
		return fiber.ErrBadRequest
	}
	user := c.Locals("user").(*dbtype.User)
	app, err := repository.SelApplication(&dbtype.Application{Guid: dto.App, Name: dto.App})
	if err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"status": "error", "message": "Error joining lobby: " + err.Error()})
	}
	lobby, err := repository.JoinLobbyByCode(app, user, dto.Code)
	if err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"status": "error", "message": "Error joining lobby: " + err.Error()})
	}
	redactLobbyCode(lobby, user)
	return c.JSON(fiber.Map{"status": "success", "data": lobby})
}

// Handle_LeaveLobby ends the caller's own membership.
func Handle_LeaveLobby(c fiber.Ctx) error {
	user := c.Locals("user").(*dbtype.User)
	if err := repository.LeaveLobby(c.Params("id"), user); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"status": "error", "message": "Error leaving lobby: " + err.Error()})
	}
	// The last to leave closes it.
	serverevents.Look(c.Params("id"))
	return c.JSON(fiber.Map{"status": "success"})
}

// Handle_RemoveMember ends another's membership, for a lobby's host: a player who has
// gone without leaving. It keeps nobody out: a code or a public lobby lets them in again.
func Handle_RemoveMember(c fiber.Ctx) error {
	var dto struct {
		User string `json:"user" form:"user"`
	}
	host := c.Locals("user").(*dbtype.User)
	if err := c.Bind().Body(&dto); err != nil || dto.User == "" || len(dto.User) > 128 || dto.User == memberKey(host) {
		return fiber.ErrBadRequest
	}
	member := &dbtype.User{ID: &models.RecordID{Table: "User", ID: dto.User}}
	if err := repository.LeaveLobby(c.Params("id"), member); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"status": "error", "message": "Error removing member: " + err.Error()})
	}
	return c.JSON(fiber.Map{"status": "success"})
}

// Handle_HostLobby
func Handle_HostLobby(c fiber.Ctx) error {
	dto := new(HostLobbyRequestDTO)
	if err := c.Bind().Body(dto); err != nil {
		c.Status(fiber.StatusBadRequest)
		return c.JSON(fiber.Map{
			"status":  "error",
			"message": "Bad lobby host request",
		})
	}

	user := c.Locals("user").(*dbtype.User)

	// Fetch the app
	app, err := repository.SelApplication(&dbtype.Application{
		Guid: dto.App,
		Name: dto.App,
	})
	if err == nil {
		_, err = repository.LobbyName(dto.Name)
	}
	if err != nil {
		c.Status(fiber.StatusBadRequest)
		return c.JSON(fiber.Map{
			"status":  "error",
			"message": "Error hosting lobby: " + err.Error(),
		})
	}

	// Whoever hosts anew leaves what they were in before.
	left, err := repository.LeaveLobbies(user)
	if err != nil {
		log.Printf("[Handle_HostLobby]ERROR: %s leaving earlier lobbies: %v", user.ModelID(), err)
	}
	for _, id := range left {
		serverevents.Look(id)
	}
	// Insert Lobby
	lobby, err := repository.PutLobby(&dbtype.Lobby{
		Name: dto.Name,
	}, app, user)

	if err != nil {
		c.Status(fiber.StatusBadRequest)
		return c.JSON(fiber.Map{
			"status":  "error",
			"message": "Error hosting lobby: " + err.Error(),
		})
	}

	serverevents.Look(lobby.ModelID())
	return c.JSON(fiber.Map{
		"status": "success",
		"data":   lobby,
	})
}

// lobbySocketPing: shorter than the idle limits of common proxies (60 s).
const lobbySocketPing = 25 * time.Second

// lobbyOccupiedEvery: how often a connected member keeps its lobby open. A game's limit
// may be as short as a minute.
const lobbyOccupiedEvery = 30 * time.Second

// Handle_SocketLobby
func Handle_SocketLobby(c *websocket.Conn) {
	id := c.Params("id")
	channel := "lobby:" + id + ":channel"
	user := c.Locals("user").(*dbtype.User)
	userID := user.ModelID()
	member := memberKey(user)
	conn := c.Conn
	defer conn.Close()
	expires, ok := c.Locals("session_expires").(time.Time)
	if !ok || !expires.After(time.Now()) {
		return
	}
	conn.SetReadLimit(LobbySocketMaxBytes)
	conn.SetReadDeadline(expires)
	authorize := func() error {
		if !expires.After(time.Now()) {
			return fiber.ErrForbidden
		}
		member, err := repository.IsLobbyMember(id, user.ModelID())
		if err != nil {
			return err
		}
		if !member {
			return fiber.ErrForbidden
		}
		return nil
	}
	// A member who may read no more gets no message, but is told if the lobby has closed.
	// An empty one is only that question.
	send := func(message []byte) error {
		denied := authorize()
		if denied != nil {
			message = nil
			if lobby, err := repository.GetLobby(id); err == nil && lobby == nil {
				message, _ = ministration.LobbyMessage(ministration.LobbyClosed, "")
			}
		}
		if len(message) == 0 {
			return denied
		}
		conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if err := conn.WriteMessage(websocket.TextMessage, message); err != nil {
			return err
		}
		return denied
	}

	// Players who host their own game say nothing while they play: being connected counts.
	keepOpen := func() {
		if err := repository.TouchOccupiedLobby(id, lobbyMaxAge()); err != nil {
			log.Printf("[Handle_SocketLobby]ERROR: keeping lobby %s open: %v", id, err)
		}
	}
	keepOpen()

	// The lobby's channel (chat, stored) and this member's own signals (never stored).
	subscription := pubsub.Sub(channel, lobbySignalChannel(id, member))
	defer pubsub.Close(subscription)
	for range 2 {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_, err := subscription.Receive(ctx)
		cancel()
		if err != nil {
			return
		}
	}

	// Redis stores history as a list. Replay it before starting live writes.
	history, err := cache.List(channel)
	if err != nil {
		return
	}
	for _, message := range history {
		if err := send([]byte(message)); err != nil {
			return
		}
	}
	// Signals sent to this member from now on reach it. Only clients that speak the
	// subprotocol know this frame.
	if conn.Subprotocol() == LobbySocketProtocol {
		if err := send([]byte(LobbyReadyFrame)); err != nil {
			return
		}
	}

	// WebSocket connections allow only one writer at a time.
	write := lobbyLiveWriter(history, send)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			// fasthttp may defer closing a hijacked connection until this
			// handler returns. Wake its blocked reader so it can return.
			conn.SetReadDeadline(time.Now())
			conn.Close()
		}()
		// A proxy cuts a line nobody speaks on; a browser answers this by itself.
		alive := time.NewTicker(lobbySocketPing)
		defer alive.Stop()
		membership := time.NewTicker(time.Second)
		defer membership.Stop()
		occupied := time.NewTicker(lobbyOccupiedEvery)
		defer occupied.Stop()
		messages := subscription.Channel()
		for {
			select {
			case message, open := <-messages:
				if !open || write([]byte(message.Payload)) != nil {
					return
				}
			case <-alive.C:
				if conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)) != nil {
					return
				}
			case <-occupied.C:
				keepOpen()
			case <-membership.C:
				// Quiet sockets must also close when their member leaves.
				if authorize() != nil {
					write(nil)
					return
				}
			}
		}
	}()
	defer func() {
		pubsub.Close(subscription)
		conn.Close()
		<-done
	}()

	chatRate, chatBurst := chatLimit()
	chatBucket := newTokenBucket(chatRate, chatBurst, time.Now())
	signalBucket := newTokenBucket(LobbySignalRate, LobbySignalBurst, time.Now())
	// A refused frame costs database queries too. The buckets above bound the good
	// ones; a client that goes on sending what is refused is flooding, and its
	// socket closes, however slowly the server gets through its frames.
	refusedBucket := newTokenBucket(LobbyRefusedRate, LobbyRefusedBurst, time.Now())
	refuse := func(why string) bool {
		return refusedBucket.allow(time.Now()) && write([]byte(`{"error":"`+why+`"}`)) == nil
	}
	for {
		_, message, err := conn.ReadMessage()
		if err != nil {
			return
		}
		if authorize() != nil {
			write(nil)
			return
		}
		signal, err := parseSignal(message)
		if err == nil {
			if !signalBucket.allow(time.Now()) {
				if !refuse("Signal rate limit") {
					return
				}
				continue
			}
			out, err := signalOut(member, signal)
			if err != nil || pubsub.Pub(lobbySignalChannel(id, signal.To), out) != nil {
				return
			}
			continue
		}
		if err != errSignalNotFrame {
			if !refuse("Bad signal: " + err.Error()) {
				return
			}
			continue
		}
		if len(message) > LobbyChatMaxBytes {
			if !refuse("Message too long") {
				return
			}
			continue
		}
		if !chatBucket.allow(time.Now()) {
			if !refuse("Chat rate limit") {
				return
			}
			continue
		}
		if len(message) < 3 {
			if !refuse("Message length should >= 3") {
				return
			}
			continue
		}
		if err := ministration.Service_Lobby_Notify(id, string(message), userID); err != nil {
			return
		}
	}
}
