package serverworker

import (
	"errors"
	"fmt"
	"testing"
	"viral-game-network/src/k8"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestGameFault(t *testing.T) {
	pods := schema.GroupResource{Resource: "pods"}
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"bad settings":    {fmt.Errorf("%w: port", ErrApplication), true},
		"refused pod":     {apierrors.NewForbidden(pods, "game", errors.New("quota")), true},
		"bad request":     {apierrors.NewBadRequest("image"), true},
		"cluster is down": {errors.New("connection refused"), false},
		"no port":         {k8.ErrNoOpenPort, false},
		"none":            {nil, false},
	} {
		if got := GameFault(tc.err); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
