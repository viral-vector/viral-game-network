package dbtype

import (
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

func (n Lobby) ModelID() string {
	if n.ID == nil {
		return ""
	}
	return n.ID.String()
}

func (n Lobby) TableName() string {
	return "Lobby"
}