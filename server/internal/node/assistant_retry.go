package node

import (
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Only a fixed category crosses the wire. Never forward a provider's message, URL or request body.
func retryCategory(reason string) string {
	s := strings.ToLower(strings.Trim(reason, "\" "))
	switch s {
	case "network", "network_error", "connection_error", "econnreset", "broken pipe", "eof":
		return "network"
	case "rate_limit", "rate_limit_error":
		return "rate_limit"
	case "overloaded", "overloaded_error":
		return "overloaded"
	}
	if strings.HasPrefix(s, "429 ") {
		return "rate_limit"
	}
	return ""
}

// Serialize watch replay with progress/EOF. A recovery belongs to the process that reported it.
type assistantRetry struct {
	sync.Mutex
	live *proto.SessionLive
}

func (n *Node) setRetry(p *assistantProc, l *proto.SessionLive) {
	r := &p.retry
	r.Lock()
	defer r.Unlock()
	if l != nil {
		l.At = time.Now().UTC().Format(time.RFC3339Nano)
		l.RetrySince = l.At
		if r.live != nil && l.TurnID == r.live.TurnID {
			l.RetrySince = r.live.RetrySince
		}
	}
	if sameLive(r.live, l) {
		return
	}
	r.live = l
	n.pushLive(p.id, l)
}

func (n *Node) replayRetry(p *assistantProc) {
	p.retry.Lock()
	defer p.retry.Unlock()
	if p.retry.live != nil {
		n.pushLive(p.id, p.retry.live)
	}
}
