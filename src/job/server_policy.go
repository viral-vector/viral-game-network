package job

import (
	"context"
	"log"
	"time"

	"viral-game-network/src/database/repository"
	dbtype "viral-game-network/src/database/type"
	"viral-game-network/src/gameserver"
	"viral-game-network/src/ministration"

	v1 "k8s.io/api/core/v1"
)

// What today's jobs do with a server that failed. The limits, and the reasons a
// member may read, are the gameserver package's; the worker of
// docs/DEDICATED_SERVERS_PLAN.md takes the rest over.

const noticeUnavailable = "Server:Unavailable"

// noteFailure counts a failed server against its lobby, and tells the members when
// it was the last try. `worked`: the server had done its job for a while, so the
// count starts anew.
func noteFailure(ctx context.Context, lobby *dbtype.Lobby, reason string, worked bool) {
	if lobby == nil || lobby.ID == nil || ctx.Err() != nil {
		return
	}
	attempts := lobby.Server_Attempts + 1
	if worked {
		attempts = 1
	}
	next := time.Now().Add(gameserver.RetryDelay(attempts))
	if err := repository.SetLobbyServerFailure(lobby.ModelID(), attempts, next, reason); err != nil {
		log.Printf("[server policy]ERROR: noting a failure of %s: %v", lobby.ModelID(), err)
		return
	}
	lobby.Server_Attempts = attempts
	if limit := gameserver.CurrentPolicy().MaxAttempts; attempts >= limit {
		log.Printf("[server policy]: %s has no tries left (%s)", lobby.ModelID(), reason)
		ministration.Service_Lobby_Notify(lobby.ModelID(), noticeUnavailable, "")
	}
}

// podAge is how long ago the pod was made; 0 when the cluster has not said.
func podAge(pod *v1.Pod, now time.Time) time.Duration {
	if pod.CreationTimestamp.IsZero() {
		return 0
	}
	return now.Sub(pod.CreationTimestamp.Time)
}

// serverAge is how long ago the server's record was made; 0 when it cannot be read.
func serverAge(server *dbtype.Server, now time.Time) time.Duration {
	made, err := time.Parse(time.RFC3339, server.Date_Created)
	if err != nil {
		return 0
	}
	return now.Sub(made)
}

// silentFor is how long ago the server last reported; 0 when it never has, or the
// time cannot be read.
func silentFor(server *dbtype.Server, now time.Time) time.Duration {
	if server == nil || server.Status != "Online" {
		return 0
	}
	last, err := time.Parse(time.RFC3339, server.Date_Updated)
	if err != nil {
		return 0
	}
	return now.Sub(last)
}

// waitingReason is what keeps a pending pod from starting (an image that cannot be
// pulled, no room on any node), for the log.
func waitingReason(pod *v1.Pod) string {
	for _, status := range pod.Status.ContainerStatuses {
		if status.State.Waiting != nil && status.State.Waiting.Reason != "" {
			return status.State.Waiting.Reason
		}
	}
	for _, condition := range pod.Status.Conditions {
		if condition.Status == v1.ConditionFalse && condition.Reason != "" {
			return condition.Reason
		}
	}
	return "unknown"
}
