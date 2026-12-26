package serverworker

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"sync"
	"time"

	"viral-game-network/src/database/repository"
	"viral-game-network/src/k8"
	"viral-game-network/src/pubsub"
	"viral-game-network/src/serverevents"

	v1 "k8s.io/api/core/v1"
)

// JobName starts the worker (VNET_JOB_NAME). Unlike the scheduled jobs it stays.
const JobName = "server_worker"

// sweepEvery: how often every lobby is looked at, whatever was or was not said.
var sweepEvery = 30 * time.Second

// eventsAgain: how often every cluster event there is gets recorded again, should the
// database have been away.
const eventsAgain = 5 * time.Minute

// Main runs the worker until ctx ends, or until it loses its lead: then it returns an
// error, and whoever started it starts it again. What it was doing is finished first. VNET_SERVER_WORKER=act lets it act;
// otherwise it only logs what it would do.
func Main(ctx context.Context) error {
	identity, err := os.Hostname()
	if err != nil {
		return err
	}
	worker := New(os.Getenv("VNET_SERVER_WORKER") == "act")
	leading := false
	var state sync.Mutex
	port := os.Getenv("VNET_WORKER_PORT")
	if port == "" {
		port = "8081"
	}
	health := &http.Server{Addr: ":" + port, ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		state.Lock()
		leads := leading
		state.Unlock()
		if leads && !worker.Healthy(time.Now()) {
			http.Error(response, "no sweep went well lately", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintf(response, "ok, leading: %t, acting: %t\n", leads, worker.Acts)
	})}
	go func() {
		if err := health.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Printf("[server worker]ERROR: health: %v", err)
		}
	}()
	defer health.Close()
	log.Printf("[server worker]: %s waits to lead, acting: %t", identity, worker.Acts)
	return k8.Lead(ctx, "vgn-server-worker", identity, func(ctx context.Context) {
		log.Printf("[server worker]: %s leads", identity)
		worker.swept.Store(time.Now().Unix())
		state.Lock()
		leading = true
		state.Unlock()
		if err := worker.Run(ctx); err != nil && ctx.Err() == nil {
			// Without its watch it is blind but for the sweep: better a new one.
			log.Fatalf("[server worker]: %v", err)
		}
	})
}

// Healthy: its sweeps go well.
func (w *Worker) Healthy(now time.Time) bool {
	return now.Sub(time.Unix(w.swept.Load(), 0)) < 4*sweepEvery
}

// Run works until ctx ends.
func (w *Worker) Run(ctx context.Context) error {
	var working sync.WaitGroup
	for range looksAtOnce {
		working.Go(func() {
			for w.next(ctx) {
			}
		})
	}
	defer working.Wait()
	defer w.queue.ShutDown()

	events := pubsub.Sub(serverevents.Channel)
	defer pubsub.Close(events)
	if err := k8.WatchServerPods(ctx, func(name string) { w.Look(lobbyPrefix + name) }); err != nil {
		return err
	}
	if w.Acts {
		if err := k8.WatchEvents(ctx, eventsAgain, func(event *v1.Event) {
			if err := RecordClusterEvent(event); err != nil {
				log.Printf("[server worker]ERROR: cluster event %s: %v", event.Name, err)
			}
		}); err != nil {
			return err
		}
	}
	w.sweep()
	ticker := time.NewTicker(sweepEvery)
	defer ticker.Stop()
	messages := events.Channel()
	for {
		select {
		case <-ctx.Done():
			return nil
		case message, open := <-messages:
			if !open {
				return fmt.Errorf("the event channel closed")
			}
			w.Look(message.Payload)
		case <-ticker.C:
			w.sweep()
		}
	}
}

// sweep puts every lobby that has or wants a server, or has expired, in the queue. Pods
// without any are told of by the watch.
func (w *Worker) sweep() {
	ids, err := repository.ServerWork(w.now())
	if err != nil {
		log.Printf("[server worker]ERROR: sweep: %v", err)
		return
	}
	for _, id := range ids {
		w.Look(id)
	}
	w.swept.Store(time.Now().Unix())
}
