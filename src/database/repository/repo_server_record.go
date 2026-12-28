package repository

import (
	"fmt"
	"strings"
	"time"

	"viral-game-network/src/database"
	dbtype "viral-game-network/src/database/type"
	"viral-game-network/src/gameserver"
)

const stampLayout = "2006-01-02T15:04:05.000000000Z"

// stamp writes a time so that it sorts as text; "" for none.
func stamp(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.UTC().Format(stampLayout)
}

func readStamp(value string) time.Time {
	at, err := time.Parse(stampLayout, value)
	if err != nil {
		return time.Time{}
	}
	return at
}

// ServerRecord is what the worker decides by; nil for a server the jobs made, which
// has no state.
func ServerRecord(server *dbtype.Server) *gameserver.Record {
	if server == nil || server.State == "" {
		return nil
	}
	return &gameserver.Record{
		State: gameserver.State(server.State), Started: readStamp(server.Started),
		Heartbeat: readStamp(server.Last_Heartbeat), Attempts: server.Attempts,
		NextTry: readStamp(server.Next_Try), Reason: server.Reason,
	}
}

// serverRuns: a lobby's server has a pod. The worker keeps a record of one that waits
// for its turn, or that is over.
func serverRuns(server *dbtype.Server) bool {
	if server == nil {
		return false
	}
	switch gameserver.State(server.State) {
	case gameserver.Requested, gameserver.Failed, gameserver.Ended:
		return false
	}
	return true
}

// AdoptServer gives a server the jobs made the worker's record. The jobs kept its last
// report in date_updated; one that comes in meanwhile is newer and stays.
func AdoptServer(lobby *dbtype.Lobby, server *dbtype.Server, record gameserver.Record) error {
	if _, err := database.Query[any](`UPDATE type::record($id) SET last_heartbeat=$heartbeat WHERE date_updated=$read;`,
		map[string]interface{}{"id": server.ModelID(), "heartbeat": stamp(record.Heartbeat), "read": server.Date_Updated}); err != nil {
		return err
	}
	return WriteServerRecord(lobby, record)
}

// serverStatus is what clients read (Server.status), in the words they know.
func serverStatus(record gameserver.Record) string {
	switch record.State {
	case gameserver.Ready:
		if record.Heartbeat.IsZero() || record.Heartbeat.Before(record.Started) {
			return "Running"
		}
		return "Online"
	case gameserver.Failed:
		return "Failed"
	case gameserver.Ended:
		return "Succeeded"
	}
	return "Pending"
}

// WriteServerRecord stores where a lobby's server stands, and makes the record when
// there is none: one a lobby, since its guid is the lobby's key. The heartbeat is
// the server's own and left alone. Call with the lobby's lifecycle lock held.
func WriteServerRecord(lobby *dbtype.Lobby, record gameserver.Record) error {
	if lobby == nil || lobby.ID == nil {
		return fmt.Errorf("missing lobby")
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := database.Query[any](`
		BEGIN TRANSACTION;
		LET $server = array::first(SELECT VALUE id FROM Server WHERE guid=$guid);
		IF $server = NONE {
			LET $made = array::first(CREATE Server CONTENT {
				name: $name, guid: $guid, status: $status, date_created: $now, date_updated: $now,
				address: '', port: 0, state: $state, started: $started, attempts: $attempts,
				next_try: $next, reason: $reason
			} RETURN VALUE id);
			RELATE (type::record($lobby))->Lobby_Server->$made;
		} ELSE {
			UPDATE $server SET status=$status, state=$state, started=$started,
				attempts=$attempts, next_try=$next, reason=$reason;
			IF array::len(SELECT * FROM Lobby_Server WHERE in=type::record($lobby) AND out=$server) = 0 {
				RELATE (type::record($lobby))->Lobby_Server->$server;
			};
		};
		COMMIT TRANSACTION;`,
		map[string]interface{}{
			"lobby": lobby.ModelID(), "guid": strings.TrimPrefix(lobby.ModelID(), "Lobby:"), "name": lobby.Name, "now": now,
			"status": serverStatus(record), "state": string(record.State), "started": stamp(record.Started),
			"attempts": record.Attempts, "next": stamp(record.NextTry), "reason": record.Reason,
		})
	return err
}

// ServerWork lists the lobbies the server worker has to look at: of games with
// dedicated servers, those a server record names, open or closed, and any that has
// expired.
func ServerWork(now time.Time) ([]string, error) {
	rows, err := database.Query[struct {
		Label   string `json:"label"`
		Updated string `json:"date_updated"`
		Created string `json:"date_created"`
		Mode    string `json:"mode"`
		Persist string `json:"persist"`
	}](`
		SELECT <string>record::id(id) AS label, date_updated, date_created,
			array::first(->Lobby_Application.out.server_mode) AS mode,
			array::first(->Lobby_Application.out.lobby_max_persist) AS persist FROM Lobby;
		SELECT guid AS label FROM Server;`, nil)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(rows))
	seen := map[string]bool{}
	for _, row := range rows {
		if row.Created != "" && row.Mode != dbtype.ServerModeDedicated {
			lobby := dbtype.Lobby{Date_Updated: row.Updated, Date_Created: row.Created, Lobby_Application: &dbtype.Application{Lobby_Max_Persist: row.Persist}}
			if expires := lobby.Expires(); expires.IsZero() || now.Before(expires) {
				continue
			}
		}
		if row.Label != "" && !seen[row.Label] {
			seen[row.Label] = true
			ids = append(ids, "Lobby:"+row.Label)
		}
	}
	return ids, nil
}

// SetServerAddress stores where players reach a lobby's server.
func SetServerAddress(id, address string, port int32) error {
	_, err := database.Query[any](`UPDATE type::record($id) SET address=$address, port=$port WHERE address != $address OR port != $port;`,
		map[string]interface{}{"id": id, "address": address, "port": port})
	return err
}
