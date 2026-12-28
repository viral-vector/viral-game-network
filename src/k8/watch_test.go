package k8

import (
	"context"
	"errors"
	"testing"
	"time"

	"k8s.io/client-go/tools/leaderelection/resourcelock"
)

// slowLock takes its time to answer.
type slowLock struct {
	resourcelock.Interface
	takes time.Duration
	err   error
}

func (l *slowLock) Update(context.Context, resourcelock.LeaderElectionRecord) error {
	time.Sleep(l.takes)
	return l.err
}

func TestALeaseIsHeldFromWhenItsRenewalWasAskedFor(t *testing.T) {
	const holdFor = 400 * time.Millisecond
	ours := resourcelock.LeaderElectionRecord{HolderIdentity: "us"}
	for name, tc := range map[string]struct {
		lock *slowLock
		// stops: how long after the renewal began the work is told to stop.
		stops time.Duration
	}{
		"a quick answer": {&slowLock{}, holdFor},
		"a slow answer":  {&slowLock{takes: 300 * time.Millisecond}, holdFor},
		"no renewal":     {&slowLock{err: errors.New("no answer")}, 0},
	} {
		stopped := make(chan time.Time, 1)
		lock := &heldLock{Interface: tc.lock, holdFor: holdFor, finish: func() {}, doubt: time.AfterFunc(time.Hour, func() { stopped <- time.Now() })}
		began := time.Now()
		if err := lock.Update(context.Background(), ours); !errors.Is(err, tc.lock.err) {
			t.Fatalf("%s: %v", name, err)
		}
		select {
		case at := <-stopped:
			if took := at.Sub(began); tc.stops == 0 || took < tc.stops-20*time.Millisecond || took > tc.stops+150*time.Millisecond {
				t.Errorf("%s: stopped after %v, want %v", name, took, tc.stops)
			}
		case <-time.After(2 * holdFor):
			if tc.stops != 0 {
				t.Errorf("%s: never stopped", name)
			}
		}
		lock.doubt.Stop()
	}
}

// client-go frees a lost lease with an empty holder: the work has ended by then.
func TestALeaseIsFreedAfterTheWork(t *testing.T) {
	finished := false
	freed := &recordingLock{update: func() bool { return finished }}
	lock := &heldLock{Interface: freed, holdFor: time.Hour, doubt: time.NewTimer(time.Hour), finish: func() { finished = true }}
	if err := lock.Update(context.Background(), resourcelock.LeaderElectionRecord{}); err != nil || !freed.after {
		t.Fatalf("freed before the work had ended: %v", err)
	}
}

type recordingLock struct {
	resourcelock.Interface
	update func() bool
	after  bool
}

func (l *recordingLock) Update(context.Context, resourcelock.LeaderElectionRecord) error {
	l.after = l.update()
	return nil
}
