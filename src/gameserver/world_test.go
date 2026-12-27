package gameserver

import (
	"fmt"
	"math/rand"
	"testing"
	"time"
)

// world is one lobby, its record and its pod, and a worker that may die between
// any two of the things it does. A pod told to end takes a while.
type world struct {
	t        *testing.T
	rng      *rand.Rand
	now      time.Time
	open     bool
	wanted   bool
	record   *Record
	pod      *Pod
	gone     time.Time
	made     int
	history  []string
	deadlies float64
	// dead: the node its pod is on; what is told to end there never does.
	dead bool
}

func (w *world) say(format string, args ...any) {
	w.history = append(w.history, w.now.Format("04:05 ")+fmt.Sprintf(format, args...))
}

func (w *world) dies() bool { return w.rng.Float64() < w.deadlies }

// look is one visit of the worker: steps until there is nothing to do. It returns
// when to look again (0: only when told).
func (w *world) look() time.Duration {
	for range 50 {
		step := Decide(Facts{LobbyOpen: w.open, Wanted: w.wanted, Record: w.record, Pod: w.pod}, limits, w.now)
		if w.dies() {
			w.say("the worker dies before %s", step.Act)
			return time.Second
		}
		switch step.Act {
		case Rest:
			return step.Again
		case Write:
			record := step.Record
			w.record = &record
			w.say("%s %s, %d tries", record.State, record.Reason, record.Attempts)
		case Forget:
			w.record = nil
			w.say("forgotten")
		case Stop:
			w.pod.Leaving, w.gone = true, w.now.Add(time.Duration(w.rng.Intn(30))*time.Second)
			w.say("told to end")
		case Drop:
			w.pod = nil
			w.say("dropped")
		case Start:
			if w.pod != nil {
				w.t.Fatalf("a second pod\n%v", w.history)
			}
			w.pod = &Pod{Phase: Pending}
			w.made++
			w.say("pod made")
			if w.dies() {
				w.say("the worker dies before it could say so")
				return time.Second
			}
			record := Launched(*w.record, w.now)
			w.record = &record
		}
	}
	w.t.Fatalf("the worker never rests\n%v", w.history)
	return 0
}

// run passes time: the worker looks when it asked to, when something happened
// (unless that word is lost), and every 30 s.
func (w *world) run(length time.Duration, happen func() bool) {
	next, sweep := w.now, w.now
	for end := w.now.Add(length); w.now.Before(end); w.now = w.now.Add(time.Second) {
		told := happen()
		if w.pod != nil && w.pod.Leaving {
			switch {
			case w.dead:
				w.pod.Stuck = w.now.After(w.gone.Add(time.Minute))
			case !w.now.Before(w.gone):
				w.pod, told = nil, true
			}
		}
		if told && w.rng.Float64() < 0.3 {
			told = false
		}
		if !told && w.now.Before(next) && w.now.Before(sweep) {
			continue
		}
		if !w.now.Before(sweep) {
			sweep = w.now.Add(30 * time.Second)
		}
		next = w.now.Add(24 * time.Hour)
		if again := w.look(); again > 0 {
			next = w.now.Add(again)
		}
		if w.record != nil && w.record.Attempts > limits.MaxAttempts {
			w.t.Fatalf("%d tries\n%v", w.record.Attempts, w.history)
		}
	}
}

func newWorld(t *testing.T, seed int64) *world {
	return &world{t: t, rng: rand.New(rand.NewSource(seed)), now: at, open: true, wanted: true, deadlies: 0.1}
}

// Whatever happens to pods, workers and events: never two pods, never more than the
// tries, and once things calm down a server that runs, or nothing left at all.
func TestTheWorkerAlwaysGetsThere(t *testing.T) {
	for seed := range int64(400) {
		w := newWorld(t, seed)
		w.run(20*time.Minute, func() bool {
			if w.pod == nil || w.pod.Leaving {
				return false
			}
			healthy := w.pod.Phase == Running && w.now.Second()%10 == 0
			if healthy && w.record != nil {
				w.record.Heartbeat = w.now
			}
			switch chance := w.rng.Float64(); {
			case w.pod.Phase == Pending && chance < 0.1:
				w.pod.Phase = Running
			case chance < 0.002:
				w.pod.Phase = Broken
			case chance < 0.004:
				w.pod.Phase = Succeeded
			case chance < 0.005:
				w.pod = nil
			default:
				return false
			}
			w.say("the pod changes")
			return true
		})
		// Calm: what happened last is seen, then pods start and report. A lobby out of
		// tries gets no more by itself.
		w.deadlies = 0
		w.look()
		if w.record != nil && w.record.Attempts >= limits.MaxAttempts {
			w.record.Attempts = 0
		}
		w.run(15*time.Minute, func() bool {
			if w.pod == nil || w.pod.Leaving {
				return false
			}
			changed := w.pod.Phase == Pending
			if changed {
				w.pod.Phase = Running
			}
			if w.pod.Phase == Running && w.record != nil && w.now.Second()%10 == 0 {
				w.record.Heartbeat = w.now
			}
			return changed
		})
		if w.record == nil || w.record.State != Ready || w.pod == nil || w.pod.Phase != Running {
			t.Fatalf("seed %d: %+v %+v\n%v", seed, w.record, w.pod, w.history)
		}
		w.open = false
		w.run(2*time.Minute, func() bool { return false })
		if w.record != nil || w.pod != nil {
			t.Fatalf("seed %d: a closed lobby keeps %+v %+v", seed, w.record, w.pod)
		}
	}
}

// A server that only crashes is made as often as the tries allow, then no more.
func TestACrashingServerIsGivenUp(t *testing.T) {
	for seed := range int64(50) {
		w := newWorld(t, seed)
		w.deadlies = 0
		w.run(time.Hour, func() bool {
			if w.pod == nil || w.pod.Leaving || w.pod.Phase == Broken {
				return false
			}
			w.pod.Phase = Broken
			return true
		})
		if w.made != limits.MaxAttempts || w.record.State != Failed || w.pod != nil {
			t.Fatalf("seed %d: %d servers made, %+v", seed, w.made, w.record)
		}
	}
}

// A node dies with a server on it: the lobby gets another one elsewhere.
func TestADeadNodeCostsNoLobbyItsServer(t *testing.T) {
	for seed := range int64(50) {
		w := newWorld(t, seed)
		report := func() bool {
			if w.dead || w.pod == nil || w.pod.Leaving {
				return false
			}
			w.pod.Phase = Running
			w.record.Heartbeat = w.now
			return false
		}
		w.run(5*time.Minute, report)
		w.dead = true
		made := w.made
		w.run(10*time.Minute, func() bool {
			if w.made > made {
				w.dead = false
			}
			return report()
		})
		if w.made != made+1 || w.record.State != Ready || w.pod == nil || w.pod.Leaving {
			t.Fatalf("seed %d: %d servers made after the node died, %+v\n%v", seed, w.made-made, w.record, w.history)
		}
	}
}
