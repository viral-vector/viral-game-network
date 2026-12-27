package gameserver

import (
	"testing"
	"time"
)

var (
	at     = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	limits = Policy{StartTimeout: 3 * time.Minute, HeartbeatTimeout: time.Minute, MaxAttempts: 5}
)

func ago(d time.Duration) time.Time { return at.Add(-d) }

func TestDecide(t *testing.T) {
	running, pending := &Pod{Phase: Running}, &Pod{Phase: Pending}
	starting := func(age time.Duration) *Record { return &Record{State: Starting, Started: ago(age), Attempts: 2} }
	ready := func(age, silent time.Duration) *Record {
		return &Record{State: Ready, Started: ago(age), Heartbeat: ago(silent), Attempts: 2}
	}
	open := func(record *Record, pod *Pod) Facts {
		return Facts{LobbyOpen: true, Wanted: true, Record: record, Pod: pod}
	}
	for name, tc := range map[string]struct {
		facts    Facts
		act      Act
		state    State
		reason   string
		attempts int
		again    time.Duration
	}{
		"a new lobby":                          {facts: open(nil, nil), act: Write, state: Requested},
		"a game without servers":               {facts: Facts{LobbyOpen: true}, act: Rest},
		"nothing at all":                       {facts: Facts{}, act: Rest},
		"a pod nobody knows":                   {facts: open(nil, running), act: Stop},
		"a lobby that closed":                  {facts: Facts{Record: ready(time.Hour, 0), Pod: running}, act: Stop},
		"its pod still leaves":                 {facts: Facts{Record: ready(time.Hour, 0), Pod: &Pod{Phase: Running, Leaving: true}}, act: Rest, again: leavingCheck},
		"its node is out of reach":             {facts: open(&Record{State: Failed, Attempts: 1}, &Pod{Phase: Running, Leaving: true, Stuck: true}), act: Drop},
		"its node is cut off, it is played on": {facts: open(ready(time.Hour, 10*time.Second), &Pod{Phase: Running, Leaving: true, Stuck: true}), act: Rest, again: leavingCheck},
		"the same, and the lobby closed":       {facts: Facts{Record: ready(time.Hour, 10*time.Second), Pod: &Pod{Phase: Running, Leaving: true, Stuck: true}}, act: Drop},
		"its pod has gone":                     {facts: Facts{Record: ready(time.Hour, 0)}, act: Forget},
		"requested":                            {facts: open(&Record{State: Requested}, nil), act: Start},
		"between two tries":                    {facts: open(&Record{State: Requested, NextTry: at.Add(4 * time.Second)}, nil), act: Rest, again: 4 * time.Second},
		"made by a worker that died":           {facts: open(&Record{State: Requested, Attempts: 2}, pending), act: Write, state: Starting, attempts: 2},
		"switched off before it started":       {facts: Facts{LobbyOpen: true, Record: &Record{State: Requested}}, act: Forget},
		"starting":                             {facts: open(starting(time.Minute), pending), act: Rest, again: 2*time.Minute + time.Second},
		"runs, has not reported":               {facts: open(starting(time.Minute), running), act: Rest, again: 2*time.Minute + time.Second},
		"first heartbeat":                      {facts: open(&Record{State: Starting, Started: ago(time.Minute), Heartbeat: at}, running), act: Write, state: Ready},
		"a heartbeat of the one before":        {facts: open(&Record{State: Starting, Started: ago(time.Minute), Heartbeat: ago(time.Hour)}, running), act: Rest, again: 2*time.Minute + time.Second},
		"starts too long":                      {facts: open(starting(4*time.Minute), pending), act: Write, state: Failed, reason: ReasonStart, attempts: 3},
		"runs and never reports":               {facts: open(starting(4*time.Minute), running), act: Write, state: Ready, attempts: 2},
		"ready, reports":                       {facts: open(ready(time.Hour, 20*time.Second), running), act: Rest, again: 41 * time.Second},
		"ready, never reported":                {facts: open(&Record{State: Ready, Started: ago(time.Hour)}, running), act: Rest},
		"silent after long":                    {facts: open(ready(time.Hour, 2*time.Minute), running), act: Write, state: Failed, reason: ReasonSilent, attempts: 1},
		"silent soon":                          {facts: open(ready(3*time.Minute, 2*time.Minute), running), act: Write, state: Failed, reason: ReasonSilent, attempts: 3},
		"crashed":                              {facts: open(ready(time.Minute, 0), &Pod{Phase: Broken}), act: Write, state: Failed, reason: ReasonCrash, attempts: 3},
		"crashed after long":                   {facts: open(ready(time.Hour, 0), &Pod{Phase: Broken}), act: Write, state: Failed, reason: ReasonCrash, attempts: 1},
		"a short match":                        {facts: open(ready(time.Minute, 0), &Pod{Phase: Succeeded}), act: Write, state: Ended, reason: ReasonEnded, attempts: 1},
		"only exits":                           {facts: open(starting(time.Second), &Pod{Phase: Succeeded}), act: Write, state: Ended, reason: ReasonEnded, attempts: 3},
		"its pod was taken away":               {facts: open(ready(time.Minute, 0), nil), act: Write, state: Failed, reason: ReasonLost, attempts: 3},
		"failed, its pod is there":             {facts: open(&Record{State: Failed, Attempts: 1}, running), act: Stop},
		"failed, tries left":                   {facts: open(&Record{State: Failed, Attempts: 4}, nil), act: Write, state: Requested, attempts: 4},
		"failed, none left":                    {facts: open(&Record{State: Failed, Attempts: 5}, nil), act: Rest},
		"ended, tries left":                    {facts: open(&Record{State: Ended, Attempts: 1}, nil), act: Write, state: Requested, attempts: 1},
		"failed, switched off":                 {facts: Facts{LobbyOpen: true, Record: &Record{State: Failed, Attempts: 1}}, act: Forget},
		"expired, played on by nobody":         {facts: Facts{LobbyOpen: true, Expires: ago(0), Wanted: true, Record: ready(time.Hour, 0), Pod: running}, act: Close},
		"expired, its pod still leaves":        {facts: Facts{LobbyOpen: true, Expires: ago(time.Hour), Pod: &Pod{Phase: Running, Leaving: true}}, act: Close},
		"expires before anything else":         {facts: Facts{LobbyOpen: true, Expires: at.Add(5 * time.Second), Wanted: true, Record: ready(time.Hour, 20*time.Second), Pod: running}, act: Rest, again: 5 * time.Second},
		"expires after the next look":          {facts: Facts{LobbyOpen: true, Expires: at.Add(time.Hour), Wanted: true, Record: ready(time.Hour, 20*time.Second), Pod: running}, act: Rest, again: 41 * time.Second},
		"expires, no servers":                  {facts: Facts{LobbyOpen: true, Expires: at.Add(time.Hour)}, act: Rest, again: time.Hour},
		"a closed lobby does not expire":       {facts: Facts{Expires: ago(time.Hour), Record: ready(time.Hour, 0)}, act: Forget},
		"switched off while it is played on":   {facts: Facts{LobbyOpen: true, Record: ready(time.Hour, 0), Pod: running}, act: Rest, again: time.Minute + time.Second},
	} {
		step := Decide(tc.facts, limits, at)
		if step.Act != tc.act || step.Again != tc.again {
			t.Errorf("%s: %s, again in %v; want %s in %v", name, step.Act, step.Again, tc.act, tc.again)
			continue
		}
		if step.Act == Write && (step.Record.State != tc.state || step.Record.Reason != tc.reason || step.Record.Attempts != tc.attempts) {
			t.Errorf("%s: %+v; want %s %q, %d attempts", name, step.Record, tc.state, tc.reason, tc.attempts)
		}
	}
}

