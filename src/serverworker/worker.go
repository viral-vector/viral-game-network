// Package serverworker gives lobbies their dedicated servers, looks after them, and
// closes lobbies nobody uses (docs/DEDICATED_SERVERS_PLAN.md). Something says "look at this lobby"; the worker
// reads what is true, asks gameserver.Decide for one step, does it, and asks again
// until there is nothing to do.
package serverworker

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"viral-game-network/src/cache"
	"viral-game-network/src/database/repository"
	dbtype "viral-game-network/src/database/type"
	"viral-game-network/src/gameserver"
	"viral-game-network/src/k8"
	"viral-game-network/src/ministration"

	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/util/workqueue"
)

const (
	lobbyPrefix = "Lobby:"
	// looksAtOnce: lobbies worked on at the same time.
	looksAtOnce = 8
	// busyCheck: another process has the lobby's lock.
	busyCheck = time.Second
	// fullCheck: no node has a port free.
	fullCheck = 10 * time.Second
	// stuckAfter: a pod that should have ended this long ago is on a node that is gone.
	stuckAfter = time.Minute
	// droppedCheck: when to look at a dropped pod again, should the watch say nothing.
	droppedCheck = 10 * time.Second
	// mostTurns: how often a look starts over because a server is to be placed.
	mostTurns = 3
	// mostSteps a lobby can need in one look; more is a fault of ours.
	mostSteps = 20
)

// Worker works through a queue of lobby ids. A lobby is in it once, however often it
// is asked for, and never worked on twice at the same time.
type Worker struct {
	// Acts: false only says in the log what it would do.
	Acts  bool
	queue workqueue.TypedRateLimitingInterface[string]
	// ports: servers are placed one at a time (Launch). Taken before a lobby's lock.
	ports sync.Mutex
	// said is what an observer last logged of each lobby.
	said sync.Map
	// swept is when the last sweep went well (unix s).
	swept atomic.Int64
	// now is the clock; a test's may stand still.
	now func() time.Time
	// after is a test's hook: called when a step is done; an error ends the look, as a
	// worker that dies there would.
	after func(gameserver.Act) error
}

func New(acts bool) *Worker {
	return &Worker{
		Acts:  acts,
		now:   time.Now,
		queue: workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[string]()),
	}
}

// Look puts a lobby in the queue.
func (w *Worker) Look(id string) {
	if strings.HasPrefix(id, lobbyPrefix) && len(id) > len(lobbyPrefix) {
		w.queue.Add(id)
	}
}

// next works on one lobby; false when the queue is shut.
func (w *Worker) next(ctx context.Context) bool {
	id, shut := w.queue.Get()
	if shut {
		return false
	}
	defer w.queue.Done(id)
	if ctx.Err() != nil {
		return false
	}
	again, err := w.look(ctx, id)
	if err != nil {
		log.Printf("[server worker]ERROR: %s: %v", id, err)
		w.queue.AddRateLimited(id)
		return true
	}
	w.queue.Forget(id)
	if again > 0 {
		w.queue.AddAfter(id, again)
	}
	return true
}

// look reads without the lobby's lock, which players need to join and leave, and takes
// it only when there is something to do. Servers are placed one at a time, and that
// turn is waited for before the lock is taken.
func (w *Worker) look(ctx context.Context, id string) (time.Duration, error) {
	for range mostTurns {
		now, err := readScene(id, w.now())
		if err != nil {
			return 0, err
		}
		step := gameserver.Decide(now.facts, gameserver.CurrentPolicy(), w.now())
		if !w.Acts {
			if !now.facts.LobbyOpen && step.Act == gameserver.Rest {
				w.said.Delete(id)
			} else {
				w.observe(id, step)
			}
			return step.Again, nil
		}
		if step.Act == gameserver.Rest && !now.adoptable() {
			place, err := now.newPlace()
			if err != nil || place == nil {
				return step.Again, err
			}
		}
		again, toStart, err := w.work(ctx, id, step.Act == gameserver.Start)
		if err != nil || !toStart {
			return again, err
		}
	}
	return busyCheck, nil
}

// work settles a lobby with its lock held; toStart: what is left is to start its
// server, which takes a turn (placing).
func (w *Worker) work(ctx context.Context, id string, placing bool) (again time.Duration, toStart bool, err error) {
	if placing {
		w.ports.Lock()
		defer w.ports.Unlock()
	}
	held, err := cache.WithLock(ctx, "lobby-lifecycle-lock-"+strings.TrimPrefix(id, lobbyPrefix), 60*time.Second, func(ctx context.Context) error {
		var err error
		again, toStart, err = w.settle(ctx, id, placing)
		return err
	})
	if err == nil && !held {
		return busyCheck, false, nil
	}
	return again, toStart, err
}

