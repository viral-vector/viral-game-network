package handler

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"os"
	"strconv"
	"strings"
	"time"
	dbtype "viral-game-network/src/database/type"

	"github.com/gofiber/fiber/v3"
)

// ICE servers for a lobby member's peer connections. TURN credentials follow
// coturn's REST API scheme (use-auth-secret): the username is
// "<unix expiry>:<user id>" and the credential is base64(HMAC-SHA1(secret,
// username)), so coturn checks them with the shared secret and no database.
//
// VNET_STUN_URLS and VNET_TURN_URLS are comma-separated; VNET_TURN_SECRET is
// the coturn static-auth-secret; VNET_TURN_TTL is the credential lifetime in
// seconds (default 3600). Without a secret only STUN servers are returned.

type iceServer struct {
	URLs       []string `json:"urls"`
	Username   string   `json:"username,omitempty"`
	Credential string   `json:"credential,omitempty"`
}

const defaultTurnTTL = time.Hour

func turnCredential(secret, userID string, expires time.Time) (username, credential string) {
	username = strconv.FormatInt(expires.Unix(), 10) + ":" + userID
	mac := hmac.New(sha1.New, []byte(secret))
	mac.Write([]byte(username))
	return username, base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func splitURLs(value string) []string {
	var urls []string
	for _, url := range strings.Split(value, ",") {
		if url = strings.TrimSpace(url); url != "" {
			urls = append(urls, url)
		}
	}
	return urls
}

func turnTTL() time.Duration {
	seconds, err := strconv.Atoi(os.Getenv("VNET_TURN_TTL"))
	if err != nil || seconds <= 0 {
		return defaultTurnTTL
	}
	return time.Duration(seconds) * time.Second
}

func iceServers(userID string, now time.Time) []iceServer {
	servers := []iceServer{}
	if stun := splitURLs(os.Getenv("VNET_STUN_URLS")); len(stun) > 0 {
		servers = append(servers, iceServer{URLs: stun})
	}
	turn, secret := splitURLs(os.Getenv("VNET_TURN_URLS")), os.Getenv("VNET_TURN_SECRET")
	if len(turn) > 0 && secret != "" {
		username, credential := turnCredential(secret, userID, now.Add(turnTTL()))
		servers = append(servers, iceServer{URLs: turn, Username: username, Credential: credential})
	}
	return servers
}

// Handle_LobbyIce returns the member's ICE servers (lobby members only: Lobby_Read).
func Handle_LobbyIce(c fiber.Ctx) error {
	user, ok := c.Locals("user").(*dbtype.User)
	if !ok || user == nil {
		return fiber.ErrForbidden
	}
	return c.JSON(fiber.Map{
		"status": "success",
		"data": fiber.Map{
			"iceServers": iceServers(user.ModelID(), time.Now()),
			"ttl":        int(turnTTL().Seconds()),
		},
	})
}
