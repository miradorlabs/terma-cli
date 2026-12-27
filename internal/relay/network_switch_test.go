package relay

import (
	"bytes"
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/relay/claim"
)

type switchableNetwork struct {
	dial  func(ctx context.Context, network, addr string) (net.Conn, error)
	mu    sync.Mutex
	conns []*switchableConn
}

type switchableConn struct {
	net.Conn
	dead atomic.Bool
}

func (c *switchableConn) Write(p []byte) (int, error) {
	if c.dead.Load() {
		return len(p), nil
	}
	return c.Conn.Write(p)
}

func (n *switchableNetwork) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	raw, err := n.dial(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	c := &switchableConn{Conn: raw.(*tls.Conn).NetConn()}
	n.mu.Lock()
	n.conns = append(n.conns, c)
	n.mu.Unlock()
	return c, nil
}

func (n *switchableNetwork) switchAway() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, c := range n.conns {
		c.dead.Store(true)
	}
	return len(n.conns)
}

func TestDeliveryResumesAfterTheMachineChangesNetwork(t *testing.T) {
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	synctest.Test(t, func(t *testing.T) {
		var delivered atomic.Int32
		srv := httptest.NewTestServer(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			time.Sleep(time.Second)
			delivered.Add(1)
		}))
		srv.EnableHTTP2 = true
		srv.TLS = &tls.Config{NextProtos: []string{"h2", "http/1.1"}}
		inMemory := srv.Client().Transport.(*http.Transport)
		network := &switchableNetwork{dial: inMemory.DialTLSContext}
		tr := original.(*http.Transport).Clone()
		tr.DialContext, tr.TLSClientConfig = network.DialContext, inMemory.TLSClientConfig.Clone()
		http.DefaultTransport = tr

		r := newRelay(Options{Dir: t.TempDir(), Token: token, Hold: time.Minute, Lookup: newFixture().lookup,
			Resolve: func(claim.Claim) (Policy, error) {
				return Policy{Endpoint: "https://otel.test", Key: "k", IncludePrompts: true, IncludeToolContent: true}, nil
			}})
		runRelay(t, r)
		export := func(session string) {
			body, err := proto.Marshal(logsOf(session, 1))
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/v1/logs", bytes.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			r.Handler().ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("the relay answered %d", w.Code)
			}
		}
		export("A")
		export("B")
		time.Sleep(5 * time.Second)
		if n := delivered.Load(); n != 2 {
			t.Fatalf("delivered %d exports before the switch, want 2", n)
		}
		if n := network.switchAway(); n != 2 {
			t.Fatalf("%d connections were open at the switch, want one for each project", n)
		}
		export("A")
		time.Sleep(25 * time.Second)
		if n := delivered.Load(); n != 3 {
			t.Fatalf("delivered %d exports 25s after the switch, want 3", n)
		}
	})
}
