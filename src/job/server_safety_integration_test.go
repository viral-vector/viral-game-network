//go:build integration

package job

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"viral-game-network/src/cache"
	"viral-game-network/src/database"
	"viral-game-network/src/database/repository"
	dbtype "viral-game-network/src/database/type"
	"viral-game-network/src/gameserver"
	"viral-game-network/src/k8"
	"viral-game-network/tests/support"

	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
)

func cluster(t *testing.T) *fake.Clientset {
	t.Helper()
	support.Storage(t)
	client := fake.NewSimpleClientset(&v1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker"}})
	k8.ConfigureClient(client)
	t.Cleanup(func() { k8.ConfigureClient(nil) })
	return client
}

func game(t *testing.T, name string, change func(*dbtype.Application)) *dbtype.Application {
	t.Helper()
	app := &dbtype.Application{Name: name, Guid: name, Image: "game", Version: "1", Port: "4000", Command: "server", Lobby_Max_Players: "4", Lobby_Max_Persist: "30", Server_Mode: dbtype.ServerModeDedicated}
	if change != nil {
		change(app)
	}
	made, err := repository.PutApplication(app)
	if err != nil {
		t.Fatal(err)
	}
	return made
}

func room(t *testing.T, app *dbtype.Application, name string) *dbtype.Lobby {
	t.Helper()
	lobby, err := repository.PutLobby(&dbtype.Lobby{Name: name}, app, nil)
	if err != nil {
		t.Fatal(err)
	}
	return lobby
}

func current(t *testing.T, lobby *dbtype.Lobby) *dbtype.Lobby {
	t.Helper()
	now, err := repository.GetLobby(lobby.ModelID())
	if err != nil || now == nil {
		t.Fatalf("lobby: %+v %v", now, err)
	}
	return now
}

func podsMade(client *fake.Clientset) int {
	made := 0
	for _, action := range client.Actions() {
		if action.GetVerb() == "create" && action.GetResource().Resource == "pods" {
			made++
		}
	}
	return made
}

func setPod(t *testing.T, client *fake.Clientset, lobby *dbtype.Lobby, change func(*v1.Pod)) {
	t.Helper()
	pods := client.CoreV1().Pods("vgn-app")
	pod, err := pods.Get(context.Background(), strings.TrimPrefix(lobby.ModelID(), "Lobby:"), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	change(pod)
	if _, err := pods.Update(context.Background(), pod, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

// retryNow ends the wait before a lobby's next try.
func retryNow(t *testing.T, lobby *dbtype.Lobby) {
	t.Helper()
	if _, err := database.Query[any](`UPDATE type::record($id) SET server_next_try='2000-01-01T00:00:00Z';`, map[string]interface{}{"id": lobby.ModelID()}); err != nil {
		t.Fatal(err)
	}
}

func TestOnlyGamesWithDedicatedServersGetThem(t *testing.T) {
	client := cluster(t)
	unset := room(t, game(t, "unset", func(a *dbtype.Application) { a.Server_Mode = "" }), "Unset")
	none := room(t, game(t, "none", func(a *dbtype.Application) { a.Server_Mode = dbtype.ServerModeNone }), "None")
	wants := room(t, game(t, "dedicated", nil), "Dedicated")
	Job_Lobby_Server_Provisioner()
	if podsMade(client) != 1 || current(t, wants).Lobby_Server == nil || current(t, unset).Lobby_Server != nil || current(t, none).Lobby_Server != nil {
		t.Fatalf("%d pods made", podsMade(client))
	}
}

// Every waiting lobby is served in one pass, each on its own port.
func TestOnePassServesEveryWaitingLobby(t *testing.T) {
	client := cluster(t)
	app := game(t, "game", nil)
	var lobbies []*dbtype.Lobby
	for i := range 8 {
		lobbies = append(lobbies, room(t, app, fmt.Sprint("Room ", i)))
	}
	Job_Lobby_Server_Provisioner()
	ports := map[int32]bool{}
	for _, lobby := range lobbies {
		if server := current(t, lobby).Lobby_Server; server != nil {
			ports[server.Port] = true
		}
	}
	if len(ports) != 8 || podsMade(client) != 8 {
		t.Fatalf("%d lobbies on ports of their own, %d pods", len(ports), podsMade(client))
	}
	pod, err := client.CoreV1().Pods("vgn-app").Get(context.Background(), strings.TrimPrefix(lobbies[0].ModelID(), "Lobby:"), metav1.GetOptions{})
	if err != nil || pod.Spec.Containers[0].Resources.Limits.Memory().IsZero() || pod.Spec.Containers[0].Resources.Limits.Cpu().IsZero() {
		t.Fatalf("a server without limits: %+v %v", pod, err)
	}
}

func TestCrashingServerIsGivenUp(t *testing.T) {
	t.Setenv("VNET_SERVER_MAX_ATTEMPTS", "3")
	client := cluster(t)
	lobby := room(t, game(t, "game", nil), "Room")
	for try := 1; try <= 5; try++ {
		retryNow(t, lobby)
		Job_Lobby_Server_Provisioner()
		if try > 3 {
			if podsMade(client) != 3 {
				t.Fatalf("%d servers made, want 3", podsMade(client))
			}
			continue
		}
		setPod(t, client, lobby, func(pod *v1.Pod) { pod.Status.Phase = v1.PodFailed })
		Job_Lobby_Server_Stewardship()
		now := current(t, lobby)
		if now.Server_Attempts != try || now.Server_Error != gameserver.ReasonCrash || now.Lobby_Server != nil {
			t.Fatalf("after crash %d: %+v", try, now)
		}
		// Not before its time.
		Job_Lobby_Server_Provisioner()
		if podsMade(client) != try {
			t.Fatalf("retried at once: %d servers after %d crashes", podsMade(client), try)
		}
	}
	messages, err := cache.List("lobby:" + lobby.ModelID() + ":channel")
	if err != nil || strings.Count(strings.Join(messages, "\n"), noticeUnavailable) != 1 {
		t.Fatalf("the members were not told once: %v %v", messages, err)
	}
}

// Short matches that end by themselves are no failures; a server that only exits is.
func TestShortMatchesDoNotUseUpTheTries(t *testing.T) {
	client := cluster(t)
	lobby := room(t, game(t, "game", nil), "Room")
	for match := 1; match <= 9; match++ {
		reports := match <= 7
		retryNow(t, lobby)
		Job_Lobby_Server_Provisioner()
		server := current(t, lobby).Lobby_Server
		if server == nil {
			t.Fatalf("no server for match %d", match)
		}
		if reports {
			if _, err := repository.TickServer(server.ModelID()); err != nil {
				t.Fatal(err)
			}
		}
		setPod(t, client, lobby, func(pod *v1.Pod) {
			pod.Status.Phase = v1.PodSucceeded
			pod.CreationTimestamp = metav1.NewTime(time.Now().Add(-2 * time.Minute))
		})
		Job_Lobby_Server_Stewardship()
		want := 1
		if !reports {
			want = match - 6
		}
		if now := current(t, lobby); now.Server_Attempts != want || now.Server_Error != gameserver.ReasonEnded {
			t.Fatalf("match %d: %d tries used, want %d", match, now.Server_Attempts, want)
		}
	}
}

func TestServerThatNeverStartsIsEnded(t *testing.T) {
	client := cluster(t)
	lobby := room(t, game(t, "game", nil), "Room")
	Job_Lobby_Server_Provisioner()
	setPod(t, client, lobby, func(pod *v1.Pod) {
		pod.Status.Phase = v1.PodPending
		pod.CreationTimestamp = metav1.NewTime(time.Now().Add(-time.Minute))
	})
	Job_Lobby_Server_Stewardship()
	if current(t, lobby).Lobby_Server == nil {
		t.Fatal("ended while it may still start")
	}
	setPod(t, client, lobby, func(pod *v1.Pod) { pod.CreationTimestamp = metav1.NewTime(time.Now().Add(-time.Hour)) })
	Job_Lobby_Server_Stewardship()
	if now := current(t, lobby); now.Lobby_Server != nil || now.Server_Error != gameserver.ReasonStart || now.Server_Attempts != 1 {
		t.Fatalf("%+v", now)
	}
}

// A silent server is ended; one that had lived long starts the count anew.
func TestSilentServerIsEnded(t *testing.T) {
	client := cluster(t)
	lobby := room(t, game(t, "game", nil), "Room")
	Job_Lobby_Server_Provisioner()
	if err := repository.SetLobbyServerFailure(lobby.ModelID(), 4, time.Now(), gameserver.ReasonCrash); err != nil {
		t.Fatal(err)
	}
	setPod(t, client, lobby, func(pod *v1.Pod) {
		pod.Status.Phase = v1.PodRunning
		pod.Spec.NodeName = "worker"
		pod.CreationTimestamp = metav1.NewTime(time.Now().Add(-time.Hour))
	})
	server := current(t, lobby).Lobby_Server
	if _, err := repository.TickServer(server.ModelID()); err != nil {
		t.Fatal(err)
	}
	Job_Lobby_Server_Stewardship()
	if now := current(t, lobby).Lobby_Server; now == nil || now.Status != "Online" {
		t.Fatalf("a reporting server was ended: %+v", now)
	}
	if _, err := database.Query[any](`UPDATE type::record($id) SET date_updated=$then;`, map[string]interface{}{"id": server.ModelID(), "then": time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	Job_Lobby_Server_Stewardship()
	if now := current(t, lobby); now.Lobby_Server != nil || now.Server_Error != gameserver.ReasonSilent || now.Server_Attempts != 1 {
		t.Fatalf("%+v", now)
	}
}

// A cluster that is full or down costs a lobby no try; its game's own fault does.
func TestOnlyTheGamesFaultCostsATry(t *testing.T) {
	client := cluster(t)
	lobby := room(t, game(t, "game", nil), "Room")
	broken := errors.New("connection refused")
	client.PrependReactor("create", "pods", func(ktesting.Action) (bool, runtime.Object, error) { return broken != nil, nil, broken })
	Job_Lobby_Server_Provisioner()
	if now := current(t, lobby); now.Server_Attempts != 0 || now.Lobby_Server != nil {
		t.Fatalf("an outage cost a try: %+v", now)
	}
	broken = nil
	Job_Lobby_Server_Provisioner()
	if current(t, lobby).Lobby_Server == nil {
		t.Fatal("not served after the outage")
	}
	bad := room(t, game(t, "bad", func(a *dbtype.Application) { a.Port = "http" }), "Bad")
	Job_Lobby_Server_Provisioner()
	if now := current(t, bad); now.Server_Attempts != 1 || now.Server_Error != gameserver.ReasonRejected {
		t.Fatalf("a bad port cost no try: %+v", now)
	}
}
