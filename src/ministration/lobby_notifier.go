package ministration

import (
	"encoding/json"
	"github.com/google/uuid"
	"github.com/surrealdb/surrealdb.go/pkg/models"
	"strconv"
	"time"
	"viral-game-network/src/cache"
	dbtype "viral-game-network/src/database/type"
)

// LobbyClosed is the last thing a lobby's members are told.
const LobbyClosed = "Server:Lobby Closed"

// LobbyMessage is a message as a lobby's sockets send it; user_id "" is the service.
func LobbyMessage(msg string, user_id string) ([]byte, error) {
	return json.Marshal(dbtype.LobbyMessage{
		ID:           &models.RecordID{Table: "Lobby_Message", ID: uuid.NewString()},
		User_ID:      user_id,
		Date_Created: strconv.FormatInt(time.Now().Unix(), 10),
		Body:         msg,
	})
}

func Service_Lobby_Notify(lobby_id string, msg string, user_id string) error {
	channel := "lobby:" + lobby_id + ":channel"

	fin, err := LobbyMessage(msg, user_id)
	if err != nil {
		return err
	}
	return cache.PublishHistory(channel, string(fin), 60*time.Minute)
}
