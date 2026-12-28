# Viral Game Network

Viral Game Network is a game backend for managing players, multiplayer lobbies,
and game-server pods. It includes a web administration panel and uses Kubernetes
to provision game servers, SurrealDB for storage, and Redis for messaging.
See [LICENSE](LICENSE) for permitted use.

## Features

- Guest player sessions and a separate administrator login.
- Public and private lobbies with invitation codes and player limits.
- Game-server provisioning, heartbeat readiness, and lifecycle cleanup.
- Lobby chat and live status notifications.
- Web administration for applications, players, lobbies, servers, and settings.

## Technologies and why they fit

| Technology | Role and rationale |
| --- | --- |
| Go and Fiber | Power the HTTP API, administration panel, and background workers. Go's concurrency model fits handling player connections alongside game-server lifecycle work. |
| Kubernetes and [K3s](https://docs.k3s.io/) | Kubernetes runs game servers as pods and provides scheduling and lifecycle management. K3s is a lightweight Kubernetes distribution that makes smaller deployments practical; the backend uses the standard Kubernetes API. |
| [SurrealDB](https://surrealdb.com/docs/learn/data-models/graph/overview) | Stores players, games, lobbies, servers, and configuration. Its graph relationships fit lobby membership and the links between a lobby, its game, and its server. |
| Redis | Provides caching, chat history, publish/subscribe messaging, rate limits, and shared locks. These support live updates and coordination between backend workers. |
| Pug, Stimulus, and Bulma | Pug renders the administration pages, Stimulus adds browser interactions, and Bulma supplies the layout and styling. Together they support a responsive interface built around server-rendered HTML. |
| Docker | Packages the backend and web assets into one image, giving the web application and scheduled workers a consistent deployment environment. |

## Boot and deploy

You need Docker, reachable Redis and SurrealDB services, and a Kubernetes cluster
for running game servers. Use SurrealDB 3.3.0 with this app.
For existing SurrealDB 2 data, follow the official
[export/import upgrade guide](https://surrealdb.com/docs/build/migrating/from-old-surrealdb-versions/2x-to-3x)
before switching the database service to version 3.

1. Clone the repository and create your configuration:

   ```sh
   git clone https://github.com/viral-vector/viral-game-network.git
   cd viral-game-network
   cp .env.example .env
   ```

2. Edit `.env`: replace the admin and database passwords, set a random API key,
   and set a separate private `VNET_TOKEN_KEY` containing at least 32 random bytes.
   Configure the Redis and SurrealDB endpoints for your deployment. Set
   `VNET_HOST` to an address your game pods can reach, and leave `VNET_JOB_NAME`
   empty to start the web application. Keep `.env` private.

3. Build the application image:

   ```sh
   docker build -f docker/Dockerfile -t viral-game-network .
   ```

4. Run it with your configured services:

   ```sh
   docker run --rm --name viral-game-network --env-file .env \
     -p 3000:3000 viral-game-network
   ```

   The service addresses in `.env` must be reachable from the container. The
   example uses `cache` and `store` as hostnames; replace them or attach the
   container to the Docker network containing those services.

5. Open `http://localhost:3000/auth/admin` and sign in with the admin credentials
   configured in `.env`. Register your game applications through the admin panel.

Browser games that connect players directly (WebRTC) use the lobby socket for
setup messages and need these optional settings:

- `VNET_CORS_ORIGINS`: comma-separated origins allowed to call the API from a
  browser (none by default).
- `VNET_TRUSTED_PROXIES`: comma-separated addresses or CIDR ranges of your reverse
  proxies (none by default). Set it behind a proxy or ingress: rate limits then count
  each client by `X-Forwarded-For`; without it all players share one limit.
- `VNET_STUN_URLS`, `VNET_TURN_URLS`, `VNET_TURN_SECRET`, `VNET_TURN_TTL`: the ICE
  servers `GET /api/lobby/:id/ice` returns to lobby members. TURN credentials are
  short-lived coturn REST credentials from the shared secret;
  `docker/coturn/turnserver.conf` is a sample coturn configuration. Use coturn 4.16.0
  or later, set `external-ip` when the machine is behind NAT, and `cert` and `pkey`
  for `turns:` URLs. Every guest can get credentials, so keep its quotas.

A private lobby opens by its invitation code alone: `POST /api/lobby/join` with
`{"code","app"}` (at least 6 characters). Wrong codes are limited to 20 a minute for
one address, here and on `/api/lobby/:id/join`. Of two lobbies with one code, it
opens the first that set it.
`POST /api/lobby/:id/leave` ends the caller's membership; a host that leaves hands
the lobby to another member, and the last to leave closes it. `POST /auth/lobby`
with a valid player token returns a fresh one for the same player.

A lobby socket frame `{"type":"signal","to":"<member key>","data":...}` reaches only
that member, as `{"type":"signal","from":"<member key>","data":...}`, and is never
stored in the lobby history. Browsers pass their token as the socket's second
subprotocol: `new WebSocket(url, ["vgn", token])`. A socket opened that way gets
`{"type":"ready"}` after the history replay: signals to the member reach it from then on.

Limits on every lobby socket, also for games that only chat: frames up to 16 KiB,
chat messages up to 4096 bytes, 20 a second with bursts of 40
(`VNET_LOBBY_CHAT_RATE`, `VNET_LOBBY_CHAT_BURST`), 50 signals a second with bursts
of 200. A message over a limit is dropped with an `{"error":...}` reply; a socket
that goes on sending what is refused (100, and then more than one a second) is closed.

Schedule recurring workers using the same image and service configuration, with
`VNET_JOB_NAME` set to `monitoring`, `lobby_server_provisioner`,
`lobby_server_stewardship`, or `lobby_stewardship`. Each of these runs
once and exits; the web container does not run them automatically.

A game gets servers only when its **Servers** setting in the admin panel says "One for
each lobby"; games of before this setting have none until you switch it on. Each
server is held to the game's CPU and memory (default 1 CPU, 1 GiB). A server that
crashes, does not start within three minutes, or stops reporting for one minute is
ended and made anew, after a wait that doubles from two seconds; after five failures
in a row the lobby gets no more, and its members are told `Server:Unavailable`. A
server that reported and then ended by itself is no failure. The
lobby's `server_error` (from the worker below: its server's `reason`) says why. `.env.example` lists these limits.

A server reports with `GET /api/host/:id/tick`, every 10 to 20 seconds. That also
keeps its lobby from expiring, for up to 12 hours; a server nobody plays on should
send `?players=0`, so that its lobby can. Without a server that reports, a lobby stays open
while a member is connected to its socket, for up to the same 12 hours
(`VNET_LOBBY_MAX_HOURS`).

Players are guests: one who has not signed in for 30 days (`VNET_GUEST_DAYS`) and is in no
lobby is deleted. Sign-ins from one address are limited to 60 a minute, an admin's to 10.
A token that no longer holds is answered with 401. A lobby's host ends another's membership
with `POST /api/lobby/:id/remove` and `{"user": key}`.

`/health` says that the process runs: use it for a liveness probe. `/ready` answers 503 while
the database does not: use it for readiness and for monitoring. A lost connection to the
database is made again by itself, so nothing needs a restart then.

**The server worker** (new, on trial) will replace these four jobs: it gives lobbies their
servers, closes lobbies nobody uses and records what the cluster says. It acts within a
second of what happens to a server, where they act when they are next run. Run the image with `VNET_JOB_NAME=server_worker` as a deployment of
two copies, outside the `vgn-app` namespace, where `lobby_server_stewardship` ends every
pod without a lobby; one leads, the other takes over within 40 seconds of a crash, or at once when the first is stopped. As it is it only logs
what it would do, so it can run beside the jobs. With `VNET_SERVER_WORKER=act` it does
it: stop the jobs first, and have every web process on this version (an older one does not
store heartbeats where the worker reads them). It answers on port 8081 (`VNET_WORKER_PORT`) for a liveness
probe, and its credentials must also allow `list` and `watch` on pods and events and `get`, `create` and
`update` on `leases` in `vgn-app`.

For game-server provisioning, create the `vgn-app` namespace and give the backend
Kubernetes credentials that can manage game pods and read nodes and pods across
namespaces. Run the image in Kubernetes with a service account, or mount a readable
kubeconfig into the container and set `KUBECONFIG` to its path. Expose public
installations through an HTTPS ingress or reverse proxy, and persist your database
and Redis data in the services hosting them.
