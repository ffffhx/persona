package node

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy/quota"
	"github.com/nwverse/persona/server/internal/proto"
)

func stubAgyRetryWait(t *testing.T) {
	t.Helper()
	old := agyUsageSleep
	t.Cleanup(func() { agyUsageSleep = old })
	agyUsageSleep = func(ctx context.Context, d time.Duration) bool {
		if d != 15*time.Second {
			t.Errorf("retry delay = %v", d)
		}
		return ctx.Err() == nil
	}
}

func TestAgyUsageRetrySequence(t *testing.T) {
	cacheAgyUsageLaunchers(t, []proto.Launcher{{Name: "agy-a", Agent: "agy", Source: "path"}}, nil, time.Now())
	stubAgyUsagePolling(t)
	stubAgyRetryWait(t)
	n := &Node{home: t.TempDir()}
	now := time.Now()
	agyUsageNow = func() time.Time { return now }
	var calls, waits, succeedAt int
	agyUsageSleep = func(ctx context.Context, d time.Duration) bool {
		waits++
		if d != 15*time.Second {
			t.Errorf("retry delay = %v", d)
		}
		now = now.Add(d)
		return true
	}
	agyUsageProbeFunc = func(ctx context.Context, l agyUsageLauncher) proto.UsageNodeAccount {
		calls++
		if calls == succeedAt {
			return proto.UsageNodeAccount{UsageAccount: proto.UsageAccount{Provider: "agy", SampledAt: now, Windows: []proto.UsageWindow{{WindowMinutes: 300}}}}
		}
		l.noteFailure(classifyAgyUsageErr(&quota.NativeStatusError{StatusCode: 503}))
		return proto.UsageNodeAccount{}
	}
	var state map[string]agyUsageProbe
	poll := func() map[string]agyUsageProbe {
		return n.collectAgyWrapperUsage(t.Context(), state, nil, make(map[string]proto.UsageNodeAccount), usageRefreshScheduled)
	}
	for i, minutes := range []int{5, 10, 20, 30, 30} {
		state = poll()
		p := state["agy-a"]
		if !p.failed || p.fails != i+1 || p.next.Sub(now) != time.Duration(minutes)*time.Minute || calls != i+2 || waits != 1 {
			t.Fatalf("failure %d: %+v delay=%s calls=%d waits=%d", i+1, p, p.next.Sub(now), calls, waits)
		}
		now = p.next.Add(-time.Nanosecond)
		if len(poll()) != 0 {
			t.Fatal("probe ran before backoff expired")
		}
		now = p.next
	}
	for _, attempt := range []int{1, 2} {
		succeedAt = calls + attempt
		state = poll()
		p := state["agy-a"]
		if p.failed || p.fails != 0 || p.next.Sub(now) != agyUsageMinInterval || waits != attempt || calls != succeedAt {
			t.Fatalf("recovery on attempt %d: %+v calls=%d waits=%d", attempt, p, calls, waits)
		}
		now = p.next
	}
	state = poll()
	if p := state["agy-a"]; p.fails != 1 || p.next.Sub(now) != 5*time.Minute || waits != 3 {
		t.Fatalf("new failure after recovery: %+v waits=%d", p, waits)
	}
}

