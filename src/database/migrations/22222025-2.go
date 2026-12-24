package migrations

import (
	dbtype "viral-game-network/src/database/type"
)

func init() {
	// When a lobby's invitation code was set: of two lobbies with one code, the
	// first that set it is the one the code opens (JoinLobbyByCode).
	Migrations_Add(dbtype.Migration{
		Name: "22222025-2-1",
		SQL:  `DEFINE FIELD date_code ON TABLE Lobby TYPE option<string>;`,
	})
}
