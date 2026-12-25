package migrations

import (
	dbtype "viral-game-network/src/database/type"
)

func init() {
	// Where a lobby's server stands (src/gameserver, docs/DEDICATED_SERVERS_PLAN.md).
	Migrations_Add(dbtype.Migration{
		Name: "22222025-4-1",
		SQL: `
		DEFINE FIELD state ON TABLE Server TYPE option<string>;
		DEFINE FIELD started ON TABLE Server TYPE option<string>;
		DEFINE FIELD last_heartbeat ON TABLE Server TYPE option<string>;
		DEFINE FIELD attempts ON TABLE Server TYPE option<int>;
		DEFINE FIELD next_try ON TABLE Server TYPE option<string>;
		DEFINE FIELD reason ON TABLE Server TYPE option<string>;
		`,
	})
}
