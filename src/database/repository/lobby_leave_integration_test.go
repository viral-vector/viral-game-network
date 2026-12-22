//go:build integration

package repository

import (
	"fmt"
	"testing"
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
