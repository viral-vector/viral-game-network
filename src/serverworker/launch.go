package serverworker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"viral-game-network/src/auth"
	dbtype "viral-game-network/src/database/type"
	"viral-game-network/src/k8"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// ErrApplication marks a fault in the application's own settings.
var ErrApplication = errors.New("application settings")

// GameFault: trying again soon cannot help, and it is this game's doing. A cluster
// that is down or full is not.
func GameFault(err error) bool {
	return errors.Is(err, ErrApplication) || apierrors.IsInvalid(err) || apierrors.IsBadRequest(err) || apierrors.IsForbidden(err)
}

// Place is where players reach a server.
type Place struct {
	Address string
	Port    int32
}

// Launch makes the pod of a lobby's server on a node and port that are free. Callers
// take turns: what is free is read from the pods there are.
func Launch(ctx context.Context, lobby *dbtype.Lobby, label string) (Place, error) {
	app := lobby.Lobby_Application
	if app == nil || app.ID == nil {
		return Place{}, fmt.Errorf("%w: none", ErrApplication)
	}
	gamePort, err := strconv.ParseInt(app.Port, 10, 32)
	if err != nil {
		return Place{}, fmt.Errorf("%w: port: %v", ErrApplication, err)
	}
	resources, err := k8.ServerResources(app.Server_Cpu, app.Server_Memory)
	if err != nil {
		return Place{}, fmt.Errorf("%w: %v", ErrApplication, err)
	}
	token, err := auth.GenerateToken("server:"+label, lobby.ModelID(), auth.ServerAudience)
	if err != nil {
		return Place{}, err
	}
	node, port, err := k8.FindOpenNodePort()
	if err != nil {
		return Place{}, err
	}
	place := Place{Address: k8.GetNodeExternalIP(node), Port: port}
	image := app.Image
	if app.Version != "" {
		image += ":" + app.Version
	}
	if ctx.Err() != nil {
		return Place{}, ctx.Err()
	}
	_, err = k8.CreateServerPod(label, node, port, int32(gamePort), image, strings.Split(app.Command, " "), map[string]string{
		"GAME_PORT":         strconv.Itoa(int(gamePort)),
		"NODE_HOST":         place.Address,
		"NODE_PORT":         strconv.Itoa(int(port)),
		"VNET_HOST":         os.Getenv("VNET_HOST"),
		"VNET_PORT":         os.Getenv("VNET_PORT"),
		"VNET_KEY":          os.Getenv("VNET_KEY"),
		"VNET_SERVER_TOKEN": token,
		"LOBBY_MAX_PLAYERS": app.Lobby_Max_Players,
		"LOBBY_ID":          lobby.ModelID(),
		"LOBBY_NAME":        lobby.Name,
	}, resources)
	return place, err
}
