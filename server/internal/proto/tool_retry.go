package proto

import (
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"syscall"
	"time"
)

// Default retry buffer policy for transient Hub/Node RPC disconnects during short restarts (1–2s blips).
const (
	DefaultMCPRetryBudget   = 10 * time.Second
	DefaultMCPRetryInitial  = 150 * time.Millisecond
	DefaultMCPRetryMaxDelay = 1500 * time.Millisecond
)

// IsMCPToolRetrySafe is deliberately exact and default-deny. Only built-in
// queries with no mutation or delivery semantics may run again after send.
// In particular, report_to_supervisor records and delivers a new report.
func IsMCPToolRetrySafe(name string) bool {
	switch name {
	case "agents_list", "agent_read", "machines_list",
		"todo_list", "todo_get", "todo_decisions", "todo_repositories_get",
		"kb_search", "kb_list", "kb_get", "kb_history_status",
		"health_profile_get", "health_event_list", "health_summary":
		return true
	}
	return false
}

// IsTransientRPCError reports whether err represents a transient transport-layer disconnect
// (e.g. rpc: connection closed, EOF, broken pipe, connection reset/refused, use of closed network connection).
// Caller cancellations and deadline expirations are never considered transient transport disconnects.
func IsTransientRPCError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, io.ErrClosedPipe) ||
		errors.Is(err, net.ErrClosed) ||
		errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.ECONNREFUSED) {
		return true
	}
	// Older local clients may have lost the error chain.
	switch err.Error() {
	case "rpc: connection closed", "node closed connection: EOF", "Persona hub is not connected":
		return true
	}
	return false
}

// IsTransientHubToolErrorText recognizes the node's legacy wire replies.
// Never substring-match arbitrary application errors or tool output.
func IsTransientHubToolErrorText(text string) bool {
	switch text {
	case "Persona hub error: rpc: connection closed", "Persona hub error: EOF",
		"Persona hub error: write: broken pipe", "Persona hub error: use of closed network connection",
		"Persona hub error: not connected", "Persona hub is not connected":
		return true
	}
	return false
}

// RetryBackoff computes bounded exponential backoff delays with +/-25% jitter.
type RetryBackoff struct {
	Initial time.Duration
	Max     time.Duration
}

// NextDelay returns the backoff delay for zero-based attempt (0, 1, 2, ...), clamped to remaining.
func (b RetryBackoff) NextDelay(attempt int, remaining time.Duration) time.Duration {
	if remaining <= 0 {
		return 0
	}
	initial := b.Initial
	if initial <= 0 {
		initial = DefaultMCPRetryInitial
	}
	maxDelay := b.Max
	if maxDelay <= 0 {
		maxDelay = DefaultMCPRetryMaxDelay
	}
	d := initial
	for range max(attempt, 0) {
		if d >= maxDelay/2 {
			d = maxDelay
			break
		}
		d *= 2
	}
	if d > maxDelay {
		d = maxDelay
	}
	// Apply +/-25% jitter using lock-free math/rand/v2 so concurrent callers do not synchronize.
	quarter := d / 4
	if quarter > 0 {
		jitter := time.Duration(rand.Int64N(int64(2*quarter)+1)) - quarter
		d += jitter
	}
	if d < time.Millisecond {
		d = time.Millisecond
	}
	if d > remaining {
		d = remaining
	}
	return min(d, maxDelay)
}
