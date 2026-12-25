package job

import (
	"errors"
	"fmt"
	"testing"
	"time"
	dbtype "viral-game-network/src/database/type"
	"viral-game-network/src/gameserver"
	"viral-game-network/src/k8"

	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestServerOver(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	policy := gameserver.Policy{StartTimeout: 3 * time.Minute, HeartbeatTimeout: time.Minute, MaxAttempts: 5}
	for name, tc := range map[string]struct {
		phase    v1.PodPhase
		age      time.Duration
		status   string
		reported time.Duration
		want     string
	}{
		"starting":                 {v1.PodPending, 2 * time.Minute, "Pending", 0, ""},
		"starting too long":        {v1.PodPending, 4 * time.Minute, "Pending", 0, gameserver.ReasonStart},
		"age unknown":              {v1.PodPending, 0, "Pending", 0, ""},
		"runs, never reported":     {v1.PodRunning, time.Hour, "Running", time.Hour, ""},
		"reports":                  {v1.PodRunning, time.Hour, "Online", 50 * time.Second, ""},
		"reported and went silent": {v1.PodRunning, time.Hour, "Online", 70 * time.Second, gameserver.ReasonSilent},
		"crashed":                  {v1.PodFailed, time.Hour, "Online", 0, gameserver.ReasonCrash},
		"ended by itself":          {v1.PodSucceeded, time.Hour, "Online", 0, gameserver.ReasonEnded},
	} {
		pod := &v1.Pod{Status: v1.PodStatus{Phase: tc.phase}}
		if tc.age > 0 {
			pod.CreationTimestamp = metav1.NewTime(now.Add(-tc.age))
		}
		server := &dbtype.Server{Status: tc.status, Date_Updated: now.Add(-tc.reported).Format(time.RFC3339)}
		if got, notice := serverOver(pod, server, policy, now); got != tc.want || (got == "") != (notice == "") {
			t.Errorf("%s: %q (%q), want %q", name, got, notice, tc.want)
		}
	}
}

func TestLobbyFault(t *testing.T) {
	pods := schema.GroupResource{Resource: "pods"}
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"bad settings":    {fmt.Errorf("%w: port", errApplication), true},
		"refused pod":     {apierrors.NewForbidden(pods, "game", errors.New("quota")), true},
		"bad request":     {apierrors.NewBadRequest("image"), true},
		"cluster is down": {errors.New("connection refused"), false},
		"no port":         {k8.ErrNoOpenPort, false},
		"none":            {nil, false},
	} {
		if got := lobbyFault(tc.err); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
