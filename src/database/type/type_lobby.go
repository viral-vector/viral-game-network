package dbtype

import (
	"strconv"
	"time"

	"github.com/surrealdb/surrealdb.go/pkg/models"
)

type Lobby struct {
	ID    *models.RecordID `json:"id,omitempty" form:"id,label:ID,type:text,readonly:true"`
	Name  string `json:"name" form:"name,label:Name,type:text,required:true"`
	Guid  string `json:"guid,omitempty"`
	Date_Created string `json:"date_created"`
	Date_Updated string `json:"date_updated"`
	Private bool `json:"private" form:"private,label:Private,type:bool,required:false"`
	Code string `json:"code" form:"code,label:Code,type:text,required:false"`
	// Tries at getting a game server that failed, when the next may be, and why the last did.
	Server_Attempts int    `json:"server_attempts,omitempty"`
	Server_Next_Try string `json:"server_next_try,omitempty"`
	Server_Error    string `json:"server_error,omitempty"`
	Lobby_Application *Application `json:"lobby_application,omitempty" form:"lobby_application,label:Application,type:choice,required:true"`
	Lobby_Host *User `json:"lobby_host,omitempty"`
	Lobby_Users []*User `json:"lobby_users,omitempty"`
	Lobby_Server *Server `json:"lobby_server,omitempty"` 
}

// Expires is when the lobby is closed if nobody uses it before; zero: never, for its
// game's setting or its own dates cannot be read.
func (n Lobby) Expires() time.Time {
	if n.Lobby_Application == nil {
		return time.Time{}
	}
	minutes, err := strconv.ParseFloat(n.Lobby_Application.Lobby_Max_Persist, 64)
	if err != nil || !(minutes >= 0 && minutes <= maxPersistMinutes) {
		return time.Time{}
	}
	used := n.Date_Updated
	if used == "" {
		used = n.Date_Created
	}
	since, err := time.Parse(time.RFC3339, used)
	if err != nil {
		return time.Time{}
	}
	return since.Add(time.Duration(minutes * float64(time.Minute)))
}

// maxPersistMinutes: a hundred years; more does not fit a time.Duration for long.
const maxPersistMinutes = 100 * 365 * 24 * 60

func (n Lobby) ModelID() string {
	if n.ID == nil {
		return ""
	}
	return n.ID.String()
}

func (n Lobby) TableName() string {
	return "Lobby"
}