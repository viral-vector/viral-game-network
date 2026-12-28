//go:build integration

package repository

import (
	"testing"
	"time"
	"viral-game-network/src/database"
	dbtype "viral-game-network/src/database/type"
	"viral-game-network/tests/support"
)

// Players nobody has been for long are forgotten, but not one in a lobby.
func TestDeleteIdleGuests(t *testing.T) {
	support.Storage(t)
	app, users := lobbyFixture(t, "one", "Recent", "Idle", "Idle but playing", "Idle, never signed in")
	if _, err := PutLobby(&dbtype.Lobby{Name: "Room"}, app, users[2]); err != nil {
		t.Fatal(err)
	}
	long := time.Now().Add(-40 * 24 * time.Hour).UTC().Format(time.RFC3339)
	for i, field := range []string{"", "date_last_login", "date_last_login", "date_created"} {
		if field == "" {
			continue
		}
		if _, err := database.Query[any]("UPDATE type::record($id) SET "+field+"=$long;", map[string]interface{}{"id": users[i].ModelID(), "long": long}); err != nil {
			t.Fatal(err)
		}
	}
	if gone, err := DeleteIdleGuests(30 * 24 * time.Hour); err != nil || gone != 2 {
		t.Fatalf("%d deleted, %v; want 2", gone, err)
	}
	for i, stays := range []bool{true, false, true, false} {
		if _, err := GetUser(users[i].ModelID()); (err == nil) != stays {
			t.Errorf("%s: stays %t", users[i].Name, err == nil)
		}
	}
	if gone, err := DeleteIdleGuests(30 * 24 * time.Hour); err != nil || gone != 0 {
		t.Fatalf("%d more deleted, %v", gone, err)
	}
}
