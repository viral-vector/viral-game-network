package repository

import (
	"errors"
	"fmt"
	"time"
	"viral-game-network/src/database"
	dbtype "viral-game-network/src/database/type"
)

func AllUser(count int, pager int, search string) ([]dbtype.User, int, error) {
	// Get All Users.
	lQuery := `
	SELECT * 
	FROM type::table(User) 
	`
	params := map[string]interface{}{}
	filter := ""

	// Search
	if search != "" {
		filter = " WHERE array::any([name, guid], |$value| string::similarity::fuzzy(<string>($value ?? ''), $search) > 0)"
		lQuery += filter
		params["search"] = fmt.Sprintf("%s", search)
	}

	// Ordering
	lQuery = fmt.Sprintf("%s ORDER BY date_created DESC, id ASC", lQuery)

	// Limit and Pagination
	if count > -1 {
		lQuery = fmt.Sprintf("%s LIMIT $ct START $pg", lQuery)
		params["ct"] = count
		params["pg"] = (pager - 1) * count
	}

	// Get User.
	users, err := database.Query[dbtype.User](fmt.Sprintf("%s;", lQuery), params)
	if err != nil {
		return nil, 0, err
	}

	// Count all User.
	total, err := database.Query[dbtype.Total](
		fmt.Sprintf("SELECT count() AS total FROM type::table(User)%s GROUP ALL;", filter),
		params,
	)
	if err != nil || len(total) == 0 {
		return users, 0, err
	}

	return users, total[0].Total, nil
}

// ErrNoUser: the store answered, and has no such user.
var ErrNoUser = errors.New("User not found")

func GetUser(id string) (*dbtype.User, error) {
	// Get user by name or guid.
	users, err := database.Query[dbtype.User](
		`SELECT * FROM type::record($id);`,
		map[string]interface{}{
			"id": id,
		},
	)
	if err != nil {
		return nil, err
	}

	if len(users) == 0 {
		return nil, ErrNoUser
	}

	return &users[0], nil
}

func SelUser(info *dbtype.User) (*dbtype.User, error) {
	// Get user by name or guid.
	users, err := database.Query[dbtype.User](
		`
		SELECT * 
		FROM type::table(User) 
		WHERE 
			(name = $name OR guid = $guid) 
		LIMIT 1;`,
		map[string]interface{}{
			"name": info.Name,
			"guid": info.Guid,
		},
	)
	if err != nil {
		return nil, err
	}

	if len(users) == 0 {
		return nil, fmt.Errorf("User not found")
	}

	return &users[0], nil
}

func SetUser(id string, user *dbtype.User) (*dbtype.User, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	user.Date_Updated = now
	return database.Update[dbtype.User](*user.ID, user)
}

func PutUser(user *dbtype.User) (*dbtype.User, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	user.Date_Created = now
	user.Guid = database.GetUUID()
	return database.Create[dbtype.User](user)
}

// DeleteIdleGuests deletes players who have not signed in for idleFor and are in no
// lobby: every visit makes a new one. At most a thousand at a time; it returns how many.
func DeleteIdleGuests(idleFor time.Duration) (int, error) {
	gone, err := database.Query[dbtype.User](`
		LET $idle = SELECT VALUE id FROM User
			WHERE (date_last_login ?? date_created) < $before AND array::len(<-Lobby_Users) = 0 LIMIT 1000;
		DELETE $idle RETURN BEFORE;`,
		map[string]interface{}{"before": time.Now().Add(-idleFor).UTC().Format(time.RFC3339)})
	count := 0
	for _, user := range gone {
		// The LET statement answers too, with nothing.
		if user.ID != nil {
			count++
		}
	}
	return count, err
}

func DelUser(id string, user *dbtype.User) error {
	return database.Delete(*user.ID)
}
