package node

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const errCodex698020001 = `{"error":{"code":"698020001","message":"GPT Responses API request failed","type":"invalid_request_error"}}`
const errCodexOther400 = `{"error":{"code":"context_length_exceeded","message":"Input exceeds model context window","type":"invalid_request_error"}}`

func setupCodex698020001Test(t *testing.T, maxRetries int) (*Node, *assistantProc, *fakeAppServer, *[]time.Duration, *sync.Mutex) {
	t.Helper()
	n := codexTestNode(t)
	probedLaunchers(t, map[string]string{"cx_test": "codex"})

	prevMax, prevBase, prevCap, prevWait := codex698020001MaxRetries, codex698020001BaseDelay, codex698020001MaxDelay, assistantRecoveryBackoffWait
	codex698020001MaxRetries = maxRetries
	codex698020001BaseDelay = 500 * time.Millisecond
	codex698020001MaxDelay = 8 * time.Second

	var delays []time.Duration
	var dmu sync.Mutex
	assistantRecoveryBackoffWait = func(ctx context.Context, d time.Duration) bool {
		if ctx != nil && ctx.Err() != nil {
			return false
		}
		dmu.Lock()
		delays = append(delays, d)
		dmu.Unlock()
		return true
	}
	t.Cleanup(func() {
		codex698020001MaxRetries = prevMax
		codex698020001BaseDelay = prevBase
		codex698020001MaxDelay = prevCap
		assistantRecoveryBackoffWait = prevWait
	})

	cwd := t.TempDir()
	p, c, f := newFakeCodex(t, n, cwd)
	p.id = testThread
	c.threadID = testThread
	n.processes.Register(testThread, "", p)
	n.state.put(testThread, sessionState{Launcher: "cx_test", Cwd: cwd, OriginKnown: true})
	return n, p, f, &delays, &dmu
}

func TestAssistantCodexTransient698020001RetriesSeamlesslyThenSucceeds(t *testing.T) {
	n, p, f, delays, dmu := setupCodex698020001Test(t, 8)
	failObj := map[string]any{"message": errCodex698020001, "codexErrorInfo": "other"}

	// Initial turn starts.
	f.push(map[string]any{"method": "turn/started", "params": map[string]any{"threadId": testThread, "turn": map[string]any{"id": "t0", "status": "inProgress"}}})
	waitFor(t, "initial turn busy", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.busy
	})

	// 3 consecutive transient 698020001 failures must keep p.busy=true (never flashing idle/interrupted)
	// and trigger 3 automatic same-model resends with exponential backoff.
	for i := 1; i <= 3; i++ {
		turnID := fmt.Sprintf("t%d", i-1)
		f.push(map[string]any{
			"method": "turn/completed",
			"params": map[string]any{
				"threadId": testThread,
				"turn":     map[string]any{"id": turnID, "status": "failed", "error": failObj},
			},
		})
		waitFor(t, fmt.Sprintf("retry %d sent", i), func() bool {
			return len(f.sent("turn/start")) == i
		})
		p.mu.Lock()
		busy := p.busy
		p.mu.Unlock()
		if !busy {
			t.Fatalf("after transient 698020001 #%d: p.busy dropped to false (would flash interrupted)", i)
		}
		// Simulate next turn starting from the resent continuation.
		nextTurn := fmt.Sprintf("t%d", i)
		f.push(map[string]any{"method": "turn/started", "params": map[string]any{"threadId": testThread, "turn": map[string]any{"id": nextTurn, "status": "inProgress"}}})
	}

	// Attempt 4 succeeds cleanly.
	f.push(map[string]any{
		"method": "turn/completed",
		"params": map[string]any{
			"threadId": testThread,
			"turn":     map[string]any{"id": "t3", "status": "completed", "error": nil},
		},
	})
	waitFor(t, "turn completed cleanly", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return !p.busy
	})
	p.mu.Lock()
	turnErr := p.turnError
	p.mu.Unlock()
	if turnErr != "" {
		t.Fatalf("expected clean success after transient retries, got TurnError=%q", turnErr)
	}
	if n.recoveryReg().Lookup(testThread) != nil {
		t.Fatal("recovery entry should be cleared after success")
	}

	dmu.Lock()
	gotDelays := append([]time.Duration(nil), (*delays)...)
	dmu.Unlock()
	if len(gotDelays) != 3 {
		t.Fatalf("recorded %d backoff waits, want 3: %v", len(gotDelays), gotDelays)
	}
	// Attempt 0 ceiling=500ms ([250ms,500ms]), attempt 1 ceiling=1000ms ([500ms,1000ms]), attempt 2 ceiling=2000ms ([1000ms,2000ms]).
	if gotDelays[0] < 250*time.Millisecond || gotDelays[0] > 500*time.Millisecond ||
		gotDelays[1] < 500*time.Millisecond || gotDelays[1] > 1000*time.Millisecond ||
		gotDelays[2] < 1000*time.Millisecond || gotDelays[2] > 2000*time.Millisecond {
		t.Fatalf("unexpected exponential jitter backoff sequence: %v", gotDelays)
	}
}

