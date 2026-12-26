//go:build integration

package serverworker

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
	"viral-game-network/src/cache"
	"viral-game-network/src/database"
	"viral-game-network/src/database/repository"
	dbtype "viral-game-network/src/database/type"

	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func unusedFor(t *testing.T, lobby *dbtype.Lobby, d time.Duration) {
	t.Helper()
	set(t, lobby.ModelID(), "date_updated='"+time.Now().Add(-d).UTC().Format(time.RFC3339)+"'")
}

func isOpen(t *testing.T, lobby *dbtype.Lobby) bool {
	t.Helper()
	now, err := repository.GetLobby(lobby.ModelID())
	if err != nil {
		t.Fatal(err)
	}
	return now != nil
}

// A lobby nobody uses is closed, and its server goes with it. One in use is not, nor
// is one of a game that says nothing of how long.
func TestAnUnusedLobbyIsClosed(t *testing.T) {
	client := cluster(t, 1)
	w := New(true)
	served, plain := game(t, "served", dbtype.ServerModeDedicated), game(t, "plain", dbtype.ServerModeNone)
	unlimited := game(t, "unlimited", dbtype.ServerModeNone)
	set(t, unlimited.ModelID(), "lobby_max_persist=''")
	played, left := room(t, served), room(t, plain)
	used, kept := room(t, plain), room(t, unlimited)
	look(t, w, played)
	if again := look(t, w, used); again <= 29*time.Minute || again > 30*time.Minute {
		t.Fatalf("a lobby in use is looked at again in %v", again)
	}
	for _, lobby := range []*dbtype.Lobby{played, left, kept} {
		unusedFor(t, lobby, 31*time.Minute)
	}
	// Broken ones: a lobby of no game, and one without dates.
	orphan, dateless := room(t, plain), room(t, plain)
	if _, err := database.Query[any]("DELETE Lobby_Application WHERE in=type::record($id);", map[string]interface{}{"id": orphan.ModelID()}); err != nil {
		t.Fatal(err)
	}
	unusedFor(t, orphan, time.Hour)
	set(t, dateless.ModelID(), "date_updated=NONE")
	work, err := repository.ServerWork(time.Now())
	if err != nil || len(work) != 2 || !slices.Contains(work, played.ModelID()) || !slices.Contains(work, left.ModelID()) {
		t.Fatalf("the sweep finds %v, %v; want %s and %s", work, err, played.ModelID(), left.ModelID())
	}

	look(t, New(false), left)
	if !isOpen(t, left) {
		t.Fatal("an observer closed a lobby")
	}
	for _, lobby := range []*dbtype.Lobby{played, left, used, kept} {
		look(t, w, lobby)
	}
	if isOpen(t, played) || isOpen(t, left) || !isOpen(t, used) || !isOpen(t, kept) {
		t.Fatal("not the unused lobbies were closed")
	}
	for _, lobby := range []*dbtype.Lobby{played, left} {
		history, err := cache.List("lobby:" + lobby.ModelID() + ":channel")
		if err != nil || len(history) == 0 || !strings.Contains(history[len(history)-1], "Server:Lobby Closed") {
			t.Fatalf("its members were told %v, %v", history, err)
		}
	}
	if server, _ := record(t, played); server != nil || pod(client, played) != nil {
		t.Fatalf("a closed lobby keeps its server: %+v", server)
	}
}

// Used between the look and the end: it stays.
func TestALobbyUsedMeanwhileStays(t *testing.T) {
	cluster(t, 1)
	lobby := room(t, game(t, "plain", dbtype.ServerModeNone))
	unusedFor(t, lobby, time.Hour)
	read, err := repository.GetLobby(lobby.ModelID())
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.TouchPlayedLobby(lobby.ModelID(), 12*time.Hour); err != nil {
		t.Fatal(err)
	}
	if closed, err := repository.CloseUnusedLobby(read); err != nil || closed || !isOpen(t, lobby) {
		t.Fatalf("closed %t, %v", closed, err)
	}
	unusedFor(t, lobby, time.Hour)
	if read, err = repository.GetLobby(lobby.ModelID()); err != nil {
		t.Fatal(err)
	}
	if closed, err := repository.CloseUnusedLobby(read); err != nil || !closed || isOpen(t, lobby) {
		t.Fatalf("closed %t, %v", closed, err)
	}
}

// The running worker finds an unused lobby by itself, and records what the cluster says.
func TestRunClosesLobbiesAndRecordsEvents(t *testing.T) {
	defer func(before time.Duration) { sweepEvery = before }(sweepEvery)
	sweepEvery = time.Second
	client := cluster(t, 1)
	say := func(name string) {
		t.Helper()
		if _, err := client.CoreV1().Events("vgn-app").Create(context.Background(), &v1.Event{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "vgn-app", UID: types.UID(name)},
			Type:       v1.EventTypeWarning, Message: name, InvolvedObject: v1.ObjectReference{Name: "game"},
		}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	recorded := func(want int) {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			events, total, err := repository.AllSystemEvents(10, 1)
			if err == nil && total == want && events[0].Severity == "warning" && events[0].Ref_Target == "game" {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("%d events, %v; want %d", total, err, want)
			}
		}
	}
	say("before it ran")
	lobby := room(t, game(t, "plain", dbtype.ServerModeNone))
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- New(true).Run(ctx) }()
	defer func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	unusedFor(t, lobby, time.Hour)
	for end := time.Now().Add(20 * time.Second); isOpen(t, lobby); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("an unused lobby stays open")
		}
	}
	recorded(1)
	say("while it runs")
	recorded(2)
}
