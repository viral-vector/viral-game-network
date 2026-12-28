package database

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http/httptest"
	"testing"

	"github.com/surrealdb/surrealdb.go/pkg/connection/gorillaws"
)

// However a line to the store ends, it reads as closed. gorillaws waits for ever on one
// that ends any other way, and it would not be made again.
func TestTheEndOfALineReadsAsClosed(t *testing.T) {
	if gorillaws.DefaultDialer.NetDialContext == nil || gorillaws.DefaultDialer.NetDialTLSContext == nil {
		t.Fatal("the store is not dialled over a wire")
	}
	certified := httptest.NewTLSServer(nil)
	defer certified.Close()
	roots := x509.NewCertPool()
	roots.AddCert(certified.Certificate())
	secure := &tls.Dialer{Config: &tls.Config{RootCAs: roots, ServerName: "example.com"}}
	for name, dial := range map[string]func(context.Context, string, string) (net.Conn, error){
		"ws": new(net.Dialer).DialContext, "wss": secure.DialContext,
	} {
		t.Run(name, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			if name == "wss" {
				listener = tls.NewListener(listener, &tls.Config{Certificates: certified.TLS.Certificates})
			}
			defer listener.Close()
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				// Over TLS a write makes the handshake, and closing says goodbye.
				conn.Write([]byte("x"))
				conn.Close()
			}()
			line, err := wired(dial)(t.Context(), "tcp", listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer line.Close()
			got := make([]byte, 8)
			if n, err := line.Read(got); n != 1 || err != nil {
				t.Fatalf("read %d: %v", n, err)
			}
			if _, err := line.Read(got); !errors.Is(err, net.ErrClosed) {
				t.Fatalf("the end reads as %v", err)
			}
		})
	}
}
