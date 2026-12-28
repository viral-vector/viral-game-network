package database

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/url"
	"time"

	"github.com/surrealdb/surrealdb.go"
	"github.com/surrealdb/surrealdb.go/contrib/rews"
	"github.com/surrealdb/surrealdb.go/pkg/connection"
	"github.com/surrealdb/surrealdb.go/pkg/connection/gorillaws"
)

const (
	// lineCheck: how often a broken line to the store is looked for and made again.
	lineCheck = time.Second
	// lineWait: how long one try may take.
	lineWait = 10 * time.Second
	// pingWait: how long the store may take to answer Ping.
	pingWait = 2 * time.Second
)

// wire is the network under a line. gorillaws waits for ever on one that ends without a
// websocket goodbye, as a store that is killed ends it, and would never be found broken:
// any end of the wire is told as its own closing.
type wire struct{ net.Conn }

func (w wire) Read(p []byte) (int, error) {
	n, err := w.Conn.Read(p)
	if err != nil {
		err = net.ErrClosed
	}
	return n, err
}

// wired dials with `dial`, and gives the wire of it.
func wired(dial func(ctx context.Context, network, address string) (net.Conn, error)) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return wire{conn}, nil
	}
}

func init() {
	gorillaws.DefaultDialer.NetDialContext = wired(new(net.Dialer).DialContext)
	// Over TLS the end is told by TLS itself: the wire is what it gives.
	gorillaws.DefaultDialer.NetDialTLSContext = wired(new(tls.Dialer).DialContext)
}

// line is one connection to the store, signed in and set to its database. rews makes a
// new one when it breaks; left to itself it would sign in with the first one's token,
// which runs out, and then stay connected without rights.
type line struct {
	*gorillaws.Connection
	auth            surrealdb.Auth
	namespace, name string
}

func (l *line) Connect(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, lineWait)
	defer cancel()
	if err := l.Connection.Connect(ctx); err != nil {
		return err
	}
	_, err := l.Connection.SignIn(ctx, l.auth)
	if err == nil {
		err = l.Connection.Use(ctx, l.namespace, l.name)
	}
	if err != nil {
		l.Connection.Close(ctx)
	}
	return err
}

// open connects to the store and keeps connected until the result is closed. The first
// try is its caller's to repeat.
func open(ctx context.Context, endpoint, namespace, name, username, password string) (*surrealdb.DB, error) {
	address, err := url.ParseRequestURI(endpoint)
	if err != nil {
		return nil, err
	}
	if address.Scheme != "ws" && address.Scheme != "wss" {
		return nil, fmt.Errorf("the store's endpoint must be ws:// or wss://")
	}
	config := connection.NewConfig(address)
	if err := config.Validate(); err != nil {
		return nil, fmt.Errorf("invalid store endpoint: %w", err)
	}
	kept := rews.New(func(context.Context) (*line, error) {
		return &line{
			Connection: gorillaws.New(config),
			auth:       surrealdb.Auth{Username: username, Password: password},
			namespace:  namespace, name: name,
		}, nil
	}, lineCheck, config.Unmarshaler, config.Logger)
	return surrealdb.FromConnection(ctx, kept)
}

// Ping asks the store something it can always answer.
func Ping() error {
	if DBS == nil {
		return fmt.Errorf("database is not connected")
	}
	ctx, cancel := context.WithTimeout(context.Background(), pingWait)
	defer cancel()
	_, err := surrealdb.Query[int](ctx, DBS, "RETURN 1;", nil)
	return err
}
