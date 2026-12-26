package serverworker

import (
	"viral-game-network/src/database/repository"
	dbtype "viral-game-network/src/database/type"

	v1 "k8s.io/api/core/v1"
)

// RecordClusterEvent stores what the cluster said for the admin panel. The same event
// again changes nothing.
func RecordClusterEvent(event *v1.Event) error {
	severity := "info"
	if event.Type == v1.EventTypeWarning {
		severity = "warning"
	}
	_, err := repository.PopSystemevent(&dbtype.SystemEvent{
		Ref_ID: string(event.UID), Ref_Source: "cluster",
		Ref_Target: event.InvolvedObject.Name, Severity: severity, Message: event.Message,
	})
	return err
}
