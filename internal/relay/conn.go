package relay

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"sync"
)

type connKey struct{}

type connInfo struct {
	client netip.AddrPort
	server netip.AddrPort
	mu     sync.Mutex
	pid    int
	tries  int
}

const maxSenderTries = 5

func (r *Relay) ConnContext(ctx context.Context, c net.Conn) context.Context {
	info := &connInfo{}
	if addr, ok := c.RemoteAddr().(*net.TCPAddr); ok {
		info.client = addr.AddrPort()
	}
	if addr, ok := c.LocalAddr().(*net.TCPAddr); ok {
		info.server = addr.AddrPort()
	}
	return context.WithValue(ctx, connKey{}, info)
}

func (r *Relay) senderPID(req *http.Request) int {
	info, ok := req.Context().Value(connKey{}).(*connInfo)
	if !ok || r.opts.PeerPID == nil || !info.client.IsValid() || !info.server.IsValid() {
		return 0
	}
	info.mu.Lock()
	defer info.mu.Unlock()
	if info.pid != 0 || info.tries >= maxSenderTries {
		return info.pid
	}
	info.tries++
	if pid, ok := r.opts.PeerPID(info.client, info.server); ok {
		info.pid = pid
	} else {
		r.stats.add("sender_unresolved", 1)
	}
	return info.pid
}
