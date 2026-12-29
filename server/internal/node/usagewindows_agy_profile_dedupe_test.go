package node

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/quota"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestProbeAgyProfileUsageUnifiesAccountKeyAndLabels(t *testing.T) {
	home := t.TempDir()
	if err := AddAgyProfile(home, "ultra", "Ultra", 0); err != nil {
		t.Fatal(err)
	}
	if err := AddAgyProfile(home, "pro", "Pro", 1); err != nil {
		t.Fatal(err)
	}
	if err := AddAgyProfile(home, "noemail", "Work", 2); err != nil {
		t.Fatal(err)
	}
	writeProfileToken := func(id, payload string) {
		t.Helper()
		p := filepath.Join(agyProfileData(agyProfileHome(home, id)), agyProfileToken)
		if err := os.WriteFile(p, []byte(payload), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeProfileToken("ultra", `{"id_token_email":"Ultra@Example.com","token":{"refresh_token":"rt-u"}}`)
	writeProfileToken("pro", `{"id_token_email":"pro@example.com","token":{"refresh_token":"rt-p"}}`)
	writeProfileToken("noemail", `{"token":{"refresh_token":"rt-only"}}`)

	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	reset := now.Add(2 * time.Hour)
	stubAgyUsagePolling(t)
	n := &Node{home: home, dir: t.TempDir()}
	n.usageWin.now = func() time.Time { return now }
	oldFind := findAgyExecutable
	findAgyExecutable = func() string { return "/usr/bin/true" }
	t.Cleanup(func() { findAgyExecutable = oldFind })
	n.usageWin.agyCLIProbe = func(_ context.Context, _ agyUsageLauncher) (proto.UsageNodeAccount, int) {
		return proto.UsageNodeAccount{
			UsageAccount: proto.UsageAccount{
				Provider:  agyAgent,
				Name:      "Antigravity",
				SampledAt: now,
				Windows:   []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 25, ResetsAt: &reset}},
			},
		}, quota.CLIStatusRead
	}
	oldStatusProbe := agyProfileDaemonStatusProbe
	agyProfileDaemonStatusProbe = func(_ context.Context, configDir string) (usagequota.AgyIdentity, bool) {
		if configDir == agyProfileData(agyProfileHome(home, "ultra")) {
			return usagequota.AgyIdentity{
				Name:       "ultra@example.com",
				Plan:       "Google AI Ultra",
				AccountKey: usagequota.AgyAccountKey("ultra@example.com"),
			}, true
		}
		return usagequota.AgyIdentity{}, false
	}
	t.Cleanup(func() { agyProfileDaemonStatusProbe = oldStatusProbe })

	ultra := n.probeAgyProfileUsage(t.Context(), agyUsageLauncher{name: "agy@ultra", profileID: "ultra", displayName: "Ultra"})
	if want := usagequota.AgyAccountKey("ultra@example.com"); ultra.AccountKey != want {
		t.Fatalf("ultra AccountKey = %q, want %q", ultra.AccountKey, want)
	}
	if ultra.Plan != "Google AI Ultra" || ultra.Name != "Google AI Ultra" || ultra.AccountLabel != "ultra@example.com" {
		t.Fatalf("ultra labeling = %+v", ultra.UsageAccount)
	}

	pro := n.probeAgyProfileUsage(t.Context(), agyUsageLauncher{name: "agy@pro", profileID: "pro", displayName: "Pro"})
	if want := usagequota.AgyAccountKey("pro@example.com"); pro.AccountKey != want {
		t.Fatalf("pro AccountKey = %q, want %q", pro.AccountKey, want)
	}
	if pro.Plan != "" || pro.Name != "Antigravity Pro" || pro.AccountLabel != "pro@example.com" {
		t.Fatalf("pro labeling = %+v", pro.UsageAccount)
	}
	// NormalizeAgyUsageTitle must retain "Antigravity Pro" when Plan == "" and keep AccountLabel intact.
	normalized := pro.UsageAccount
	usagequota.NormalizeAgyUsageTitle(&normalized)
	if normalized.Name != "Antigravity Pro" || normalized.AccountLabel != "pro@example.com" {
		t.Fatalf("normalized pro = %+v, want Name=%q AccountLabel=%q", normalized, "Antigravity Pro", "pro@example.com")
	}

	noEmail := n.probeAgyProfileUsage(t.Context(), agyUsageLauncher{name: "agy@noemail", profileID: "noemail"})
	before, signedIn, err := readAgyProfileSignIn(home, "noemail")
	if err != nil || !signedIn {
		t.Fatalf("readAgyProfileSignIn(noemail) = (%q, %v, %v)", before, signedIn, err)
	}
	if want := agy.SignInDigest(before); noEmail.AccountKey != want {
		t.Fatalf("noemail fallback AccountKey = %q, want %q", noEmail.AccountKey, want)
	}
	if noEmail.Name != "Antigravity Work" {
		t.Fatalf("noemail Name = %q, want %q", noEmail.Name, "Antigravity Work")
	}
}