// settle does step after step until there is nothing to do, and returns when to look
// again. The lobby's lock is held.
func (w *Worker) settle(ctx context.Context, id string, placing bool) (again time.Duration, toStart bool, err error) {
	for range mostSteps {
		if ctx.Err() != nil {
			return 0, false, ctx.Err()
		}
		now, err := readScene(id, w.now())
		if err != nil {
			return 0, false, err
		}
		if now.adoptable() {
			if err := repository.AdoptServer(now.lobby, now.server, *now.facts.Record); err != nil {
				return 0, false, err
			}
			log.Printf("[server worker]: took over the server of %s, %s", id, now.facts.Record.State)
			continue
		}
		place, err := now.newPlace()
		if err != nil {
			return 0, false, err
		}
		if place != nil {
			if err := repository.SetServerAddress(now.server.ModelID(), place.Address, place.Port); err != nil {
				return 0, false, err
			}
		}
		step := gameserver.Decide(now.facts, gameserver.CurrentPolicy(), w.now())
		if step.Act == gameserver.Rest {
			return step.Again, false, nil
		}
		if step.Act == gameserver.Start && !placing {
			return 0, true, nil
		}
		again, err := w.do(ctx, now, step)
		if err != nil || again > 0 {
			return again, false, err
		}
		if w.after != nil {
			if err := w.after(step.Act); err != nil {
				return 0, false, err
			}
		}
	}
	return 0, false, fmt.Errorf("no rest after %d steps", mostSteps)
}

// do does one step. A time says to leave the rest for then.
func (w *Worker) do(ctx context.Context, now *scene, step gameserver.Step) (time.Duration, error) {
	switch step.Act {
	case gameserver.Close:
		closed, err := repository.CloseUnusedLobby(now.lobby)
		if err != nil || !closed {
			return 0, err
		}
		log.Printf("[server worker]: closed %s, unused", now.id)
		tell(now.id, ministration.LobbyClosed)
		return 0, nil
	case gameserver.Write:
		return 0, now.write(step.Record)
	case gameserver.Stop:
		log.Printf("[server worker]: ending the pod of %s", now.id)
		if err := k8.DeleteServerPod(now.label); err != nil && !apierrors.IsNotFound(err) {
			return 0, err
		}
		return 0, nil
	case gameserver.Drop:
		log.Printf("[server worker]: dropping the pod of %s, its node does not answer", now.id)
		if err := k8.DropServerPod(now.pod); err != nil && !apierrors.IsNotFound(err) {
			return 0, err
		}
		// The watch tells when it has gone, which something may hold up.
		return droppedCheck, nil
	case gameserver.Forget:
		return 0, repository.DelServer(now.server.ModelID(), now.server)
	case gameserver.Start:
		place, err := Launch(ctx, now.lobby, now.label)
		switch {
		case errors.Is(err, k8.ErrNoOpenPort):
			log.Printf("[server worker]: no room for %s", now.id)
			return fullCheck, nil
		case GameFault(err):
			log.Printf("[server worker]: %s cannot have a server: %v", now.id, err)
			return 0, now.write(gameserver.StartFailed(*now.facts.Record, w.now()))
		case err != nil:
			return 0, err
		}
		log.Printf("[server worker]: a pod for %s on %s:%d", now.id, place.Address, place.Port)
		if w.after != nil {
			if err := w.after(gameserver.Start); err != nil {
				return 0, err
			}
		}
		if err := now.write(gameserver.Launched(*now.facts.Record, w.now())); err != nil {
			return 0, err
		}
		return 0, repository.SetServerAddress(now.server.ModelID(), place.Address, place.Port)
	}
	return 0, fmt.Errorf("unknown step %q", step.Act)
}

// observe logs what the worker would do, when that has changed.
func (w *Worker) observe(id string, step gameserver.Step) {
	would := string(step.Act)
	if step.Act == gameserver.Write {
		would += " " + string(step.Record.State) + " " + step.Record.Reason
	}
	if before, _ := w.said.Swap(id, would); before != would && !(before == nil && step.Act == gameserver.Rest) {
		log.Printf("[server worker]: would %s for %s", strings.TrimSpace(would), id)
	}
}

// scene is what was read of one lobby.
type scene struct {
	id, label string
	lobby     *dbtype.Lobby
	server    *dbtype.Server
	pod       *v1.Pod
	facts     gameserver.Facts
}

