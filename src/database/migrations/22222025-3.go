package migrations

import (
	dbtype "viral-game-network/src/database/type"
)

func init() {
	// Which games get dedicated servers and what one may use, and a lobby's tries
	// at getting its own (src/job/server_policy.go).
	Migrations_Add(dbtype.Migration{
		Name: "22222025-3-1",
		SQL: `
		DEFINE FIELD server_mode ON TABLE Application TYPE option<string>;
		DEFINE FIELD server_cpu ON TABLE Application TYPE option<string>;
		DEFINE FIELD server_memory ON TABLE Application TYPE option<string>;
		DEFINE FIELD server_attempts ON TABLE Lobby TYPE option<int>;
		DEFINE FIELD server_next_try ON TABLE Lobby TYPE option<string>;
		DEFINE FIELD server_error ON TABLE Lobby TYPE option<string>;
		`,
	})
}