func TestAgyUsageRefusalSkipsRetryAndFallback(t *testing.T) {
	cacheAgyUsageLaunchers(t, []proto.Launcher{{Name: "agy-a", Agent: "agy", Source: "path"}}, nil, time.Now())
	stubAgyUsagePolling(t)
	stubAgyRetryWait(t)
	agyUsageSleep = func(context.Context, time.Duration) bool { t.Error("unexpected quick retry"); return false }
	oldACP, oldCLI := agyUsageACPProbe, agyUsageCLIProbe
	t.Cleanup(func() { agyUsageACPProbe, agyUsageCLIProbe = oldACP, oldCLI; agyWrapperState.reset() })
	agyUsageCLIProbe = func(context.Context, agyUsageLauncher) (proto.UsageNodeAccount, agyUsageCLIResult) {
		t.Error("unexpected CLI fallback")
		return proto.UsageNodeAccount{}, agyUsageCLIFailed
	}
	now := time.Now()
	agyUsageNow = func() time.Time { return now }
	n := &Node{home: t.TempDir()}
	for _, tc := range []struct {
		status      int
		after, want time.Duration
	}{
		{429, 0, 30 * time.Minute}, {429, 45 * time.Minute, 45 * time.Minute}, {401, 0, 30 * time.Minute}, {403, 0, 30 * time.Minute},
	} {
		agyWrapperState.reset()
		agyUsageACPProbe = func(ctx context.Context, l agyUsageLauncher) (proto.UsageNodeAccount, agyUserIdentity, bool) {
			l.noteFailure(classifyAgyUsageErr(fmt.Errorf("quota: %w", &quota.NativeStatusError{StatusCode: tc.status, RetryAfter: tc.after})))
			return proto.UsageNodeAccount{}, agyUserIdentity{}, false
		}
		state := n.collectAgyWrapperUsage(t.Context(), nil, nil, make(map[string]proto.UsageNodeAccount), usageRefreshScheduled)
		if p := state["agy-a"]; !p.failed || p.fails != 0 || p.next.Sub(now) != tc.want {
			t.Errorf("status %d: %+v delay=%v", tc.status, p, p.next.Sub(now))
		}
	}
}

func TestAgyUsageCLIFailureClassification(t *testing.T) {
	for text, want := range map[string]agyUsageFailureKind{
		"deadline exceeded": agyUsageTransient, "connection reset": agyUsageTransient, "HTTP 503": agyUsageTransient,
		"HTTP 429": agyUsageRateLimited, "rate limit exceeded": agyUsageRateLimited, "rate_limit_exceeded": agyUsageRateLimited, "RESOURCE_EXHAUSTED": agyUsageRateLimited,
		"not signed in": agyUsageRefused, "unauthenticated": agyUsageRefused, "permission_denied": agyUsageRefused,
		"Eligibility check failed: not currently available in your location": agyUsageRefused,
		"account not eligible": agyUsageRefused, "Eligibility check failed: network timeout": agyUsageTransient,
	} {
		if got := classifyAgyUsageText([]byte(text)); got != want {
			t.Errorf("%q: %v, want %v", text, got, want)
		}
	}
	if runtime.GOOS == "windows" {
		return
	}
	path := writeExecutable(t, filepath.Join(t.TempDir(), "agy-region"), "#!/bin/sh\necho 'not available in your region' >&2\nexit 1\n")
	l := agyUsageLauncher{name: "agy-region", path: path, failure: &agyUsageFailure{}}
	probeAgyWrapperUsageCLI(t.Context(), l)
	if l.failure.kind != agyUsageRefused {
		t.Fatalf("nonzero CLI exit: %+v", l.failure)
	}
}

func TestAgyUsageCancelDuringQuickRetry(t *testing.T) {
	cacheAgyUsageLaunchers(t, []proto.Launcher{{Name: "agy-a", Agent: "agy", Source: "path"}}, nil, time.Now())
	stubAgyUsagePolling(t)
	oldSleep := agyUsageSleep
	t.Cleanup(func() { agyUsageSleep = oldSleep })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	agyUsageProbeFunc = func(context.Context, agyUsageLauncher) proto.UsageNodeAccount {
		calls++
		return proto.UsageNodeAccount{}
	}
	agyUsageSleep = func(ctx context.Context, d time.Duration) bool {
		cancel()
		return oldSleep(ctx, d)
	}
	n := &Node{home: t.TempDir()}
	state := n.collectAgyWrapperUsage(ctx, nil, nil, make(map[string]proto.UsageNodeAccount), usageRefreshScheduled)
	if calls != 1 || ctx.Err() == nil || state != nil {
		t.Fatalf("cancelled retry: calls=%d err=%v state=%v", calls, ctx.Err(), state)
	}
}
