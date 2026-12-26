//go:build integration

package repository

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"viral-game-network/src/database"
	dbtype "viral-game-network/src/database/type"
	"viral-game-network/tests/support"
)

func lobbyFixture(t *testing.T, guid string, names ...string) (*dbtype.Application, []*dbtype.User) {
	t.Helper()
	app, err := PutApplication(&dbtype.Application{Name: "Game " + guid, Guid: guid, Image: "game", Port: "4000", Command: "server", Lobby_Max_Players: "4", Lobby_Max_Persist: "30"})
	if err != nil {
		t.Fatal(err)
	}
	users := make([]*dbtype.User, len(names))
	for i, name := range names {
		if users[i], err = PutUser(&dbtype.User{Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	return app, users
}

func TestJoinLobbyByCode(t *testing.T) {
	support.Storage(t)
	app, users := lobbyFixture(t, "one", "Host", "Guest", "Stranger")
	other, others := lobbyFixture(t, "two", "Other host")
	private := func(app *dbtype.Application, host *dbtype.User, code string) *dbtype.Lobby {
		lobby, err := PutLobby(&dbtype.Lobby{Name: "Room", Private: true, Code: code}, app, host)
		if err != nil {
			t.Fatal(err)
		}
		return lobby
	}
	lobby := private(app, users[0], "ABC234")
	private(other, others[0], "XYZ789")
	joined, err := JoinLobbyByCode(app, users[1], "ABC234")
	if err != nil || joined == nil || joined.ModelID() != lobby.ModelID() || len(joined.Lobby_Users) != 2 {
		t.Fatalf("join by code: %+v %v", joined, err)
	}
	for _, code := range []string{"", "ABC23", "WRONG1", "XYZ789", "abc234"} {
		if got, err := JoinLobbyByCode(app, users[2], code); err == nil {
			t.Fatalf("code %q joined %s", code, got.ModelID())
		}
	}
}

// Of two lobbies with one code, the first that set it: a copied code gets no guests,
// however old the copying lobby is.
func TestJoinLobbyByCopiedCode(t *testing.T) {
	support.Storage(t)
	app, users := lobbyFixture(t, "one", "Thief", "Host", "Guest", "Late")
	open := func(host *dbtype.User) *dbtype.Lobby {
		lobby, err := PutLobby(&dbtype.Lobby{Name: "Room"}, app, host)
		if err != nil {
			t.Fatal(err)
		}
		return lobby
	}
	setCode := func(lobby *dbtype.Lobby, code string) {
		private := true
		if _, err := PatchLobby(lobby.ModelID(), &LobbyPatch{Private: &private, Code: &code}); err != nil {
			t.Fatal(err)
		}
	}
	thief, room := open(users[0]), open(users[1])
	setCode(room, "ABC234")
	setCode(thief, "ABC234")
	// Set again as it is: the host's claim keeps its time.
	setCode(room, "ABC234")
	if joined, err := JoinLobbyByCode(app, users[2], "ABC234"); err != nil || joined.ModelID() != room.ModelID() {
		t.Fatalf("a copied code took the guest: %+v %v", joined, err)
	}
	setCode(room, "NEW567")
	if joined, err := JoinLobbyByCode(app, users[3], "NEW567"); err != nil || joined.ModelID() != room.ModelID() {
		t.Fatalf("a changed code: %+v %v", joined, err)
	}
}

// hostOf is the lobby's host, "" for none (GetLobby then gives a blank record).
func hostOf(lobby *dbtype.Lobby) string {
	if lobby.Lobby_Host == nil {
		return ""
	}
	return lobby.Lobby_Host.ModelID()
}

// The first to join a lobby its host has left empty takes their place; a lobby made
// without a host keeps none.
func TestJoinEmptyLobby(t *testing.T) {
	support.Storage(t)
	app, users := lobbyFixture(t, "one", "Host", "Next", "Third")
	lobby, err := PutLobby(&dbtype.Lobby{Name: "Room"}, app, users[0])
	if err != nil {
		t.Fatal(err)
	}
	// A game server keeps the lobby open.
	server, err := PutServer(&dbtype.Server{Name: "Server", Guid: "server", Status: "Pending", Port: 30000}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := LinkLobbyServer(lobby, server); err != nil {
		t.Fatal(err)
	}
	if err := LeaveLobby(lobby.ModelID(), users[0]); err != nil {
		t.Fatal(err)
	}
	if empty, err := GetLobby(lobby.ModelID()); err != nil || empty == nil || hostOf(empty) != "" {
		t.Fatalf("empty lobby: %+v %v", empty, err)
	}
	for _, user := range users[1:] {
		joined, err := JoinLobby(lobby.ModelID(), user, "")
		if err != nil || hostOf(joined) != users[1].ModelID() {
			t.Fatalf("%s joined: %+v %v", user.Name, joined, err)
		}
	}
	public, err := PutLobby(&dbtype.Lobby{Name: "Public"}, app, nil)
	if err != nil {
		t.Fatal(err)
	}
	if joined, err := JoinLobby(public.ModelID(), users[2], ""); err != nil || hostOf(joined) != "" {
		t.Fatalf("a lobby made without a host got one: %+v %v", joined, err)
	}
}

// Play keeps a lobby open, but not one past the oldest age.
func TestTouchPlayedLobby(t *testing.T) {
	support.Storage(t)
	app, users := lobbyFixture(t, "one", "Host")
	lobby, err := PutLobby(&dbtype.Lobby{Name: "Room"}, app, users[0])
	if err != nil {
		t.Fatal(err)
	}
	const long = "2020-01-01T00:00:00Z"
	set := func(created string) {
		if _, err := database.Query[any](`UPDATE type::record($id) SET date_updated=$old, date_created=$created;`, map[string]interface{}{"id": lobby.ModelID(), "old": long, "created": created}); err != nil {
			t.Fatal(err)
		}
		if err := TouchPlayedLobby(lobby.ModelID(), time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	set(time.Now().Add(-time.Minute).UTC().Format(time.RFC3339))
	if now, err := GetLobby(lobby.ModelID()); err != nil || now.Date_Updated == long {
		t.Fatalf("a played lobby was left to expire: %+v %v", now, err)
	}
	set(time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339))
	if now, err := GetLobby(lobby.ModelID()); err != nil || now.Date_Updated != long {
		t.Fatalf("a lobby stays open for ever: %+v %v", now, err)
	}
	if err := TouchPlayedLobby("Lobby:gone", time.Hour); err != nil {
		t.Fatal(err)
	}
	if gone, err := GetLobby("Lobby:gone"); err != nil || gone != nil {
		t.Fatalf("a heartbeat made a lobby: %+v %v", gone, err)
	}
}

// A connected member keeps a lobby open, unless its server says whether it is in use.
func TestTouchOccupiedLobby(t *testing.T) {
	support.Storage(t)
	const long = "2020-01-01T00:00:00Z"
	for name, tc := range map[string]struct {
		mode string
		age  time.Duration
		kept bool
	}{
		"hosted by a player":  {dbtype.ServerModeNone, time.Minute, true},
		"of before the modes": {"", time.Minute, true},
		"with its own server": {dbtype.ServerModeDedicated, time.Minute, false},
		"open for too long":   {dbtype.ServerModeNone, 2 * time.Hour, false},
	} {
		app, users := lobbyFixture(t, strings.ReplaceAll(name, " ", "-"), "Host")
		lobby, err := PutLobby(&dbtype.Lobby{Name: "Room"}, app, users[0])
		if err != nil {
			t.Fatal(err)
		}
		mode := "'" + tc.mode + "'"
		if tc.mode == "" {
			mode = "NONE"
		}
		if _, err := database.Query[any](`UPDATE type::record($app) SET server_mode=`+mode+`; UPDATE type::record($id) SET date_updated=$old, date_created=$created;`,
			map[string]interface{}{"app": app.ModelID(), "id": lobby.ModelID(), "old": long, "created": time.Now().Add(-tc.age).UTC().Format(time.RFC3339)}); err != nil {
			t.Fatal(err)
		}
		if err := TouchOccupiedLobby(lobby.ModelID(), time.Hour); err != nil {
			t.Fatal(err)
		}
		if now, err := GetLobby(lobby.ModelID()); err != nil || (now.Date_Updated != long) != tc.kept {
			t.Errorf("%s: %+v %v", name, now, err)
		}
	}
}

func TestLeaveLobby(t *testing.T) {
	support.Storage(t)
	app, users := lobbyFixture(t, "one", "Host", "First", "Second", "Stranger")
	lobby, err := PutLobby(&dbtype.Lobby{Name: "Room"}, app, users[0])
	if err != nil {
		t.Fatal(err)
	}
	id := lobby.ModelID()
	for _, user := range users[1:3] {
		if _, err := JoinLobby(id, user, ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := LeaveLobby(id, users[3]); err == nil {
		t.Fatal("a stranger left the lobby")
	}
	hostIs := func(user *dbtype.User, members int) {
		t.Helper()
		now, err := GetLobby(id)
		if err != nil || now == nil || now.Lobby_Host == nil || now.Lobby_Host.ModelID() != user.ModelID() || len(now.Lobby_Users) != members {
			t.Fatalf("want host %s of %d: %+v %v", user.Name, members, now, err)
		}
	}
	if err := LeaveLobby(id, users[2]); err != nil {
		t.Fatal(err)
	}
	hostIs(users[0], 2)
	if member, err := IsLobbyMember(id, users[2].ModelID()); err != nil || member {
		t.Fatalf("still a member: %v %v", member, err)
	}
	// The host hands it on; the last to leave closes it.
	if err := LeaveLobby(id, users[0]); err != nil {
		t.Fatal(err)
	}
	hostIs(users[1], 1)
	if err := LeaveLobby(id, users[1]); err != nil {
		t.Fatal(err)
	}
	if gone, err := GetLobby(id); err != nil || gone != nil {
		t.Fatalf("an empty lobby stays: %s %v", fmt.Sprint(gone), err)
	}
}
