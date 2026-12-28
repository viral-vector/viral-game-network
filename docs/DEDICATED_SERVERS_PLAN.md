# Dedicated servers: from scheduled jobs to an event-driven worker

Status, 2026-12-26: step 1 (the limits on today's jobs) is done. This is step 2: W1 to W5 are built,
and W6 has been tried on a test cluster; it now needs the deployed one.

## Why

Today three jobs look at every lobby and every pod each time they run. How fast a server
appears depends on how often something outside runs them, and nothing in this repository
does: `job.Start` has no caller, and a Kubernetes CronJob runs at most once a minute.

| | Today | After |
|---|---|---|
| A lobby asks for a server | seen at the next run, up to a minute | seen at once |
| A pod changes | the same | the cluster tells us |
| Load | every lobby and pod, every run | what changed, and a full look every 30 s |
| Two workers | locks in Redis | one leads, one waits |
| Where a server stands | spread over the pod, the record and the lobby | one state on the record |

## The idea

**An event only says "look at lobby X".** It carries no facts. The worker reads what is
true now (the lobby, its server record, its pod), decides one step, does it, and says when
to look again. A lost, late or repeated event does no harm, and a sweep every 30 seconds
looks at everything anyway. This is how Kubernetes' own controllers work; `client-go`,
already a dependency, has the parts.

```
 lobby made, left, closed ──┐
 a server's first heartbeat ├─> queue of lobby ids ─> worker: read, decide, act
 pod changed ───────────────┤     (one entry a lobby)        │
 sweep every 30 s ──────────┘            ^                   │
                                         └── look again in N s (retry, deadline)
```

## Decisions

D4 and D5 are settled as written (2026-12-24); the others are how it is built.

| # | Question | Answer |
|---|---|---|
| D1 | Where does it run? | Its own deployment of the same image (`VNET_JOB_NAME=server_worker`), two copies, one leading. Not in the web process: a crash or a deploy of one must not stop the other |
| D2 | How do events reach it from the web process? | Redis pub/sub on one channel, ids only. Lossy, and that is fine: the sweep catches it. A Redis stream adds acknowledgements we would not use |
| D3 | Who leads? | A Kubernetes Lease (`client-go` leader election). Port allocation then needs no lock; the lobby lock stays, since the web process changes lobbies too |
| D4 | When does a lobby get its server? | When it is made, as today. Later per game: when the host starts the match |
| D5 | Does an ended server come back by itself? | Yes while the lobby is open, as today. Later per game: no, the match is over |

## States

One field, `Server.state`, written only by the worker. `Server.status` stays for clients that
read it.

| State | Means | Leaves it when | Deadline, then |
|---|---|---|---|
| `requested` | the lobby wants one | a port and a node are found: `starting` | none: waits for room |
| `starting` | the pod is made | the first heartbeat: `ready` | 180 s: `ready` if the pod runs (some games never report), else `failed` |
| `ready` | players can join | the server says bye, or its pod ends: `ended` | 60 s without a heartbeat: `failed` |
| `failed` | with `reason` and `attempts` | its pod is gone and tries are left: `requested`, not before `next_try` | no tries left: stays, members told |
| `ended` | it ended by itself, as after a match | the same; a server that reported has used no try | |

The lobby closes: the pod is told to end, and the record goes with it, whatever the state.

There is no state for an empty server. It says so with its heartbeat (`players=0`), its lobby then
expires, and that ends it. Ending it earlier would only have it made anew (D5).

Holds are these deadlines. The worker does not sleep on them: it puts the lobby back in the
queue for that moment (`AddAfter`). They are stored as times on the record, so a restart loses
none.

## Parts

- [x] **W1 The decision, alone.** `src/gameserver`: `Decide(facts, policy, now)` gives one step and when
      to look again, with no database, cluster or clock in it. Every row of the table above is a test,
      and a simulation kills workers, loses events and breaks pods at random: never two pods, never
      more than the tries, always a running server or nothing in the end. The jobs share its limits.
- [x] **W2 The record.** `state`, `started`, `attempts`, `next_try`, `reason` and `last_heartbeat` on
      `Server` (`WriteServerRecord`, one a lobby). Deadlines follow from `started` and the heartbeat, so
      none is stored. Nothing writes a state yet, and the jobs' servers have none. The fields step 1
      put on the lobby go with the jobs in W6.
- [x] **W3 The worker.** `src/serverworker`: a queue with retries and one entry a lobby, a watch on the
      pods, the sweep, a lease for the lead, a health endpoint. It only logs what it would do until
      `VNET_SERVER_WORKER=act`. It takes over servers the jobs made. Nodes are not watched: a node
      that goes takes its pods along, and those are.
- [x] **W4 The events.** `src/serverevents`: the web process names a lobby that is made, left or
      closed, or whose server reports for the first time. Not needed: "joined", which changes
      nothing for the server, and a call to say bye, since a server that exits is told of by the
      cluster at once.
- [x] **W5 Lobby expiry and cluster events** move in. Expiry is a deadline like the others and comes
      before them; a lobby used between the look and the end stays open. The sweep finds expired
      lobbies of games without servers too. Cluster events come from a watch, not a list each second,
      and all of them again every five minutes, should the database have been away. A lobby
      without a server that reports is in use while a member is connected to its socket (the web process
      says so).
- [ ] **W6 The change-over.**
      - [x] Tried on a k3d cluster with only the rights README.md lists (`scripts/cluster-trial`): beside the
        jobs it changed nothing; in their place it kept the servers in play, gave a new lobby its server
        in 4 s and a lost one in 4 s, and a machine that died with three servers cost their lobbies 2.5
        minutes. That showed two things to change: it now writes a state for the servers it takes over,
        and drops a pod whose node does not say it ended for a minute (`gameserver.Drop`), unless its
        server still reports.
      - [ ] Every web process on W2 (6ef38c8) or later: the worker reads the heartbeats those store.
      - [ ] On the deployed cluster, without `act`, beside the jobs until both agree for a day.
      - [ ] `act`, and the jobs are deleted, `job.Start` and `robfig/cron` with them.
- [ ] **W7 What an operator sees.** Servers by state, time from request to ready, failures by reason, as
      Prometheus metrics; in the admin panel the state, reason and tries, and a "try again" button.

Each part is one pull request that leaves the service working. W1 and W2 change nothing for
players; W3 to W6 are the change itself.

## Checks

| What | How |
|---|---|
| Every state and deadline | W1's table tests |
| Lost, repeated and reordered events | the worker against the fake cluster, events dropped and shuffled at random: the end state must be the same |
| A worker that dies at any step | stop it after each write in turn, start another: one pod, one port, one record a lobby |
| Two workers | both started: one acts; the leader is killed, the other acts within half a minute |
| Speed | 100 lobbies at once: all have pods within 60 s, no port twice |
| On a real cluster | k3d: a good image, a missing one, one that exits, one that freezes, a node taken away |

## Left out here

- **Warm servers** and choosing a region: after this, and only when start-up feels slow. The worker
  then keeps a few servers in `ready` without a lobby.
- **More than 31 servers a node**: the port range (30000-30030) is fixed in `src/k8/k8.go`. Make it a
  setting before a game needs it.
- **Keeping a match through a server crash**: the game's own work.

## Not used: Agones

It runs game servers on Kubernetes, which is what this service does already, together with the
lobbies, players and codes Agones has no notion of. Taking it would add a second system to
operate and its SDK to every game, and leave the lobby side to us all the same.
