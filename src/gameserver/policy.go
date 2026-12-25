// Package gameserver decides what becomes of a lobby's dedicated server
// (docs/DEDICATED_SERVERS_PLAN.md). It knows no database, cluster or clock: the
// worker reads the facts, asks Decide for one step, does it, and asks again.
package gameserver

import (
	"math"
	"os"
	"strconv"
	"time"
)

// Policy is how long a server may take and how often a lobby may try again: a
// deployment's own, from the environment.
type Policy struct {
	// StartTimeout: a pod still pending after this is given up.
	StartTimeout time.Duration
	// HeartbeatTimeout: a server that has reported and then says nothing for this
	// long is given up. One that never reports is judged by its pod alone.
	HeartbeatTimeout time.Duration
	// MaxAttempts: failures in a row before the lobby gets no more servers.
	MaxAttempts int
}

const (
	// firstRetryDelay doubles with each failure.
	firstRetryDelay = 2 * time.Second
	maxRetryDelay   = 5 * time.Minute
	// StableAfter: a server that lived this long worked, so its end starts the
	// count of failures anew.
	StableAfter = 5 * time.Minute
)

// Why a lobby's last server ended, as its members may read it.
const (
	ReasonStart    = "start-timeout"
	ReasonCrash    = "crashed"
	ReasonEnded    = "ended"
	ReasonSilent   = "stopped-responding"
	ReasonLost     = "lost"
	ReasonRejected = "rejected"
)

func envNumber(name string, fallback, least int) int {
	if value, err := strconv.Atoi(os.Getenv(name)); err == nil && value >= least {
		return value
	}
	return fallback
}

// CurrentPolicy reads the deployment's limits (.env.example lists them).
func CurrentPolicy() Policy {
	return Policy{
		StartTimeout:     time.Duration(envNumber("VNET_SERVER_START_TIMEOUT", 180, 10)) * time.Second,
		HeartbeatTimeout: time.Duration(envNumber("VNET_SERVER_HEARTBEAT_TIMEOUT", 60, 10)) * time.Second,
		MaxAttempts:      envNumber("VNET_SERVER_MAX_ATTEMPTS", 5, 1),
	}
}

// RetryDelay is the wait after the `attempts`th failure in a row.
func RetryDelay(attempts int) time.Duration {
	delay := float64(firstRetryDelay) * math.Pow(2, float64(max(attempts, 1)-1))
	return time.Duration(min(delay, float64(maxRetryDelay)))
}
