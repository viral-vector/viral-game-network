//go:build integration

package database

import (
	"io"
	"net"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"
)

// cable is a line to the store that can be cut.
type cable struct {
	listener net.Listener
	store    string
	lock     sync.Mutex
	open     []net.Conn
	cut      bool
}

func (c *cable) run() {
	for {
		in, err := c.listener.Accept()
		if err != nil {
			return
		}
		c.lock.Lock()
		out, err := net.Dial("tcp", c.store)
		if err != nil || c.cut {
			in.Close()
			c.lock.Unlock()
			continue
		}
		c.open = append(c.open, in, out)
		c.lock.Unlock()
		go io.Copy(in, out)
		go io.Copy(out, in)
	}
}

func (c *cable) set(cut bool) {
	c.lock.Lock()
	defer c.lock.Unlock()
	c.cut = cut
	if cut {
		for _, end := range c.open {
			end.Close()
		}
		c.open = nil
	}
}

// The store restarts, or the line to it breaks: the service comes back by itself, signed
// in and on its own database.
func TestABrokenLineIsMadeAgain(t *testing.T) {
	endpoint, err := url.Parse(os.Getenv("VGN_TEST_STORE_ENDPOINT"))
	if err != nil || endpoint.Host == "" {
		t.Fatal("integration tests require VGN_TEST_STORE_ENDPOINT")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	line := &cable{listener: listener, store: endpoint.Host}
	go line.run()
	endpoint.Host = listener.Addr().String()
	if err := Connect(endpoint.String(), "vgn_test_"+GetUUID(), "vgn", "test", "test"); err != nil {
		t.Fatal(err)
	}
	defer Close()
	if _, err := Query[any]("CREATE Line:one SET kept=true;", nil); err != nil {
		t.Fatal(err)
	}
	for round := range 2 {
		line.set(true)
		time.Sleep(3 * lineCheck)
		before := time.Now()
		if _, err := Query[int]("RETURN 1;", nil); err == nil {
			t.Fatal("a query passes over a cut line")
		}
		if took := time.Since(before); took > 5*time.Second {
			t.Fatalf("a query on a cut line fails only after %v", took)
		}
		line.set(false)
		for end := time.Now().Add(20 * time.Second); Ping() != nil; time.Sleep(100 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("round %d: the line stays broken: %v", round, Ping())
			}
		}
		rows, err := Query[struct{ Kept bool }]("SELECT kept FROM Line:one;", nil)
		if err != nil || len(rows) != 1 || !rows[0].Kept {
			t.Fatalf("round %d: not on its database, or signed out: %+v %v", round, rows, err)
		}
	}
}