func TestDedupeAgyUsageCollapsesProfileAndRuntimeSources(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	reset := now.Add(3 * time.Hour)
	ultraKey := usagequota.AgyAccountKey("ultra@example.com")
	proKey := usagequota.AgyAccountKey("pro@example.com")

	view := map[string]proto.UsageNodeAccount{
		"runtime:agy:" + ultraKey: {
			UsageAccount: proto.UsageAccount{
				Provider:     agyAgent,
				Name:         "Google AI Ultra",
				Plan:         "Google AI Ultra",
				AccountLabel: "ultra@example.com",
				SampledAt:    now.Add(-2 * time.Minute),
				Windows:      []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 12, ResetsAt: &reset}},
			},
			SourceKey:  "runtime:agy:" + ultraKey,
			AccountKey: ultraKey,
		},
		"agy-profile:ultra": {
			UsageAccount: proto.UsageAccount{
				Provider:     agyAgent,
				Name:         "Antigravity Ultra",
				AccountLabel: "ultra@example.com",
				SampledAt:    now,
				Windows:      []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 15, ResetsAt: &reset}},
			},
			SourceKey:  "agy-profile:ultra",
			AccountKey: ultraKey,
			Launchers:  []string{"agy@ultra"},
		},
		"agy-profile:pro": {
			UsageAccount: proto.UsageAccount{
				Provider:     agyAgent,
				Name:         "Antigravity Pro",
				AccountLabel: "pro@example.com",
				SampledAt:    now,
				Windows:      []proto.UsageWindow{{Label: "7d", WindowMinutes: 10080, UsedPercent: 85, ResetsAt: &reset}},
			},
			SourceKey:  "agy-profile:pro",
			AccountKey: proKey,
			Launchers:  []string{"agy@pro"},
		},
	}

	snap := usagequota.FormatSnapshot(view, now, now)
	if len(snap.Accounts) != 2 {
		t.Fatalf("expected 2 deduplicated AGY accounts, got %d: %+v", len(snap.Accounts), snap.Accounts)
	}
	byKey := map[string]proto.UsageNodeAccount{}
	for _, a := range snap.Accounts {
		byKey[a.AccountKey] = a
	}
	ultra, ok := byKey[ultraKey]
	if !ok {
		t.Fatalf("missing ultra account in %+v", snap.Accounts)
	}
	if ultra.Name != "Google AI Ultra" || ultra.Plan != "Google AI Ultra" || ultra.AccountLabel != "ultra@example.com" {
		t.Fatalf("ultra metadata after collapse = %+v", ultra.UsageAccount)
	}
	if want := []string{"agy", "agy@ultra"}; !reflect.DeepEqual(ultra.Launchers, want) {
		t.Fatalf("ultra merged launchers = %v, want %v", ultra.Launchers, want)
	}
	if ultra.Windows[0].UsedPercent != 15 {
		t.Fatalf("expected newer agy-profile:ultra window (15%%), got %+v", ultra.Windows)
	}
	pro, ok := byKey[proKey]
	if !ok {
		t.Fatalf("missing pro account in %+v", snap.Accounts)
	}
	if pro.Name != "Antigravity Pro" || pro.AccountLabel != "pro@example.com" {
		t.Fatalf("pro metadata = %+v", pro.UsageAccount)
	}
	if want := []string{"agy@pro"}; !reflect.DeepEqual(pro.Launchers, want) {
		t.Fatalf("pro launchers = %v, want %v", pro.Launchers, want)
	}
}