func TestAssistantCodexPermanent698020001HitsRetryCapCleanly(t *testing.T) {
	const maxRetries = 8
	n, p, f, delays, dmu := setupCodex698020001Test(t, maxRetries)
	failObj := map[string]any{"message": errCodex698020001, "codexErrorInfo": "other"}

	f.push(map[string]any{"method": "turn/started", "params": map[string]any{"threadId": testThread, "turn": map[string]any{"id": "t0", "status": "inProgress"}}})
	waitFor(t, "initial turn busy", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.busy
	})

	// Drive 8 transient failures (each schedules a retry) plus the 9th final failure (hits cap).
	for i := 1; i <= maxRetries; i++ {
		f.push(map[string]any{
			"method": "turn/completed",
			"params": map[string]any{
				"threadId": testThread,
				"turn":     map[string]any{"id": fmt.Sprintf("t%d", i-1), "status": "failed", "error": failObj},
			},
		})
		waitFor(t, fmt.Sprintf("retry %d sent", i), func() bool {
			return len(f.sent("turn/start")) == i
		})
		f.push(map[string]any{"method": "turn/started", "params": map[string]any{"threadId": testThread, "turn": map[string]any{"id": fmt.Sprintf("t%d", i), "status": "inProgress"}}})
	}

	// 9th attempt (after 8 retries) also fails -> must stop cleanly, NOT loop forever.
	f.push(map[string]any{
		"method": "turn/completed",
		"params": map[string]any{
			"threadId": testThread,
			"turn":     map[string]any{"id": fmt.Sprintf("t%d", maxRetries), "status": "failed", "error": failObj},
		},
	})
	waitFor(t, "exhausted turn stops cleanly", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return !p.busy
	})

	if got := len(f.sent("turn/start")); got != maxRetries {
		t.Fatalf("sent %d retries, want exact cap %d", got, maxRetries)
	}
	dmu.Lock()
	delayCount := len(*delays)
	dmu.Unlock()
	if delayCount != maxRetries {
		t.Fatalf("recorded %d backoff waits, want %d", delayCount, maxRetries)
	}
	p.mu.Lock()
	turnErr, turnKind := p.turnError, p.turnErrorKind
	p.mu.Unlock()
	if turnErr != errCodex698020001 || turnKind != proto.TurnErrorTransient {
		t.Fatalf("exhausted failure = (%q, %q), want (%q, %q)", turnErr, turnKind, errCodex698020001, proto.TurnErrorTransient)
	}
	if n.recoveryReg().Lookup(testThread) != nil {
		t.Fatal("exhausted recovery entry must be cleared from registry")
	}
}

func TestAssistantCodexNon698020001HTTP400FailsFast(t *testing.T) {
	_, p, f, delays, dmu := setupCodex698020001Test(t, 8)
	bad400 := map[string]any{
		"message":        errCodexOther400,
		"codexErrorInfo": map[string]any{"httpConnectionFailed": map[string]any{"httpStatusCode": 400}},
	}

	f.push(map[string]any{"method": "turn/started", "params": map[string]any{"threadId": testThread, "turn": map[string]any{"id": "t0", "status": "inProgress"}}})
	waitFor(t, "initial turn busy", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.busy
	})

	f.push(map[string]any{
		"method": "turn/completed",
		"params": map[string]any{
			"threadId": testThread,
			"turn":     map[string]any{"id": "t0", "status": "failed", "error": bad400},
		},
	})
	waitFor(t, "non-698020001 400 fails immediately", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return !p.busy
	})

	if got := len(f.sent("turn/start")); got != 0 {
		t.Fatalf("non-698020001 400 must fail fast with 0 retries, got %d retries", got)
	}
	dmu.Lock()
	delayCount := len(*delays)
	dmu.Unlock()
	if delayCount != 0 {
		t.Fatalf("non-698020001 400 slept %d times, want 0", delayCount)
	}
	p.mu.Lock()
	turnErr, turnKind := p.turnError, p.turnErrorKind
	p.mu.Unlock()
	if turnErr != errCodexOther400 || turnKind != proto.TurnErrorUser {
		t.Fatalf("non-698020001 400 = (%q, %q), want (%q, %q)", turnErr, turnKind, errCodexOther400, proto.TurnErrorUser)
	}
}
