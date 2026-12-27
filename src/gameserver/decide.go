package gameserver

import "time"

// State is where a lobby's server stands. Only the worker writes it.
type State string

const (
	// Requested: the lobby wants a server; it waits for its next try, or for room.
	Requested State = "requested"
	// Starting: its pod is made, and has not shown yet that it can be played on.
	Starting State = "starting"
	// Ready: players can join.
	Ready State = "ready"
	// Failed: it broke, or could not be made (Record.Reason).
	Failed State = "failed"
	// Ended: it ended by itself, as after a match.
	Ended State = "ended"
)

// Record is what is stored of a lobby's server. It outlives its pods, so that the
// tries are counted.
type Record struct {
	State State
	// Started: when the pod of now was made; zero before the first.
	Started time.Time
	// Heartbeat: when a server of this lobby last reported; zero: never.
	Heartbeat time.Time
	// Attempts: failures in a row. NextTry: not before this.
	Attempts int
	NextTry  time.Time
	Reason   string
}

// Phase is what the cluster says of a pod.
type Phase string

const (
	Pending   Phase = "Pending"
	Running   Phase = "Running"
	Succeeded Phase = "Succeeded"
	Broken    Phase = "Failed"
)

// Pod is a lobby's pod in the cluster. Leaving: it was told to end and still does.
// Stuck: and it should long have, so its node is gone or out of reach.
type Pod struct {
	Phase   Phase
	Leaving bool
	Stuck   bool
}

// Facts are what is true of one lobby now.
type Facts struct {
	// LobbyOpen: the lobby exists.
	LobbyOpen bool
	// Expires: when it is closed unless it is used before; zero: never.
	Expires time.Time
	// Wanted: its game has dedicated servers (dbtype.ServerModeDedicated).
	Wanted bool
	// Record and Pod: nil when there is none.
	Record *Record
	Pod    *Pod
}

// Act is one thing the worker does. Each can be repeated without harm, and the
// worker may die after any: the facts then say how to go on.
type Act string

const (
	// Rest: nothing to do; look again after Step.Again (0: only when told).
	Rest Act = "rest"
	// Close: delete the lobby, unless it was used meanwhile. Its server then follows.
	Close Act = "close"
	// Write: store Step.Record (made if there is none).
	Write Act = "write"
	// Start: make the pod, then store Started's result. Failing that, StartFailed.
	Start Act = "start"
	// Stop: tell the pod to end.
	Stop Act = "stop"
	// Drop: take the pod out of the cluster without its node's word that it ended.
	Drop Act = "drop"
	// Forget: delete the record.
	Forget Act = "forget"
)

// Step is the answer of Decide.
type Step struct {
	Act    Act
	Record Record
	Again  time.Duration
}

// leavingCheck: how soon to look at a pod that was told to end, should the
// cluster's word of it be missed.
const leavingCheck = 10 * time.Second

// Decide is the next step for one lobby.
func Decide(facts Facts, policy Policy, now time.Time) Step {
	if !facts.LobbyOpen || facts.Expires.IsZero() {
		return serve(facts, policy, now)
	}
	left := facts.Expires.Sub(now)
	if left <= 0 {
		return Step{Act: Close}
	}
	step := serve(facts, policy, now)
	if step.Act == Rest && (step.Again == 0 || left < step.Again) {
		step.Again = left
	}
	return step
}

// serve is the next step for a lobby's server.
func serve(facts Facts, policy Policy, now time.Time) Step {
	record, pod := facts.Record, facts.Pod
	if pod != nil && pod.Leaving {
		if pod.Stuck && !(facts.LobbyOpen && record != nil && now.Sub(record.Heartbeat) <= policy.HeartbeatTimeout) {
			return Step{Act: Drop}
		}
		// A server that still reports is played on: only the cluster has lost sight of it.
		// Its name and port are free only when it has gone.
		return Step{Act: Rest, Again: leavingCheck}
	}
	if !facts.LobbyOpen || record == nil {
		switch {
		case pod != nil:
			return Step{Act: Stop}
		case record != nil:
			return Step{Act: Forget}
		case facts.LobbyOpen && facts.Wanted:
			return Step{Act: Write, Record: Record{State: Requested}}
		}
		return Step{Act: Rest}
	}
	switch record.State {
	case Starting, Ready:
		return attend(*record, pod, policy, now)
	case Failed, Ended:
		return revive(*record, pod, facts.Wanted, policy, now)
	}
	// Requested.
	switch {
	case pod != nil:
		// Made by a worker that died before it could say so.
		return Step{Act: Write, Record: Launched(*record, now)}
	case !facts.Wanted:
		return Step{Act: Forget}
	case now.Before(record.NextTry):
		return Step{Act: Rest, Again: record.NextTry.Sub(now)}
	}
	return Step{Act: Start}
}

// attend looks after a server that has a pod.
func attend(record Record, pod *Pod, policy Policy, now time.Time) Step {
	reported := !record.Heartbeat.IsZero() && !record.Heartbeat.Before(record.Started)
	age, silent := now.Sub(record.Started), now.Sub(record.Heartbeat)
	end := func(state State, reason string, worked bool) Step {
		return Step{Act: Write, Record: over(record, state, reason, worked, now)}
	}
	switch {
	case pod == nil:
		return end(Failed, ReasonLost, age >= StableAfter)
	case pod.Phase == Broken:
		return end(Failed, ReasonCrash, age >= StableAfter)
	case pod.Phase == Succeeded:
		// A match may be short: one that reported and ended by itself has worked.
		return end(Ended, ReasonEnded, reported || age >= StableAfter)
	case reported && silent > policy.HeartbeatTimeout:
		return end(Failed, ReasonSilent, age >= StableAfter)
	case record.State == Starting && reported:
		record.State = Ready
		return Step{Act: Write, Record: record}
	case record.State == Starting && age > policy.StartTimeout:
		if pod.Phase == Pending {
			return end(Failed, ReasonStart, false)
		}
		// It runs and never reports: some games do not.
		record.State = Ready
		return Step{Act: Write, Record: record}
	case reported:
		return Step{Act: Rest, Again: policy.HeartbeatTimeout - silent + time.Second}
	case record.State == Starting:
		return Step{Act: Rest, Again: policy.StartTimeout - age + time.Second}
	}
	return Step{Act: Rest}
}

// revive brings a server that is over back to Requested, if its game and its
// tries allow.
func revive(record Record, pod *Pod, wanted bool, policy Policy, now time.Time) Step {
	switch {
	case pod != nil:
		return Step{Act: Stop}
	case !wanted:
		return Step{Act: Forget}
	case record.Attempts >= policy.MaxAttempts:
		return Step{Act: Rest}
	}
	record.State = Requested
	return Step{Act: Write, Record: record}
}

// over is the record of a server that ended for reason. `worked`: it had done its
// job for a while, so the count of failures starts anew.
func over(record Record, state State, reason string, worked bool, now time.Time) Record {
	record.State, record.Reason = state, reason
	record.Attempts++
	if worked {
		record.Attempts = 1
	}
	record.NextTry = now.Add(RetryDelay(record.Attempts))
	return record
}

// Launched is the record once the pod is made.
func Launched(record Record, now time.Time) Record {
	record.State, record.Started = Starting, now
	return record
}

// StartFailed is the record when the pod cannot be made and the game itself is at
// fault. A cluster that is down or full is not a failure: the worker looks again.
func StartFailed(record Record, now time.Time) Record {
	return over(record, Failed, ReasonRejected, false, now)
}
