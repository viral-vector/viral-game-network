//go:build integration

package serverworker

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"viral-game-network/src/cache"
	"viral-game-network/src/database"
	"viral-game-network/src/database/repository"
	dbtype "viral-game-network/src/database/type"
	"viral-game-network/src/gameserver"
	"viral-game-network/src/k8"
	"viral-game-network/src/serverevents"
	"viral-game-network/tests/support"

	coordination "k8s.io/api/coordination/v1"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
)

// cluster has so many nodes, each with 31 ports.
func cluster(t *testing.T, nodes int) *fake.Clientset {
	t.Helper()
	support.Storage(t)
	var objects []runtime.Object
	for i := range nodes {
		objects = append(objects, &v1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprint("node", i)},
			Status:     v1.NodeStatus{Addresses: []v1.NodeAddress{{Type: v1.NodeExternalIP, Address: fmt.Sprint("203.0.113.", 10+i)}}},
		})
	}
	client := fake.NewSimpleClientset(objects...)
	k8.ConfigureClient(client)
	t.Cleanup(func() { k8.ConfigureClient(nil) })
	return client
}

func game(t *testing.T, name, mode string) *dbtype.Application {
	t.Helper()
	app, err := repository.PutApplication(&dbtype.Application{Name: name, Guid: name, Image: "game", Port: "4000", Command: "server", Lobby_Max_Players: "4", Lobby_Max_Persist: "30", Server_Mode: mode})
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func room(t *testing.T, app *dbtype.Application) *dbtype.Lobby {
	t.Helper()
	lobby, err := repository.PutLobby(&dbtype.Lobby{Name: "Room"}, app, nil)
	if err != nil {
		t.Fatal(err)
	}
	return lobby
}

func look(t *testing.T, w *Worker, lobby *dbtype.Lobby) time.Duration {
	t.Helper()
	again, err := w.look(context.Background(), lobby.ModelID())
	if err != nil {
		t.Fatal(err)
	}
	return again
}

func label(lobby *dbtype.Lobby) string { return strings.TrimPrefix(lobby.ModelID(), lobbyPrefix) }

func record(t *testing.T, lobby *dbtype.Lobby) (*dbtype.Server, *gameserver.Record) {
	t.Helper()
	server, err := repository.GetServerByGuid(label(lobby))
	if err != nil {
		t.Fatal(err)
	}
	return server, repository.ServerRecord(server)
}

func pod(client *fake.Clientset, lobby *dbtype.Lobby) *v1.Pod {
	found, err := client.CoreV1().Pods("vgn-app").Get(context.Background(), label(lobby), metav1.GetOptions{})
	if err != nil {
		return nil
	}
	return found
}

func setPhase(t *testing.T, client *fake.Clientset, lobby *dbtype.Lobby, phase v1.PodPhase) {
	t.Helper()
	now := pod(client, lobby)
	if now == nil {
		t.Fatal("no pod")
	}
	now.Status.Phase = phase
	now.Spec.NodeName = now.Spec.NodeSelector["kubernetes.io/hostname"]
	if _, err := client.CoreV1().Pods("vgn-app").Update(context.Background(), now, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func set(t *testing.T, id, change string) {
	t.Helper()
	if _, err := database.Query[any]("UPDATE type::record($id) SET "+change+";", map[string]interface{}{"id": id}); err != nil {
		t.Fatal(err)
	}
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

func TestALifeOfAServer(t *testing.T) {
	client := cluster(t, 1)
	w := New(true)
	lobby := room(t, game(t, "game", dbtype.ServerModeDedicated))
	if again := look(t, w, lobby); again <= 0 || again > 4*time.Minute {
		t.Fatalf("looks at a starting server again in %v", again)
	}
	server, now := record(t, lobby)
	if now == nil || now.State != gameserver.Starting || server.Address != "203.0.113.10" || server.Port == 0 || server.Status != "Pending" || pod(client, lobby) == nil {
		t.Fatalf("%+v %+v", server, now)
	}
	setPhase(t, client, lobby, v1.PodRunning)
	if _, err := repository.TickServer(server.ModelID()); err != nil {
		t.Fatal(err)
	}
	if again := look(t, w, lobby); again <= 0 || again > 62*time.Second {
		t.Fatalf("looks at a playing server again in %v", again)
	}
	if server, now = record(t, lobby); now.State != gameserver.Ready || server.Status != "Online" {
		t.Fatalf("%+v", server)
	}
	// It crashes, and is made anew when its wait is over.
	setPhase(t, client, lobby, v1.PodFailed)
	if again := look(t, w, lobby); again <= 0 || again > 2*time.Second || pod(client, lobby) != nil {
		t.Fatalf("again in %v, pod %v", again, pod(client, lobby))
	}
	if server, now = record(t, lobby); now.State != gameserver.Requested || now.Attempts != 1 || now.Reason != gameserver.ReasonCrash {
		t.Fatalf("%+v", now)
	}
	set(t, server.ModelID(), "next_try=''")
	look(t, w, lobby)
	if _, now = record(t, lobby); now.State != gameserver.Starting || pod(client, lobby) == nil || podsMade(client) != 2 {
		t.Fatalf("%+v, %d pods made", now, podsMade(client))
	}
	// The lobby closes.
	open, err := repository.GetLobby(lobby.ModelID())
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.DelLobby(open.ModelID(), open); err != nil {
		t.Fatal(err)
	}
	look(t, w, lobby)
	if server, _ := record(t, lobby); server != nil || pod(client, lobby) != nil {
		t.Fatalf("a closed lobby keeps %+v %+v", server, pod(client, lobby))
	}
}

// A worker dies after its 1st, 2nd, 3rd... step; the next one goes on from there.
func TestAWorkerDiesAtAnyStep(t *testing.T) {
	client := cluster(t, 1)
	app := game(t, "game", dbtype.ServerModeDedicated)
	dead := errors.New("the worker died")
	// No time passes, so the crashed server's next try never comes up here.
	moment := time.Now()
	still := func() *Worker {
		w := New(true)
		w.now = func() time.Time { return moment }
		return w
	}
	for deadly := 1; deadly <= 4; deadly++ {
		lobby := room(t, app)
		before := podsMade(client)
		for _, crash := range []bool{false, true} {
			if crash {
				setPhase(t, client, lobby, v1.PodFailed)
			}
			steps, dying := 0, still()
			dying.after = func(gameserver.Act) error {
				if steps++; steps == deadly {
					return dead
				}
				return nil
			}
			if _, err := dying.look(context.Background(), lobby.ModelID()); err != nil && !errors.Is(err, dead) {
				t.Fatal(err)
			}
			look(t, still(), lobby)
		}
		server, now := record(t, lobby)
		if now == nil || now.State != gameserver.Requested || now.Attempts != 1 || podsMade(client)-before != 1 || pod(client, lobby) != nil {
			t.Fatalf("died after step %d: %+v, %d pods made", deadly, now, podsMade(client)-before)
		}
		if server.Address == "" && deadly != 2 {
			t.Fatalf("died after step %d: no address", deadly)
		}
	}
	if servers, total, err := repository.AllServer(50, 1, ""); err != nil || total != 4 {
		t.Fatalf("%d records of 4 lobbies: %+v %v", total, servers, err)
	}
}

// A worker that died before it could store the address: the running pod tells it.
func TestTheAddressIsFoundAgain(t *testing.T) {
	client := cluster(t, 1)
	lobby := room(t, game(t, "game", dbtype.ServerModeDedicated))
	look(t, New(true), lobby)
	server, _ := record(t, lobby)
	set(t, server.ModelID(), "address='', port=0")
	setPhase(t, client, lobby, v1.PodRunning)
	look(t, New(true), lobby)
	if now, _ := record(t, lobby); now.Address != server.Address || now.Port != server.Port {
		t.Fatalf("%s:%d, was %s:%d", now.Address, now.Port, server.Address, server.Port)
	}
}

func TestAnObserverChangesNothing(t *testing.T) {
	client := cluster(t, 1)
	lobby := room(t, game(t, "game", dbtype.ServerModeDedicated))
	look(t, New(false), lobby)
	if server, _ := record(t, lobby); server != nil || podsMade(client) != 0 {
		t.Fatalf("%+v, %d pods", server, podsMade(client))
	}
}

// The node of a server is gone: its pod is told to end and never does.
func TestAPodOnADeadNodeIsDropped(t *testing.T) {
	client := cluster(t, 2)
	w := New(true)
	lobby := room(t, game(t, "game", dbtype.ServerModeDedicated))
	look(t, w, lobby)
	first := pod(client, lobby)
	stuck := first.DeepCopy()
	at := metav1.NewTime(time.Now().Add(-10 * time.Second))
	stuck.DeletionTimestamp = &at
	if _, err := client.CoreV1().Pods("vgn-app").Update(context.Background(), stuck, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if again := look(t, w, lobby); again <= 0 || pod(client, lobby) == nil || podsMade(client) != 1 {
		t.Fatalf("a pod that may still end was dropped; looks again in %v", again)
	}
	w.now = func() time.Time { return time.Now().Add(time.Minute) }
	look(t, w, lobby)
	var dropped *metav1.DeleteOptions
	for _, action := range client.Actions() {
		if drop, ok := action.(ktesting.DeleteActionImpl); ok && drop.GetResource().Resource == "pods" {
			dropped = &drop.DeleteOptions
		}
	}
	if dropped == nil || dropped.GracePeriodSeconds == nil || *dropped.GracePeriodSeconds != 0 || dropped.Preconditions == nil || dropped.Preconditions.UID == nil {
		t.Fatalf("the pod was not dropped at once, and it alone: %+v", dropped)
	}
	// Its loss is noted, and after the wait of a first try the next one is made.
	for _, later := range []time.Duration{2 * time.Minute, 3 * time.Minute} {
		w.now = func() time.Time { return time.Now().Add(later) }
		look(t, w, lobby)
	}
	if now := pod(client, lobby); now == nil || now.DeletionTimestamp != nil || podsMade(client) != 2 {
		t.Fatalf("no new server: %d made, %+v", podsMade(client), now)
	}
}

// Servers the scheduled jobs made are taken over as they stand.
func TestTheJobsServersAreTakenOver(t *testing.T) {
	client := cluster(t, 1)
	app := game(t, "game", dbtype.ServerModeDedicated)
	played, silent := room(t, app), room(t, app)
	for _, lobby := range []*dbtype.Lobby{played, silent} {
		server, err := repository.PutServer(&dbtype.Server{Name: "Old", Guid: label(lobby), Status: "Pending", Port: 30000}, lobby)
		if err != nil {
			t.Fatal(err)
		}
		// The job may have been stopped before it linked the two.
		if lobby != played {
			if err := repository.LinkLobbyServer(lobby, server); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := repository.TickServer(server.ModelID()); err != nil {
			t.Fatal(err)
		}
		if _, err := client.CoreV1().Pods("vgn-app").Create(context.Background(), &v1.Pod{ObjectMeta: metav1.ObjectMeta{Name: label(lobby), Namespace: "vgn-app", Labels: map[string]string{"app": label(lobby), "hostport": "30000"}}, Status: v1.PodStatus{Phase: v1.PodRunning}}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	made := podsMade(client)
	w := New(true)
	look(t, w, played)
	if server, now := record(t, played); now == nil || now.State != gameserver.Ready || now.Heartbeat.IsZero() || server.Status != "Online" || pod(client, played) == nil {
		t.Fatalf("a played server was not taken over as it stands: %+v %+v", server, now)
	}
	if now, err := repository.GetLobby(played.ModelID()); err != nil || now.Lobby_Server == nil {
		t.Fatalf("its lobby does not know it: %+v %v", now, err)
	}
	old, _ := record(t, silent)
	hoursAgo := func(hours int) string {
		return time.Now().Add(-time.Duration(hours) * time.Hour).UTC().Format(time.RFC3339)
	}
	set(t, old.ModelID(), "date_created='"+hoursAgo(2)+"', date_updated='"+hoursAgo(1)+"'")
	look(t, w, silent)
	if server, now := record(t, silent); now == nil || now.Reason != gameserver.ReasonSilent || server.ModelID() != old.ModelID() || pod(client, silent) != nil || podsMade(client) != made {
		t.Fatalf("%+v %+v", server, now)
	}
}

func TestOnlyTheGamesFaultCostsATry(t *testing.T) {
	client := cluster(t, 1)
	lobby := room(t, game(t, "game", dbtype.ServerModeDedicated))
	broken := errors.New("connection refused")
	client.PrependReactor("create", "pods", func(ktesting.Action) (bool, runtime.Object, error) { return broken != nil, nil, broken })
	w := New(true)
	if _, err := w.look(context.Background(), lobby.ModelID()); err == nil {
		t.Fatal("an outage went unseen")
	}
	if _, now := record(t, lobby); now.State != gameserver.Requested || now.Attempts != 0 {
		t.Fatalf("an outage cost a try: %+v", now)
	}
	broken = nil
	look(t, w, lobby)
	if _, now := record(t, lobby); now.State != gameserver.Starting {
		t.Fatalf("not served after the outage: %+v", now)
	}
	bad := game(t, "bad", dbtype.ServerModeDedicated)
	set(t, bad.ModelID(), "port='http'")
	hopeless := room(t, bad)
	t.Setenv("VNET_SERVER_MAX_ATTEMPTS", "2")
	for range 4 {
		look(t, w, hopeless)
		server, _ := record(t, hopeless)
		set(t, server.ModelID(), "next_try=''")
	}
	if _, now := record(t, hopeless); now.State != gameserver.Failed || now.Attempts != 2 || now.Reason != gameserver.ReasonRejected {
		t.Fatalf("%+v", now)
	}
	messages, err := cache.List("lobby:" + hopeless.ModelID() + ":channel")
	if err != nil || strings.Count(strings.Join(messages, "\n"), "Server:Unavailable") != 1 {
		t.Fatalf("the members were not told once: %v %v", messages, err)
	}
	// A full cluster: later, and no try lost.
	client.PrependReactor("list", "nodes", func(ktesting.Action) (bool, runtime.Object, error) { return true, &v1.NodeList{}, nil })
	waits := room(t, game(t, "waits", dbtype.ServerModeDedicated))
	if again := look(t, w, waits); again != fullCheck {
		t.Fatalf("a full cluster: again in %v", again)
	}
}

// The whole worker, live: 100 lobbies at once, half of the events lost.
func TestRunServesEverybody(t *testing.T) {
	defer func(before time.Duration) { sweepEvery = before }(sweepEvery)
	sweepEvery = 2 * time.Second
	client := cluster(t, 4)
	app := game(t, "game", dbtype.ServerModeDedicated)
	early := room(t, app)
	// Something else that runs beside the servers, such as this worker.
	if _, err := client.CoreV1().Pods("vgn-app").Create(context.Background(), &v1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "worker-7f9", Namespace: "vgn-app", Labels: map[string]string{"app": "worker"}}, Status: v1.PodStatus{Phase: v1.PodRunning}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	w := New(true)
	go func() {
		done <- k8.Lead(ctx, "vgn-server-worker", "test", func(ctx context.Context) {
			if err := w.Run(ctx); err != nil {
				t.Error(err)
			}
		})
	}()
	defer func() {
		stop()
		<-done
	}()
	wait := func(what string, limit time.Duration, is func() bool) {
		t.Helper()
		for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			if is() {
				return
			}
		}
		t.Fatalf("%s: not within %v", what, limit)
	}
	wait("the lobby there was before", 10*time.Second, func() bool { return pod(client, early) != nil })
	lobbies := []*dbtype.Lobby{early}
	started := time.Now()
	for i := range 99 {
		lobby := room(t, app)
		lobbies = append(lobbies, lobby)
		if i%2 == 0 {
			serverevents.Look(lobby.ModelID())
		}
	}
	wait("100 servers", 60*time.Second, func() bool {
		pods, err := client.CoreV1().Pods("vgn-app").List(ctx, metav1.ListOptions{})
		return err == nil && len(pods.Items) == 101
	})
	t.Logf("100 servers after %v", time.Since(started).Round(100*time.Millisecond))
	wait("their records", 20*time.Second, func() bool {
		places := map[string]bool{}
		for _, lobby := range lobbies {
			if server, now := record(t, lobby); now != nil && now.State == gameserver.Starting && server.Port != 0 {
				places[fmt.Sprint(server.Address, ":", server.Port)] = true
			}
		}
		return len(places) == 100
	})
	// The cluster's own word, with nobody telling.
	setPhase(t, client, early, v1.PodFailed)
	wait("a crash seen and a new server", 20*time.Second, func() bool {
		_, now := record(t, early)
		return now != nil && now.State == gameserver.Starting && now.Attempts == 1 && pod(client, early) != nil
	})
	if _, err := New(true).look(ctx, lobbyPrefix+"worker-7f9"); err == nil {
		t.Fatal("took another pod for a game server")
	}
	if _, err := client.CoreV1().Pods("vgn-app").Get(ctx, "worker-7f9", metav1.GetOptions{}); err != nil {
		t.Fatal("another pod was ended", err)
	}
	if made := podsMade(client) - 1; made != 101 {
		t.Fatalf("%d pods made for 100 lobbies and one crash", made)
	}
	if !w.Healthy(time.Now()) || w.Healthy(time.Now().Add(time.Hour)) {
		t.Fatal("health does not follow the sweeps")
	}
}

// One leads; when it ends, the other does.
func TestTheStandbyTakesOver(t *testing.T) {
	cluster(t, 1)
	leads := make(chan string, 4)
	start := func(name string) (stop func()) {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			k8.Lead(ctx, "lease", name, func(ctx context.Context) {
				leads <- name
				<-ctx.Done()
			})
		}()
		return func() { cancel(); <-done }
	}
	next := func(want string) {
		t.Helper()
		select {
		case got := <-leads:
			if got != want {
				t.Fatalf("%s leads, want %s", got, want)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("%s never leads", want)
		}
	}
	stopFirst := start("first")
	next("first")
	stopSecond := start("second")
	defer stopSecond()
	select {
	case name := <-leads:
		t.Fatalf("%s leads beside the first", name)
	case <-time.After(3 * time.Second):
	}
	stopFirst()
	next("second")
}

// The lease cannot be renewed: the work ends before anybody else may start.
func TestALostLeaseEndsTheWorkFirst(t *testing.T) {
	client := cluster(t, 1)
	var refuse, working atomic.Bool
	client.PrependReactor("update", "leases", func(action ktesting.Action) (bool, runtime.Object, error) {
		lease := action.(ktesting.UpdateAction).GetObject().(*coordination.Lease)
		renewing := lease.Spec.HolderIdentity != nil && *lease.Spec.HolderIdentity == "first"
		return refuse.Load() && renewing, nil, errors.New("the cluster does not answer")
	})
	begun, over := make(chan struct{}), make(chan error, 1)
	go func() {
		over <- k8.Lead(context.Background(), "lease", "first", func(ctx context.Context) {
			working.Store(true)
			close(begun)
			<-ctx.Done()
			// Longer than the other waits between two looks at the lease.
			time.Sleep(6 * time.Second)
			working.Store(false)
		})
	}()
	<-begun
	next, stop := context.WithCancel(context.Background())
	defer stop()
	leads := make(chan bool, 1)
	go k8.Lead(next, "lease", "second", func(context.Context) { leads <- working.Load() })
	refuse.Store(true)
	select {
	case both := <-leads:
		if both {
			t.Fatal("two at work at once")
		}
	case <-time.After(60 * time.Second):
		t.Fatal("nobody took over")
	}
	if err := <-over; err == nil {
		t.Fatal("a lost lead is no error")
	}
}

// Players need a lobby's lock to join and leave: a look with nothing to do, or that
// cannot read the cluster, does without it.
func TestAnIdleLookLeavesTheLockAlone(t *testing.T) {
	client := cluster(t, 1)
	w := New(true)
	lobby := room(t, game(t, "game", dbtype.ServerModeDedicated))
	look(t, w, lobby)
	held, err := cache.WithLock(context.Background(), "lobby-lifecycle-lock-"+label(lobby), time.Minute, func(context.Context) error {
		if again := look(t, w, lobby); again <= busyCheck {
			return fmt.Errorf("an idle look waited for the lock: again in %v", again)
		}
		client.PrependReactor("get", "pods", func(ktesting.Action) (bool, runtime.Object, error) {
			return true, nil, errors.New("the cluster does not answer")
		})
		if _, err := w.look(context.Background(), lobby.ModelID()); err == nil || !strings.Contains(err.Error(), "does not answer") {
			return fmt.Errorf("a look that cannot read said %v", err)
		}
		return nil
	})
	if err != nil || !held {
		t.Fatal(held, err)
	}
}

// Who is told to stop finishes first, and only then may the next one start.
func TestTheLeadIsHeldUntilTheWorkHasEnded(t *testing.T) {
	cluster(t, 1)
	ctx, stop := context.WithCancel(context.Background())
	begun, over := make(chan struct{}), make(chan error, 1)
	var finished atomic.Bool
	go func() {
		over <- k8.Lead(ctx, "lease", "first", func(ctx context.Context) {
			close(begun)
			<-ctx.Done()
			time.Sleep(3 * time.Second)
			finished.Store(true)
		})
	}()
	<-begun
	next, stopNext := context.WithCancel(context.Background())
	defer stopNext()
	leads := make(chan bool, 1)
	go k8.Lead(next, "lease", "second", func(context.Context) { leads <- finished.Load() })
	stop()
	if err := <-over; err != nil || !finished.Load() {
		t.Fatalf("it ended with %v, its work finished: %t", err, finished.Load())
	}
	select {
	case after := <-leads:
		if !after {
			t.Fatal("two at work at once")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("nobody leads")
	}
}
