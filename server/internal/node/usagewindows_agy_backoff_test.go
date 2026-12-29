package node

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/quota"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota/orchestrator"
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
	n.usageWin.now = func() time.Time { return now }
	var calls, waits, succeedAt int
	agyUsageSleep = func(ctx context.Context, d time.Duration) bool {
		waits++
		if d != 15*time.Second {
			t.Errorf("retry delay = %v", d)
		}
		now = now.Add(d)
		return true
	}
	n.usageWin.agyProbe = func(ctx context.Context, l agyUsageLauncher) proto.UsageNodeAccount {
		calls++
		if calls == succeedAt {
			return proto.UsageNodeAccount{UsageAccount: proto.UsageAccount{Provider: "agy", SampledAt: now, Windows: []proto.UsageWindow{{WindowMinutes: 300}}}}
		}
		l.noteFailure(classifyAgyUsageErr(&quota.NativeStatusError{StatusCode: 503}))
		return proto.UsageNodeAccount{}
	}
	var state map[string]agyUsageProbe
	poll := func() map[string]agyUsageProbe {
		return n.collectAgyWrapperUsage(t.Context(), state, nil, make(map[string]proto.UsageNodeAccount), false)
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
		if p.failed || p.fails != 0 || p.next.Sub(now) != orchestrator.AgyMinInterval || waits != attempt || calls != succeedAt {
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
	now := time.Now()
	n := &Node{home: t.TempDir()}
	n.usageWin.now = func() time.Time { return now }
	n.usageWin.agyCLIProbe = func(context.Context, agyUsageLauncher) (proto.UsageNodeAccount, int) {
		t.Error("unexpected CLI fallback")
		return proto.UsageNodeAccount{}, quota.CLIStatusFailed
	}
	for _, tc := range []struct {
		status      int
		after, want time.Duration
	}{
		{429, 0, 30 * time.Minute}, {429, 45 * time.Minute, 45 * time.Minute}, {401, 0, 30 * time.Minute}, {403, 0, 30 * time.Minute},
	} {
		n.usageWin.agyWrapper = usagequota.AgyWrapperMemory{}
		n.usageWin.agyACPProbe = func(ctx context.Context, l agyUsageLauncher) (proto.UsageNodeAccount, usagequota.AgyIdentity, bool) {
			l.noteFailure(classifyAgyUsageErr(fmt.Errorf("quota: %w", &quota.NativeStatusError{StatusCode: tc.status, RetryAfter: tc.after})))
			return proto.UsageNodeAccount{}, usagequota.AgyIdentity{}, false
		}
		state := n.collectAgyWrapperUsage(t.Context(), nil, nil, make(map[string]proto.UsageNodeAccount), false)
		if p := state["agy-a"]; !p.failed || p.fails != 0 || p.next.Sub(now) != tc.want {
			t.Errorf("status %d: %+v delay=%v", tc.status, p, p.next.Sub(now))
		}
	}
}

func TestAgyUsageCLIFailureClassification(t *testing.T) {
	for text, want := range map[string]quota.FailureKind{
		"deadline exceeded": quota.Transient, "connection reset": quota.Transient, "HTTP 503": quota.Transient,
		"HTTP 429": quota.RateLimited, "rate limit exceeded": quota.RateLimited, "rate_limit_exceeded": quota.RateLimited, "RESOURCE_EXHAUSTED": quota.RateLimited,
		"not signed in": quota.Refused, "unauthenticated": quota.Refused, "permission_denied": quota.Refused,
		"Eligibility check failed: not currently available in your location": quota.Refused,
		"account not eligible": quota.Refused, "Eligibility check failed: network timeout": quota.Transient,
	} {
		if got := quota.ClassifyFailureText([]byte(text)); got != want {
			t.Errorf("%q: %v, want %v", text, got, want)
		}
	}
	if runtime.GOOS == "windows" {
		return
	}
	path := writeExecutable(t, filepath.Join(t.TempDir(), "agy-region"), "#!/bin/sh\necho 'not available in your region' >&2\nexit 1\n")
	n := &Node{home: t.TempDir()}
	l := agyUsageLauncher{name: "agy-region", path: path, failure: &agyUsageFailure{}}
	orchestrator.ProbeAgyWrapperCLI(n.agyUsageDeps(l), t.Context(), &n.usageWin.agyWrapper, agyWrapperStateKey(l), "", "")
	if l.failure.kind != quota.Refused {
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
	n := &Node{home: t.TempDir()}
	n.usageWin.agyProbe = func(context.Context, agyUsageLauncher) proto.UsageNodeAccount {
		calls++
		return proto.UsageNodeAccount{}
	}
	agyUsageSleep = func(ctx context.Context, d time.Duration) bool {
		cancel()
		return oldSleep(ctx, d)
	}
	state := n.collectAgyWrapperUsage(ctx, nil, nil, make(map[string]proto.UsageNodeAccount), false)
	if calls != 1 || ctx.Err() == nil || state != nil {
		t.Fatalf("cancelled retry: calls=%d err=%v state=%v", calls, ctx.Err(), state)
	}
}

func TestAgyProfileUsageEligibilityRefusalFallback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture is a Unix shell script")
	}
	stubAgyUsagePolling(t)
	stubAgyRetryWait(t)
	now := time.Date(2026, 12, 21, 14, 0, 0, 0, time.UTC)
	cacheAgyUsageLaunchers(t, []proto.Launcher{{Name: "agy", Source: "path", Agent: "agy"}}, nil, now)

	setupProfile := func(t *testing.T, cliScript string) (*Node, string) {
		t.Helper()
		home := t.TempDir()
		addAgyProfileFixture(t, home, "ultra")
		cfgDir := agyProfileData(agyProfileHome(home, "ultra"))
		writeAgyProfileFixture(t, filepath.Join(cfgDir, agyProfileToken),
			`{"id_token_email":"ultra@example.com","token":{"refresh_token":"fixture-ultra","expiry":"2999-01-01T00:00:00Z"}}`)
		bin := writeExecutable(t, filepath.Join(t.TempDir(), "agy"), cliScript)
		oldFind := findAgyExecutable
		findAgyExecutable = func() string { return bin }
		t.Cleanup(func() { findAgyExecutable = oldFind })
		n := &Node{home: home, dir: t.TempDir()}
		n.usageWin.now = func() time.Time { return now }
		return n, cfgDir
	}

	const regionRefusedScript = "#!/bin/sh\necho 'Error: Eligibility check failed: Your current account is not eligible for Antigravity, because it is not currently available in your location.' >&2\nexit 1\n"

	t.Run("falls back to live profile daemon RPC without 30m cooldown", func(t *testing.T) {
		n, cfgDir := setupProfile(t, regionRefusedScript)
		n.usageWin.agyACPProbe = func(context.Context, agyUsageLauncher) (proto.UsageNodeAccount, usagequota.AgyIdentity, bool) {
			t.Error("unexpected ACP spawn when live profile daemon answered")
			return proto.UsageNodeAccount{}, usagequota.AgyIdentity{}, false
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Codeium-Csrf-Token") != "ultra-csrf-token" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case quota.NativeService + "RetrieveUserQuotaSummary":
				_, _ = io.WriteString(w, `{"response":{"groups":[{"displayName":"Gemini Models","buckets":[{"window":"5h","remainingFraction":0.8,"resetTime":"2026-12-21T18:00:00Z"},{"window":"weekly","remainingFraction":0.5,"resetTime":"2026-12-28T14:00:00Z"}]}]}}`)
			case quota.NativeService + "GetUserStatus":
				_, _ = io.WriteString(w, `{"userStatus":{"email":"ultra@example.com","userTier":{"id":"g1-ultra-tier","name":"Google AI Ultra"}}}`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()
		port := srv.Listener.Addr().(*net.TCPAddr).Port
		daemonDir := filepath.Join(cfgDir, "daemon")
		writeAgyProfileFixture(t, filepath.Join(daemonDir, fmt.Sprintf("cli_%d.json", port)),
			fmt.Sprintf(`{"pid":%d,"httpPort":%d,"csrfToken":"ultra-csrf-token"}`, os.Getpid(), port))

		found := map[string]proto.UsageNodeAccount{}
		updates := n.collectAgyWrapperUsage(t.Context(), nil, nil, found, false)
		p := updates["agy@ultra"]
		if p.failed || p.fails != 0 || p.next.Sub(now) != orchestrator.AgyMinInterval {
			t.Fatalf("expected normal interval after daemon fallback, got %+v (delay=%v)", p, p.next.Sub(now))
		}
		sample, ok := found["agy-profile:ultra"]
		if !ok || len(sample.Windows) != 2 || sample.Plan != "Google AI Ultra" || sample.Name != "Google AI Ultra" ||
			sample.AccountLabel != "ultra@example.com" || sample.AccountKey == "" || !reflect.DeepEqual(sample.Launchers, []string{"agy@ultra"}) {
			t.Fatalf("unexpected fallback sample: %+v", sample)
		}
	})

	t.Run("falls back to ACP when no live profile daemon exists", func(t *testing.T) {
		n, _ := setupProfile(t, regionRefusedScript)
		acpCalls := 0
		n.usageWin.agyACPProbe = func(ctx context.Context, l agyUsageLauncher) (proto.UsageNodeAccount, usagequota.AgyIdentity, bool) {
			acpCalls++
			if l.profileID != "ultra" || l.profileEnv["PERSONA_AGY_PROFILE"] != "ultra" {
				t.Errorf("wrong profile launcher in ACP fallback: %+v", l)
			}
			return proto.UsageNodeAccount{
				UsageAccount: proto.UsageAccount{
					Provider: agyAgent, Name: "Google AI Ultra", Plan: "Google AI Ultra",
					AccountLabel: "ultra@example.com", SampledAt: now,
					Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 15}},
				},
			}, usagequota.AgyIdentity{Name: "ultra@example.com", Plan: "Google AI Ultra"}, true
		}

		found := map[string]proto.UsageNodeAccount{}
		updates := n.collectAgyWrapperUsage(t.Context(), nil, nil, found, false)
		if acpCalls != 1 {
			t.Fatalf("acpCalls = %d, want 1", acpCalls)
		}
		if p := updates["agy@ultra"]; p.failed || p.next.Sub(now) != orchestrator.AgyMinInterval {
			t.Fatalf("expected normal interval after ACP fallback, got %+v (delay=%v)", p, p.next.Sub(now))
		}
		if sample := found["agy-profile:ultra"]; len(sample.Windows) != 1 || sample.Windows[0].UsedPercent != 15 || sample.AccountKey == "" {
			t.Fatalf("unexpected ACP fallback sample: %+v", sample)
		}
	})

	t.Run("keeps 30m cooldown when both CLI and fallbacks fail", func(t *testing.T) {
		n, _ := setupProfile(t, regionRefusedScript)
		n.usageWin.agyACPProbe = func(context.Context, agyUsageLauncher) (proto.UsageNodeAccount, usagequota.AgyIdentity, bool) {
			return proto.UsageNodeAccount{}, usagequota.AgyIdentity{}, false
		}
		found := map[string]proto.UsageNodeAccount{}
		updates := n.collectAgyWrapperUsage(t.Context(), nil, nil, found, false)
		if len(found) != 0 {
			t.Fatalf("expected no sample, got %+v", found)
		}
		if p := updates["agy@ultra"]; !p.failed || p.fails != 0 || p.next.Sub(now) != agyUsageLongCooldown {
			t.Fatalf("expected 30m cooldown, got %+v (delay=%v)", p, p.next.Sub(now))
		}
	})

	t.Run("skips daemon and ACP fallback on 429 rate limit", func(t *testing.T) {
		n, _ := setupProfile(t, "#!/bin/sh\necho 'HTTP 429 RESOURCE_EXHAUSTED' >&2\nexit 1\n")
		oldDaemon := agyProfileDaemonProbe
		t.Cleanup(func() { agyProfileDaemonProbe = oldDaemon })
		agyProfileDaemonProbe = func(context.Context, agyUsageLauncher, string, func() time.Time) (proto.UsageNodeAccount, bool) {
			t.Error("unexpected daemon fallback on rate limit")
			return proto.UsageNodeAccount{}, false
		}
		n.usageWin.agyACPProbe = func(context.Context, agyUsageLauncher) (proto.UsageNodeAccount, usagequota.AgyIdentity, bool) {
			t.Error("unexpected ACP fallback on rate limit")
			return proto.UsageNodeAccount{}, usagequota.AgyIdentity{}, false
		}
		found := map[string]proto.UsageNodeAccount{}
		updates := n.collectAgyWrapperUsage(t.Context(), nil, nil, found, false)
		if len(found) != 0 {
			t.Fatalf("expected no sample, got %+v", found)
		}
		if p := updates["agy@ultra"]; !p.failed || p.fails != 0 || p.next.Sub(now) != agyUsageLongCooldown {
			t.Fatalf("expected 30m rate-limit cooldown, got %+v (delay=%v)", p, p.next.Sub(now))
		}
	})
}
