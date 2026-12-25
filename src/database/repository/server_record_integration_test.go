//go:build integration

package repository

import (
	"testing"
	"time"
	dbtype "viral-game-network/src/database/type"
	"viral-game-network/src/gameserver"
	"viral-game-network/tests/support"
)

func TestServerRecordOutlivesItsPods(t *testing.T) {
	support.Storage(t)
	app, users := lobbyFixture(t, "one", "Host")
	lobby, err := PutLobby(&dbtype.Lobby{Name: "Room"}, app, users[0])
	if err != nil {
		t.Fatal(err)
	}
	read := func() *dbtype.Server {
		t.Helper()
		now, err := GetLobby(lobby.ModelID())
		if err != nil || now == nil {
			t.Fatal(now, err)
		}
		return now.Lobby_Server
	}
	if ServerRecord(read()) != nil {
		t.Fatal("a record of nothing")
	}
	started := time.Now().UTC().Truncate(time.Millisecond)
	for _, tc := range []struct {
		record gameserver.Record
		status string
	}{
		{gameserver.Record{State: gameserver.Requested}, "Pending"},
		{gameserver.Record{State: gameserver.Starting, Started: started}, "Pending"},
		{gameserver.Record{State: gameserver.Ready, Started: started}, "Running"},
		{gameserver.Record{State: gameserver.Ready, Started: started, Heartbeat: started.Add(time.Second)}, "Online"},
		{gameserver.Record{State: gameserver.Failed, Started: started, Attempts: 2, NextTry: started.Add(4 * time.Second), Reason: gameserver.ReasonCrash}, "Failed"},
		{gameserver.Record{State: gameserver.Ended, Started: started, Attempts: 1, NextTry: started, Reason: gameserver.ReasonEnded}, "Succeeded"},
	} {
		if err := WriteServerRecord(lobby, tc.record); err != nil {
			t.Fatal(err)
		}
		server := read()
		got := ServerRecord(server)
		if got == nil || server.Status != tc.status {
			t.Fatalf("%s: %+v", tc.record.State, server)
		}
		// The heartbeat is the server's to write.
		want := tc.record
		want.Heartbeat = time.Time{}
		if *got != want {
			t.Fatalf("read %+v, wrote %+v", *got, want)
		}
	}
	if servers, total, err := AllServer(10, 1, ""); err != nil || total != 1 || len(servers) != 1 {
		t.Fatalf("%d records of one lobby: %v", total, err)
	}
	// What a pod of a server that is over still says changes nothing but the time.
	id := read().ModelID()
	if ticked, err := TickServer(id); err != nil || ticked.Status != "Succeeded" || ServerRecord(ticked).Heartbeat.Before(started) {
		t.Fatalf("%+v %v", ticked, err)
	}
	if err := WriteServerRecord(lobby, gameserver.Record{State: gameserver.Starting, Started: started}); err != nil {
		t.Fatal(err)
	}
	if ticked, err := TickServer(id); err != nil || ticked.Status != "Online" {
		t.Fatalf("%+v %v", ticked, err)
	}
	if err := SetServerAddress(id, "203.0.113.10", 30001); err != nil {
		t.Fatal(err)
	}
	if server := read(); server.Address != "203.0.113.10" || server.Port != 30001 || server.State != "starting" {
		t.Fatalf("%+v", server)
	}
}

// A server the jobs made has no state: the worker must not take it for its own.
func TestJobsServersHaveNoRecord(t *testing.T) {
	support.Storage(t)
	server, err := PutServer(&dbtype.Server{Name: "Old", Guid: "old", Status: "Pending", Port: 30000}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ticked, err := TickServer(server.ModelID())
	if err != nil || ticked.Status != "Online" || ServerRecord(ticked) != nil {
		t.Fatalf("%+v %v", ticked, err)
	}
}
