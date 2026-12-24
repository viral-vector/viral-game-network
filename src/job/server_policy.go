package job

import (
	"context"
	"errors"
	"log"
	"math"
	"os"
	"strconv"
	"time"

	"viral-game-network/src/database/repository"
	dbtype "viral-game-network/src/database/type"
	"viral-game-network/src/ministration"

	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// How long a game server may take, and how often a lobby may try again. Without
// these a bad image stays pending until the lobby expires, a crashing server is
// made anew for ever, and a frozen one stays "Online".

// serverPolicy is a deployment's own, from the environment.
type serverPolicy struct {
	// startTimeout: a pod still pending after this is given up.
	startTimeout time.Duration
	// heartbeatTimeout: a server that has reported and then says nothing for this
	// long is given up. One that never reports is judged by its pod alone.
	heartbeatTimeout time.Duration
	// maxAttempts: failures in a row before the lobby gets no more servers.
	maxAttempts int
}

const (
	// firstRetryDelay doubles with each failure.
	firstRetryDelay = 2 * time.Second
	maxRetryDelay   = 5 * time.Minute
	// stableAfter: a server that lived this long worked, so its end starts the
	// count of failures anew.
	stableAfter = 5 * time.Minute
)

// Why a lobby's last server failed, as its members may read it (server_error).
const (
	failureStart      = "start-timeout"
	failureCrash      = "crashed"
	failureEnded      = "ended"
	failureSilent     = "stopped-responding"
	failureLost       = "lost"
	failureRejected   = "rejected"
	noticeUnavailable = "Server:Unavailable"
)

// errApplication marks a fault in the application's own settings.
var errApplication = errors.New("application settings")

func envNumber(name string, fallback, least int) int {
	if value, err := strconv.Atoi(os.Getenv(name)); err == nil && value >= least {
		return value
	}
	return fallback
}

func currentPolicy() serverPolicy {
	return serverPolicy{
		startTimeout:     time.Duration(envNumber("VNET_SERVER_START_TIMEOUT", 180, 10)) * time.Second,
		heartbeatTimeout: time.Duration(envNumber("VNET_SERVER_HEARTBEAT_TIMEOUT", 60, 10)) * time.Second,
		maxAttempts:      envNumber("VNET_SERVER_MAX_ATTEMPTS", 5, 1),
	}
}

// retryDelay is the wait after the `attempts`th failure in a row.
func retryDelay(attempts int) time.Duration {
	delay := float64(firstRetryDelay) * math.Pow(2, float64(max(attempts, 1)-1))
	return time.Duration(min(delay, float64(maxRetryDelay)))
}

// lobbyFault: trying again soon cannot help, and it is this game's doing. A
// cluster that is down or full is not.
func lobbyFault(err error) bool {
	return errors.Is(err, errApplication) || apierrors.IsInvalid(err) || apierrors.IsBadRequest(err) || apierrors.IsForbidden(err)
}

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
	next := time.Now().Add(retryDelay(attempts))
	if err := repository.SetLobbyServerFailure(lobby.ModelID(), attempts, next, reason); err != nil {
		log.Printf("[server policy]ERROR: noting a failure of %s: %v", lobby.ModelID(), err)
		return
	}
	lobby.Server_Attempts = attempts
	if limit := currentPolicy().maxAttempts; attempts >= limit {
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
