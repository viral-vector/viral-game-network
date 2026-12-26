package job

import (
	"context"
	"errors"
	"fmt"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"log"
	"strings"
	"time"

	"viral-game-network/src/cache"
	"viral-game-network/src/database/repository"
	dbtype "viral-game-network/src/database/type"
	"viral-game-network/src/gameserver"
	"viral-game-network/src/k8"
	"viral-game-network/src/serverworker"
)

/**
 * Creates Servers/Pods for lobbys of games with dedicated servers
 *
 * One pass at a time in the whole deployment, one lobby after another: each needs
 * the free ports as the last one left them. The lobby's own lock is held only
 * while its server is made, so players can join the ones still waiting.
 */
func Job_Lobby_Server_Provisioner() {
	held, err := cache.WithLock(context.Background(), portAllocationLock, 60*time.Second, func(ctx context.Context) error {
		lobbies, _, err := repository.AllLobbyNotRunning(-1, 1, gameserver.CurrentPolicy().MaxAttempts)
		if err != nil {
			return err
		}
		for i := range lobbies {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			err := provisionWaitingLobby(ctx, lobbies[i].ModelID())
			if errors.Is(err, k8.ErrNoOpenPort) {
				// Nor is there one for the lobbies after it.
				return err
			}
			if err != nil {
				log.Printf("[Job_Lobby_Server_Provisioner]ERROR: lobby %s: %v", lobbies[i].ModelID(), err)
			}
		}
		return nil
	})
	if err != nil {
		log.Printf("[Job_Lobby_Server_Provisioner]: %v", err)
	} else if !held {
		log.Printf("[Job_Lobby_Server_Provisioner]: another pass is running")
	}
}

// provisionWaitingLobby makes one lobby's server, unless its state has changed or
// another job works on it. The port allocation lock is held.
func provisionWaitingLobby(parent context.Context, id string) error {
	label := strings.TrimPrefix(id, "Lobby:")
	if label == id || label == "" {
		return fmt.Errorf("invalid lobby ID %q", id)
	}
	_, err := cache.WithLock(parent, "lobby-lifecycle-lock-"+label, 60*time.Second, func(ctx context.Context) error {
		lobby, err := repository.GetLobby(id)
		if err != nil || lobby == nil {
			return err
		}
		pod, err := k8.GetServerPod(label)
		if err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("reading pod: %w", err)
		}
		if pod != nil && lobby.Lobby_Server != nil {
			return nil // It is starting: the stewardship's.
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Its pod is gone, and nobody ended it here.
		if pod == nil && lobby.Lobby_Server != nil {
			if err := repository.DelServer(lobby.Lobby_Server.ModelID(), lobby.Lobby_Server); err != nil {
				return fmt.Errorf("deleting the record of a lost server: %w", err)
			}
			noteFailure(ctx, lobby, gameserver.ReasonLost, serverAge(lobby.Lobby_Server, time.Now()) >= gameserver.StableAfter)
			return nil
		}
		err = provisionLobbyServer(ctx, lobby, label)
		if serverworker.GameFault(err) {
			noteFailure(ctx, lobby, gameserver.ReasonRejected, false)
		}
		return err
	})
	return err
}

// portAllocationLock: ports are picked from what the pods hold, so one at a time.
const portAllocationLock = "server-port-allocation-lock"

func RUN_Lobby_Server_Provisioner(lobby *dbtype.Lobby, label string) error {
	return provisionWithLock(context.Background(), lobby, label)
}

func provisionWithLock(parent context.Context, lobby *dbtype.Lobby, label string) error {
	held, err := cache.WithLock(parent, portAllocationLock, 60*time.Second, func(ctx context.Context) error { return provisionLobbyServer(ctx, lobby, label) })
	if err != nil {
		return err
	}
	if !held {
		return errors.New("server port allocation busy; retry provisioning")
	}
	return nil
}

func provisionLobbyServer(ctx context.Context, lobby *dbtype.Lobby, label string) error {
	if lobby == nil || lobby.ID == nil || (lobby.Lobby_Application == nil || lobby.Lobby_Application.ID == nil) {
		return errors.New("missing lobby or application")
	}
	log.Printf("[RUN_Lobby_Server_Provisioner]: Serving lobby %s", label)

	// Check if a server pod already exists.
	lobpod, err := k8.GetServerPod(label)
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	if lobpod != nil {
		log.Printf("[Job_Lobby_Server_Provisioner]: pod already exists for lobby %s: phase %s", label, lobpod.Status.Phase)
		return nil
	}

	place, err := serverworker.Launch(ctx, lobby, label)
	if err != nil {
		return err
	}

	if ctx.Err() != nil {
		return ctx.Err()
	}
	// Create a server DB entry.
	server, err := repository.PutServer(&dbtype.Server{
		Name:    lobby.Name,
		Guid:    label,
		Status:  "Pending",
		Address: place.Address,
		Port:    place.Port,
	}, lobby)
	if err != nil {
		k8.DeleteServerPod(label)

		log.Printf("[Job_Lobby_Server_Provisioner]ERROR: creating server DB entry for lobby %s: %v", label, err)
		return err
	}

	if ctx.Err() != nil {
		return ctx.Err()
	}
	// Link the lobby with the server.
	if err := repository.LinkLobbyServer(lobby, server); err != nil {
		k8.DeleteServerPod(label)
		repository.DelServer(server.ID.String(), server)

		log.Printf("[Job_Lobby_Server_Provisioner]ERROR: linking lobby and server for lobby %s: %v", label, err)
		return err
	}

	// Update Pod Labels.
	if err := k8.AddServerPodLabel(label, map[string]string{
		"lobby":  strings.Split(lobby.ID.String(), ":")[1],
		"server": strings.Split(server.ID.String(), ":")[1],
	}); err != nil {
		log.Printf("[Job_Lobby_Server_Provisioner]ERROR: updating pod labels for lobby %s: %v", label, err)
	}
	return nil
}
