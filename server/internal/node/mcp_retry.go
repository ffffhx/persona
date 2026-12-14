package node

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

var errHubNotConnected = errors.New("Persona hub is not connected")

// Only the local writer can prove non-delivery. A remote RPC error (even
// "node_restarting") or a failed write may follow an executed operation.
func isPreSendRPCError(err error) bool {
	return errors.Is(err, rpc.ErrNotSent) || errors.Is(err, rpc.ErrSuspended)
}

// callHubMCP buffers a call in the caller's goroutine. A generation change
// wakes it immediately, even if the peer was replaced during invoke. Bound
// new attempts, not an accepted call waiting for a user or a long operation.
func (rh *RuntimeHost) callHubMCP(ctx context.Context, safe bool, invoke func(*Node) error) error {
	deadline := time.Now().Add(proto.DefaultMCPRetryBudget)
	last := errHubNotConnected
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if attempt > 0 && time.Until(deadline) <= 0 {
			return last
		}
		rh.mu.Lock()
		n, changed := rh.node, rh.hubChanged
		rh.mu.Unlock()
		if changed == nil && n == nil {
			return last // no hub has ever attached
		}
		if n != nil && n.peer == nil {
			return last
		}
		if n != nil {
			err := invoke(n)
			if err == nil || ctx.Err() != nil {
				return err
			}
			var remote *rpc.Error
			if errors.As(err, &remote) && remote.Code != "" {
				return err // application refusal, regardless of the message
			}
			transient := errors.Is(err, rpc.ErrClosed) || proto.IsTransientRPCError(err)
			if !isPreSendRPCError(err) && !(safe && transient) {
				return err
			}
			last = err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return last
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		case <-time.After((proto.RetryBackoff{}).NextDelay(attempt, remaining)):
		}
	}
}

// Stdio nodes have no replacement connection. Their MCP client can redial
// a new socket when the node explicitly reports that nothing was sent.
func (n *Node) socketMCP(ctx context.Context, safe bool, invoke func(*Node) error) error {
	if n.residentCtx == nil {
		return invoke(n)
	}
	return n.runtimeHost.callHubMCP(ctx, safe, invoke)
}