func TestStartFailedCountsAndWaits(t *testing.T) {
	got := StartFailed(Record{State: Requested, Attempts: 2}, at)
	if got.State != Failed || got.Reason != ReasonRejected || got.Attempts != 3 || !got.NextTry.Equal(at.Add(8*time.Second)) {
		t.Fatalf("%+v", got)
	}
}

func TestRetryDelayDoublesToALimit(t *testing.T) {
	for attempts, want := range map[int]time.Duration{0: 2 * time.Second, 1: 2 * time.Second, 2: 4 * time.Second, 5: 32 * time.Second, 20: maxRetryDelay, 5000: maxRetryDelay} {
		if got := RetryDelay(attempts); got != want {
			t.Errorf("after %d failures: %v, want %v", attempts, got, want)
		}
	}
}

func TestPolicyFromEnvironment(t *testing.T) {
	t.Setenv("VNET_SERVER_START_TIMEOUT", "300")
	t.Setenv("VNET_SERVER_HEARTBEAT_TIMEOUT", "1")
	t.Setenv("VNET_SERVER_MAX_ATTEMPTS", "many")
	want := Policy{StartTimeout: 5 * time.Minute, HeartbeatTimeout: time.Minute, MaxAttempts: 5}
	if got := CurrentPolicy(); got != want {
		t.Fatalf("%+v, want %+v", got, want)
	}
}