func readScene(id string, at time.Time) (*scene, error) {
	now := &scene{id: id, label: strings.TrimPrefix(id, lobbyPrefix)}
	var err error
	if now.lobby, err = repository.GetLobby(id); err != nil {
		return nil, err
	}
	// By its guid: a closed lobby's server is linked to nothing.
	if now.server, err = repository.GetServerByGuid(now.label); err != nil {
		return nil, err
	}
	if now.pod, err = k8.GetServerPod(now.label); err != nil {
		if !apierrors.IsNotFound(err) {
			return nil, err
		}
		now.pod = nil
	}
	if now.pod != nil && !k8.IsServerPod(now.pod) {
		return nil, fmt.Errorf("the pod %s is no game server", now.label)
	}
	now.facts = gameserver.Facts{LobbyOpen: now.lobby != nil}
	if now.lobby != nil {
		now.facts.Expires = now.lobby.Expires()
	}
	if now.lobby != nil && now.lobby.Lobby_Application != nil {
		now.facts.Wanted = now.lobby.Lobby_Application.Server_Mode == dbtype.ServerModeDedicated
	}
	if now.pod != nil {
		now.facts.Pod = &gameserver.Pod{Phase: gameserver.Phase(now.pod.Status.Phase)}
		if end := now.pod.DeletionTimestamp; end != nil {
			// The time it had to end by.
			now.facts.Pod.Leaving, now.facts.Pod.Stuck = true, at.Sub(end.Time) > stuckAfter
		}
		if now.facts.Pod.Phase == "" {
			now.facts.Pod.Phase = gameserver.Pending
		}
	}
	if now.server != nil {
		now.facts.Record = repository.ServerRecord(now.server)
		if now.facts.Record == nil {
			now.facts.Record = adopted(now.server, now.lobby)
		}
	}
	return now, nil
}

// adopted is the record of a server the scheduled jobs made, which has no state.
func adopted(server *dbtype.Server, lobby *dbtype.Lobby) *gameserver.Record {
	at := func(value string) time.Time {
		when, _ := time.Parse(time.RFC3339, value)
		return when
	}
	record := &gameserver.Record{State: gameserver.Starting, Started: at(server.Date_Created)}
	if lobby != nil {
		record.Attempts = lobby.Server_Attempts
	}
	switch server.Status {
	case "Online":
		record.State, record.Heartbeat = gameserver.Ready, at(server.Date_Updated)
	case "Running":
		record.State = gameserver.Ready
	}
	return record
}

// write stores where the server stands, and tells the lobby what it should know.
func (now *scene) write(record gameserver.Record) error {
	if now.lobby == nil {
		return fmt.Errorf("a record for a closed lobby")
	}
	if err := repository.WriteServerRecord(now.lobby, record); err != nil {
		return err
	}
	log.Printf("[server worker]: %s is %s %s", now.id, record.State, record.Reason)
	for _, notice := range notices(record, gameserver.CurrentPolicy().MaxAttempts) {
		tell(now.id, notice)
	}
	if now.server == nil {
		var err error
		if now.server, err = repository.GetServerByGuid(now.label); err != nil {
			return err
		}
	}
	return nil
}

// tell sends a lobby's members a notice. Nothing says it again later, so it is tried
// a few times.
func tell(id, notice string) {
	var err error
	for try := range 3 {
		time.Sleep(time.Duration(try) * 200 * time.Millisecond)
		if err = ministration.Service_Lobby_Notify(id, notice, ""); err == nil {
			return
		}
	}
	log.Printf("[server worker]ERROR: telling %s %q: %v", id, notice, err)
}

// notices are what a lobby is told of a new state, in the words its clients know.
// "Server:Online" is the heartbeat route's to say.
func notices(record gameserver.Record, maxAttempts int) []string {
	var told []string
	switch record.State {
	case gameserver.Ready:
		if record.Heartbeat.Before(record.Started) {
			told = append(told, "Server:Running")
		}
	case gameserver.Failed:
		told = append(told, "Server:Failed")
	case gameserver.Ended:
		told = append(told, "Server:Succeeded")
	default:
		return nil
	}
	if record.State != gameserver.Ready && record.Attempts >= maxAttempts {
		told = append(told, "Server:Unavailable")
	}
	return told
}

// adoptable: the scheduled jobs made its server, which has no state yet.
func (now *scene) adoptable() bool {
	return now.lobby != nil && now.server != nil && now.server.State == ""
}

// newPlace is where the server is reached when that is not what is stored: its node
// has a new address, or the worker died before it said so. Else nil.
func (now *scene) newPlace() (*Place, error) {
	if now.server == nil || now.pod == nil || now.pod.Status.Phase != v1.PodRunning || now.pod.Spec.NodeName == "" {
		return nil, nil
	}
	node, err := k8.GetNode(now.pod.Spec.NodeName)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	place := Place{Address: k8.GetNodeExternalIP(node), Port: k8.GetPodHostPort(now.pod)}
	if now.server.Address == place.Address && now.server.Port == place.Port {
		return nil, nil
	}
	return &place, nil
}
