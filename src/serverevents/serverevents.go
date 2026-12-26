// Package serverevents wakes the server worker (docs/DEDICATED_SERVERS_PLAN.md). An
// event says "look at this lobby" and nothing else: the worker reads what is true. A
// lost one is found by its sweep, so nobody waits for or depends on them.
package serverevents

import (
	"log"

	"viral-game-network/src/pubsub"
)

// Channel carries lobby ids ("Lobby:<key>").
const Channel = "server-worker:look"

// Look asks the worker to look at a lobby now.
func Look(lobbyID string) {
	if err := pubsub.Pub(Channel, []byte(lobbyID)); err != nil {
		log.Printf("[server events]: %s waits for the next sweep: %v", lobbyID, err)
	}
}
