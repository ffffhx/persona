package devices

import (
	"context"
	"errors"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func uw(label string, minutes int, used float64, resets time.Time) proto.UsageWindow {
	return proto.UsageWindow{Label: label, WindowMinutes: minutes, UsedPercent: used, ResetsAt: &resets}
}

func TestMergeUsageAccountsDedupesTheSameAccountAcrossMachines(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	h5, d7 := now.Add(2*time.Hour), now.Add(3*24*time.Hour)
	other5, other7 := now.Add(4*time.Hour), now.Add(5*24*time.Hour)
	in := []proto.UsageAccount{
		// machine A saw the account a while ago, machine B saw it just now
		{Provider: "codex", Name: "Codex Plus", Plan: "plus", SampledAt: now.Add(-2 * time.Hour), Windows: []proto.UsageWindow{uw("5h", 300, 10, h5), uw("7d", 10080, 20, d7)}},
		{Provider: "codex", Name: "Codex Plus", Plan: "plus", SampledAt: now.Add(-time.Minute), Windows: []proto.UsageWindow{uw("5h", 300, 30, h5), uw("7d", 10080, 25, d7)}},
		// another account: other reset times
		{Provider: "codex", Name: "Codex Plus", Plan: "plus", SampledAt: now.Add(-time.Minute), Windows: []proto.UsageWindow{uw("5h", 300, 5, other5), uw("7d", 10080, 90, other7)}},
		// the same reset second under another provider is not the same account
		{Provider: "claude", Name: "Claude", SampledAt: now.Add(-time.Minute), Windows: []proto.UsageWindow{uw("7d", 10080, 1, d7)}},
	}
	got := mergeUsageAccounts(in, now)
	if len(got) != 3 {
		t.Fatalf("accounts: %+v", got)
	}
	// the most used first
	if got[0].Windows[1].UsedPercent != 90 {
		t.Errorf("first = %+v", got[0])
	}
	var merged *proto.UsageAccount
	for i := range got {
		if got[i].Provider == "codex" && got[i].Windows[0].UsedPercent == 30 {
			merged = &got[i]
		}
	}
	if merged == nil || merged.Windows[1].UsedPercent != 25 || !merged.SampledAt.Equal(now.Add(-time.Minute)) {
		t.Fatalf("the newest sample must win: %+v", got)
	}
	// two accounts with one name are numbered (which one gets the 2 follows their ids, not their numbers)
	names := map[string]bool{}
	for _, a := range got {
		names[a.Name] = true
	}
	if !names["Codex Plus"] || !names["Codex Plus 2"] || !names["Claude"] || len(names) != 3 {
		t.Errorf("names: %v", names)
	}
	for _, a := range got {
		if a.ID == "" || a.Stale {
			t.Errorf("account %+v", a)
		}
	}
}

// A local sample is not a bridge between two different accounts of one gateway (#7324).
func TestMergeUsageAccountsDoesNotBridgeGatewayAccounts(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	resets := now.Add(3 * 24 * time.Hour)
	in := []proto.UsageAccount{
		{Provider: "codex", Name: "Codex Pro", Local: true, Origin: "mac/0", SampledAt: now, Windows: []proto.UsageWindow{uw("7d", 10080, 10, resets)}},
		{Provider: "codex", Name: "Seat A", Ref: "s1:a", Origin: "s1:a", Sources: []string{"Relay"}, SampledAt: now, Windows: []proto.UsageWindow{uw("7d", 10080, 20, resets)}},
		{Provider: "codex", Name: "Seat B", Ref: "s1:b", Origin: "s1:b", Sources: []string{"Relay"}, SampledAt: now, Windows: []proto.UsageWindow{uw("7d", 10080, 30, resets)}},
	}
	got := mergeUsageAccounts(in, now)
	if len(got) != 2 {
		t.Fatalf("two gateway seats merged through a local sample: got %d account(s), want 2: %+v", len(got), got)
	}
	used := map[string]float64{}
	for _, a := range got {
		used[a.Ref] = mostUsed(a)
	}
	if used["s1:a"] != 10 || used["s1:b"] != 30 {
		t.Fatalf("a gateway seat or its usage disappeared: %+v", got)
	}
}

func TestMergeUsageAccountsDropsResetStaleAndOld(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	in := []proto.UsageAccount{
		{Provider: "codex", Name: "reset", SampledAt: now, Windows: []proto.UsageWindow{uw("5h", 300, 99, now.Add(-time.Second))}},
		{Provider: "codex", Name: "old", SampledAt: now.Add(-usageHubMaxAge - time.Hour), Windows: []proto.UsageWindow{uw("7d", 10080, 1, now.Add(time.Hour))}},
		{Provider: "codex", Name: "stale-short", SampledAt: now.Add(-usageHubStaleAfter - time.Minute), Windows: []proto.UsageWindow{uw("5h", 300, 80, now.Add(time.Hour))}},
		{Provider: "codex", Name: "stale-long", SampledAt: now.Add(-usageHubLongWindowStaleAfter - time.Minute), Windows: []proto.UsageWindow{uw("7d", 10080, 80, now.Add(24*time.Hour))}},
		{Provider: "agy", Name: "idle-7d", SampledAt: now.Add(-20 * time.Hour), Windows: []proto.UsageWindow{uw("7d", 10080, 25, now.Add(4*24*time.Hour))}},
		{Provider: "claude", Name: "fresh", SampledAt: now, Windows: []proto.UsageWindow{uw("7d", 10080, 5, now.Add(time.Hour))}},
	}
	got := mergeUsageAccounts(in, now)
	if len(got) != 4 || got[0].Name != "idle-7d" || got[0].Stale || got[1].Name != "fresh" || got[1].Stale || !got[2].Stale || !got[3].Stale {
		t.Fatalf("got %+v", got)
	}
	if got := mergeUsageAccounts(nil, now); got == nil || len(got) != 0 {
		t.Errorf("nothing merges to [] not nil: %#v", got)
	}
}

func TestMergeUsageAccountsWindowRolledOverOnOneMachine(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	oldWeek, week := now.Add(time.Hour), now.Add(7*24*time.Hour)
	in := []proto.UsageAccount{
		{Provider: "codex", Name: "A", SampledAt: now.Add(-3 * time.Hour), Windows: []proto.UsageWindow{uw("7d", 10080, 95, oldWeek)}},
		{Provider: "codex", Name: "A", SampledAt: now.Add(-time.Minute), Windows: []proto.UsageWindow{uw("7d", 10080, 2, week)}},
	}
	// different reset times: two accounts as far as the data says, both live
	if got := mergeUsageAccounts(in, now); len(got) != 2 {
		t.Errorf("got %+v", got)
	}
}

func TestUsagePollAsksOnlineMachinesAndRemembersTheirLastAnswer(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	var asked atomic.Int32
	win := []proto.UsageWindow{uw("7d", 10080, 12, now.Add(time.Hour))}
	var fail atomic.Bool
	on := usageSource{id: "m1", online: true, ask: func(context.Context) (proto.UsageSnapshot, error) {
		asked.Add(1)
		if fail.Load() {
			return proto.UsageSnapshot{}, errors.New("unknown method")
		}
		return proto.UsageSnapshot{Enabled: true, Accounts: []proto.UsageAccount{{Provider: "codex", Name: "Codex", SampledAt: now, Windows: win}}}, nil
	}}
	off := usageSource{id: "m2", online: false, ask: func(context.Context) (proto.UsageSnapshot, error) {
		t.Error("an offline machine is not asked")
		return proto.UsageSnapshot{}, nil
	}}
	var u usageWindowsHub
	got := u.poll(context.Background(), []usageSource{on, off}, now)
	if len(got) != 1 || asked.Load() != 1 {
		t.Fatalf("got %+v asked %d", got, asked.Load())
	}
	// within the fresh time: no second call
	u.poll(context.Background(), []usageSource{on, off}, now.Add(time.Second))
	if asked.Load() != 1 {
		t.Errorf("asked again within %v", usageHubFresh)
	}
	// later, the machine fails (an older node): its last answer stays
	fail.Store(true)
	got = u.poll(context.Background(), []usageSource{on, off}, now.Add(usageHubFresh+time.Second))
	if len(got) != 1 {
		t.Errorf("last answer lost: %+v", got)
	}
	// a machine taken out of hub.json is forgotten
	got = u.poll(context.Background(), nil, now.Add(2*usageHubFresh+2*time.Second))
	if len(got) != 0 {
		t.Errorf("removed machine kept: %+v", got)
	}
}

func TestUsagePollForgetsAMachineThatTurnedItOff(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	enabled := true
	src := usageSource{id: "m1", online: true, ask: func(context.Context) (proto.UsageSnapshot, error) {
		if !enabled {
			return proto.UsageSnapshot{Enabled: false}, nil
		}
		return proto.UsageSnapshot{Enabled: true, Accounts: []proto.UsageAccount{{Provider: "claude", Name: "Claude", SampledAt: now, Windows: []proto.UsageWindow{uw("5h", 300, 1, now.Add(time.Hour))}}}}, nil
	}}
	var u usageWindowsHub
	if got := u.poll(context.Background(), []usageSource{src}, now); len(got) != 1 {
		t.Fatalf("got %+v", got)
	}
	enabled = false
	if got := u.poll(context.Background(), []usageSource{src}, now.Add(usageHubFresh+time.Second)); len(got) != 0 {
		t.Errorf("off machine still shown: %+v", got)
	}
}

func TestMachineUsageWindowsSwitch(t *testing.T) {
	off := false
	if !(&Machine{}).usageWindows() || (&Machine{cfg: MachineConfig{UsageWindows: &off}}).usageWindows() {
		t.Error("usage_windows: unset is on, false is off")
	}
}

// #3794: a model's own allowance running out does not make the account the fullest; the plan windows decide the order.
func TestMergeUsageAccountsOrdersByThePlanWindows(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	fable := uw("7d", 10080, 100, now.Add(3*24*time.Hour))
	fable.Model = "fable"
	modelOnly := uw("7d", 10080, 70, now.Add(6*24*time.Hour))
	modelOnly.Model = "argon"
	in := []proto.UsageAccount{
		{Provider: "claude", Name: "A", SampledAt: now, Ref: "gw:a", Windows: []proto.UsageWindow{uw("5h", 300, 10, now.Add(time.Hour)), fable}},
		{Provider: "claude", Name: "B", SampledAt: now, Ref: "gw:b", Windows: []proto.UsageWindow{uw("5h", 300, 60, now.Add(2*time.Hour))}},
		// no plan window at all: its model window is what there is
		{Provider: "gemini", Name: "C", SampledAt: now, Ref: "gw:c", Windows: []proto.UsageWindow{modelOnly}},
	}
	got := mergeUsageAccounts(in, now)
	var names []string
	for _, a := range got {
		names = append(names, a.Name)
	}
	if len(names) != 3 || names[0] != "C" || names[1] != "B" || names[2] != "A" {
		t.Fatalf("order = %v, want [C B A]", names)
	}
}

// Each account says when it turns stale (#1905): a client that keeps the answer while refreshes fail judges it itself,
// with the threshold of where the newest sample came from (a computer's 30 minutes, a gateway's 6 hours).
func TestMergeUsageAccountsSaysWhenEachTurnsStale(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	week := now.Add(3 * 24 * time.Hour)
	in := []proto.UsageAccount{
		{Provider: "codex", Name: "machine-short", SampledAt: now.Add(-10 * time.Minute), Local: true, Windows: []proto.UsageWindow{uw("5h", 300, 10, now.Add(2*time.Hour)), uw("7d", 10080, 10, week)}},
		{Provider: "codex", Name: "machine-7d", SampledAt: now.Add(-20 * time.Hour), Local: true, Windows: []proto.UsageWindow{uw("7d", 10080, 15, week.Add(2*time.Hour))}},
		{Provider: "claude", Name: "gateway", SampledAt: now.Add(-time.Hour), Sources: []string{"Relay"}, Windows: []proto.UsageWindow{uw("7d", 10080, 20, week.Add(time.Hour))}},
		{Provider: "kimi", Name: "flagged", SampledAt: now, Sources: []string{"Relay"}, Stale: true, Windows: []proto.UsageWindow{uw("7d", 10080, 30, week)}},
	}
	got := map[string]proto.UsageAccount{}
	for _, a := range mergeUsageAccounts(in, now) {
		got[a.Name] = a
	}
	for name, want := range map[string]time.Time{
		"machine-short": now.Add(-10 * time.Minute).Add(usageHubStaleAfter),
		"machine-7d":    now.Add(-20 * time.Hour).Add(usageHubLongWindowStaleAfter),
		"gateway":       now.Add(-time.Hour).Add(usageGatewayStaleAfter),
		"flagged":       now.Add(usageGatewayStaleAfter),
	} {
		a := got[name]
		if a.StaleAt == nil || !a.StaleAt.Equal(want) {
			t.Errorf("%s: stale_at %v, want %v", name, a.StaleAt, want)
		}
	}
	if got["machine-short"].Stale || got["machine-7d"].Stale || got["gateway"].Stale || !got["flagged"].Stale {
		t.Errorf("stale now: %+v", got)
	}
}

// An account read on computers names them (#1907): a phone or another computer cannot tell "this computer" apart from
// the device in hand. The same account on two computers names both; a node's own say is not taken, a rename is.
func TestUsagePollNamesTheComputersThatReadAnAccount(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	week := now.Add(3 * 24 * time.Hour)
	machine := func(id, name string, used float64) usageSource {
		return usageSource{id: id, name: name, online: true, ask: func(context.Context) (proto.UsageSnapshot, error) {
			return proto.UsageSnapshot{Enabled: true, Accounts: []proto.UsageAccount{{Provider: "codex", Name: "Codex Pro", SampledAt: now,
				Machines: []string{"what the node says"}, Windows: []proto.UsageWindow{uw("7d", 10080, used, week)}}}}, nil
		}}
	}
	var u usageWindowsHub
	u.gateways = func(time.Time) []proto.UsageAccount {
		return []proto.UsageAccount{{Provider: "claude", Name: "seat", SampledAt: now, Sources: []string{"Relay"}, Windows: []proto.UsageWindow{uw("7d", 10080, 1, week)}}}
	}
	got := u.poll(context.Background(), []usageSource{machine("m2", "Studio", 10), machine("m1", "", 20)}, now)
	if len(got) != 2 {
		t.Fatalf("got %+v", got)
	}
	for _, a := range got {
		switch a.Provider {
		case "codex": // one account on two computers; one without a name goes by its id
			if !a.Local || !slices.Equal(a.Machines, []string{"Studio", "m1"}) {
				t.Errorf("codex: %+v", a)
			}
		case "claude":
			if a.Local || a.Machines != nil {
				t.Errorf("a gateway-only account names no computer: %+v", a)
			}
		}
	}
	got = u.poll(context.Background(), []usageSource{machine("m2", "Mac Studio", 10), machine("m1", "", 20)}, now.Add(usageHubFresh+time.Second))
	for _, a := range got {
		if a.Provider == "codex" && !slices.Equal(a.Machines, []string{"Mac Studio", "m1"}) {
			t.Errorf("renamed: %+v", a)
		}
	}
}

// Every account in the answer has its own id (#1904): the clients use it as a row key, and same-name numbering follows
// it. Two accounts of one gateway, and accounts with no reset time, used to share one.
func TestMergeUsageAccountsGivesEveryAccountItsOwnID(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	noReset := func(used float64) []proto.UsageWindow {
		return []proto.UsageWindow{{Label: "7d", WindowMinutes: 10080, UsedPercent: used}}
	}
	same := now.Add(3 * 24 * time.Hour)
	in := []proto.UsageAccount{
		// two seats of one gateway without a reset time, and two with the same one
		{Provider: "codex", Name: "Seat A", SampledAt: now, Ref: "s1:a", Origin: "s1:a", Sources: []string{"Relay"}, Windows: noReset(10)},
		{Provider: "codex", Name: "Seat B", SampledAt: now, Ref: "s1:b", Origin: "s1:b", Sources: []string{"Relay"}, Windows: noReset(20)},
		{Provider: "codex", Name: "Seat C", SampledAt: now, Ref: "s1:c", Origin: "s1:c", Sources: []string{"Relay"}, Windows: []proto.UsageWindow{uw("7d", 10080, 30, same)}},
		{Provider: "codex", Name: "Seat D", SampledAt: now, Ref: "s1:d", Origin: "s1:d", Sources: []string{"Relay"}, Windows: []proto.UsageWindow{uw("7d", 10080, 40, same)}},
		// a gateway account without an id of its own
		{Provider: "codex", Name: "Pooled", SampledAt: now, Origin: "s2#0", Sources: []string{"Pool"}, Windows: noReset(50)},
		// two computers, each signed in to a different Codex account, neither with a reset time; and two Codex homes on one
		{Provider: "codex", Name: "Codex Pro", SampledAt: now, Local: true, Origin: "mac/0", Windows: noReset(60)},
		{Provider: "codex", Name: "Codex Pro", SampledAt: now, Local: true, Origin: "linux/0", Windows: noReset(70)},
		{Provider: "codex", Name: "Codex Pro", SampledAt: now, Local: true, Origin: "linux/1", Windows: noReset(80)},
		// only per-model windows that reset together: nothing but the suffix tells them apart
		{Provider: "claude", Name: "Fable seat", SampledAt: now, Local: true, Origin: "mac/1", Windows: []proto.UsageWindow{{Label: "7d", WindowMinutes: 10080, UsedPercent: 5, ResetsAt: &same, Model: "Fable"}}},
		{Provider: "claude", Name: "Fable seat", SampledAt: now, Local: true, Origin: "mac/2", Windows: []proto.UsageWindow{{Label: "7d", WindowMinutes: 10080, UsedPercent: 6, ResetsAt: &same, Model: "Fable"}}},
	}
	got := mergeUsageAccounts(in, now)
	if len(got) != len(in) {
		t.Fatalf("accounts merged that are not one: %d of %d: %+v", len(got), len(in), got)
	}
	ids := map[string]string{}
	for _, a := range got {
		if prev, dup := ids[a.ID]; dup {
			t.Errorf("%q and %q share the id %s", prev, a.Name, a.ID)
		}
		ids[a.ID] = a.Name
	}

	// The same answer in another order (the machines come from a map) gives the same ids and the same names to the same accounts.
	byOrigin := func(out []proto.UsageAccount) map[string]string {
		m := map[string]string{}
		for _, a := range out {
			m[a.Origin] = a.ID + " " + a.Name
		}
		return m
	}
	want := byOrigin(got)
	for range 20 {
		shuffled := slices.Clone(in)
		rand.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
		if again := byOrigin(mergeUsageAccounts(shuffled, now)); !maps.Equal(again, want) {
			t.Fatalf("order changed ids or names:\n%v\n%v", again, want)
		}
	}

	// and the numbers moving does not move the id
	later := slices.Clone(in)
	for i := range later {
		later[i].Windows = slices.Clone(later[i].Windows)
		later[i].Windows[0].UsedPercent += 1
		later[i].SampledAt = now.Add(time.Minute)
	}
	if again := byOrigin(mergeUsageAccounts(later, now.Add(time.Minute))); !maps.Equal(again, want) {
		t.Errorf("new numbers changed ids:\n%v\n%v", again, want)
	}
}

// Where a machine's samples were read is kept for the ids: two computers on two Codex accounts with no reset time
// stay two rows with their own ids, whichever answers first.
func TestUsagePollKeepsTwoMachinesAccountsApart(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	machine := func(id string, used float64) usageSource {
		return usageSource{id: id, online: true, ask: func(context.Context) (proto.UsageSnapshot, error) {
			return proto.UsageSnapshot{Enabled: true, Accounts: []proto.UsageAccount{{Provider: "codex", Name: "Codex Pro", SampledAt: now,
				Windows: []proto.UsageWindow{{Label: "7d", WindowMinutes: 10080, UsedPercent: used}}}}}, nil
		}}
	}
	var u usageWindowsHub
	got := u.poll(context.Background(), []usageSource{machine("mac", 10), machine("linux", 20)}, now)
	if len(got) != 2 || got[0].ID == got[1].ID || got[0].Name == got[1].Name {
		t.Fatalf("got %+v", got)
	}
}

func TestReadAgyQuotaBalancesAndMerge(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	home := t.TempDir()
	snapDir := filepath.Join(home, "extensions", "data", "agyquota")
	if err := os.MkdirAll(snapDir, 0o700); err != nil {
		t.Fatal(err)
	}
	resets := now.Add(5 * 24 * time.Hour)
	payload := `{"version":1,"machines":{"hk22pr246r":{"machine_id":"hk22pr246r","machine_name":"HK22PR246R","reported_at":"` + now.UTC().Format(time.RFC3339) + `","balances":[{"id":"deepseek","provider":"claude","name":"DeepSeek","plan":"按量余额","available":true,"currency":"CNY","total":"66.37","granted":"0.00","topped_up":"66.37","updated_at":"` + now.UTC().Format(time.RFC3339) + `"}],"codex_accounts":[{"id":"codex-local","provider":"codex","name":"Codex Prolite","plan":"prolite","updated_at":"` + now.UTC().Format(time.RFC3339) + `","windows":[{"label":"7d","minutes":10080,"used":6,"resets_at":"` + resets.UTC().Format(time.RFC3339) + `"}]}]}}}`
	if err := os.WriteFile(filepath.Join(snapDir, "snapshot.json"), []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	extra := readAgyQuotaBalances(home, now)
	if len(extra) != 2 {
		t.Fatalf("unexpected extras: %+v", extra)
	}
	// An older rollout sample for the same Codex account must merge with the fresher active probe and take the fresh values.
	merged := mergeUsageAccounts(append([]proto.UsageAccount{
		{Provider: "codex", Name: "Codex Prolite", Plan: "prolite", SampledAt: now.Add(-23 * time.Hour), Local: true, Windows: []proto.UsageWindow{uw("7d", 10080, 5, resets)}},
	}, extra...), now)
	if len(merged) != 2 {
		t.Fatalf("expected 2 merged accounts (deduped Codex + DeepSeek), got %+v", merged)
	}
	if merged[0].Name != "Codex Prolite" || merged[0].Stale || merged[0].Windows[0].UsedPercent != 6 || !merged[0].SampledAt.Equal(now) {
		t.Fatalf("expected fresh merged Codex Prolite with used=6%%, got %+v", merged[0])
	}
	if merged[1].Name != "DeepSeek" || merged[1].Balance == nil || merged[1].ID == "" {
		t.Fatalf("unexpected DeepSeek entry: %+v", merged[1])
	}
}

func TestReporterProbeSurvivesSnapshotAndMerge(t *testing.T) {
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	snapDir := filepath.Join(dir, "extensions", "data", "agyquota")
	if err := os.MkdirAll(snapDir, 0700); err != nil {
		t.Fatal(err)
	}
	payload := `{"machines":{"mac":{"reported_at":"2026-11-28T10:00:00Z","missed_sleep_at":"2026-11-28T09:38:00Z","accounts":[
		{"id":"pro","name":"Pro","updated_at":"2026-11-28T09:55:00Z","windows":[{"minutes":10080,"used":12,"resets_at":"2026-12-01T00:00:00Z"}],"probe":{"at":"2026-11-28T09:55:00Z","refresh_seconds":300}},
		{"id":"ultra","name":"Ultra","updated_at":"2026-11-28T08:00:00Z","probe":{"at":"2026-11-28T09:58:00Z","reason":"invalid_grant","refresh_seconds":300}}],
		"balances":[{"id":"deepseek","name":"DeepSeek","probe":{"at":"2026-11-28T09:59:00Z","reason":"timeout","refresh_seconds":300}}]}}}`
	if err := os.WriteFile(filepath.Join(snapDir, "snapshot.json"), []byte(payload), 0600); err != nil {
		t.Fatal(err)
	}
	got := mergeUsageAccounts(readAgyQuotaBalances(dir, now), now)
	if len(got) != 3 {
		t.Fatal(got)
	}
	for _, a := range got {
		if a.Probe == nil || a.Probe.At == nil {
			t.Fatal(a)
		}
		switch a.Name {
		case "AGY Pro":
			if a.Stale || !a.StaleAt.Equal(now.Add(30*time.Minute)) || a.Probe.Reason != "" || a.Probe.MissedSleepAt != nil {
				t.Fatal(a)
			}
		case "AGY Ultra":
			if !a.Stale || a.Probe.Reason != "invalid_grant" || !a.Probe.At.After(a.SampledAt) || a.Probe.MissedSleepAt == nil || a.Probe.MissedSleepAt.Minute() != 38 {
				t.Fatal(a)
			}
		case "DeepSeek":
			if a.Stale || !a.SampledAt.IsZero() || a.Balance != nil || a.Probe.Reason != "unknown_stage" || a.Probe.MissedSleepAt == nil || a.Probe.MissedSleepAt.Minute() != 38 {
				t.Fatal(a)
			}
		default:
			t.Fatal(a)
		}
	}
}

func TestReporterWindowFreshnessAndMissingSampleTimes(t *testing.T) {
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	const payload = `{"machines":{"mac":{"reported_at":"2026-11-28T10:00:00Z",
	"accounts":[{"id":"ultra","name":"Ultra","updated_at":"2026-11-28T10:00:00Z","probe":{"at":"2026-11-28T10:00:00Z","refresh_seconds":300},"windows":[{"minutes":300,"sampled_at":"2026-11-28T08:00:00Z"},{"minutes":10080,"sampled_at":"2026-11-28T10:00:00Z"}]}],
	"codex_accounts":[{"id":"codex","name":"Codex","probe":{"at":"2026-11-28T09:58:00Z","reason":"timeout","refresh_seconds":60}},{"id":"legacy","name":"Legacy","windows":[{"minutes":300,"used":30}]}],
	"balances":[{"id":"deepseek","total":"10","name":"DeepSeek"}]}}}`
	dir := t.TempDir()
	path := filepath.Join(dir, "extensions", "data", "agyquota")
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "snapshot.json"), []byte(payload), 0600); err != nil {
		t.Fatal(err)
	}
	merged := mergeUsageAccounts(readAgyQuotaBalances(dir, now), now)
	if len(merged) != 4 {
		t.Fatalf("lost legacy or failed account: %+v", merged)
	}
	for _, a := range merged {
		switch a.Name {
		case "AGY Ultra":
			if len(a.Windows) != 2 || a.Windows[0].StaleAt == nil || !a.Windows[0].StaleAt.Equal(now.Add(-85*time.Minute)) ||
				a.Windows[1].StaleAt == nil || !a.Windows[1].StaleAt.Equal(now.Add(35*time.Minute)) {
				t.Fatal(a)
			}
		case "Codex":
			if a.Probe == nil || a.Probe.Reason != "timeout" || !a.SampledAt.IsZero() || accountStaleAfter(a, false) != 35*time.Minute {
				t.Fatal(a)
			}
		case "DeepSeek", "Legacy":
			if !a.SampledAt.IsZero() || a.Probe.At != nil || a.StaleAt != nil {
				t.Fatal(a)
			}
		default:
			t.Fatal(a)
		}
	}
}

func TestOldNodeEchoCannotRefreshAnOlderReporterWindow(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	old := now.Add(-time.Hour)
	reset := now.Add(time.Hour)
	w := uw("5h", 300, 10, reset)
	echo := local("agy", "AGY Pro", now, w)
	report := local("agy", "AGY Pro", now, w)
	report.Windows[0].SampledAt = &old
	report.Probe = &proto.UsageProbe{RefreshSeconds: 300, At: &now}
	for _, pair := range [][]proto.UsageAccount{{echo, report}, {report, echo}} {
		merged := mergeUsageAccounts(pair, now)
		if len(merged) != 1 || !merged[0].Windows[0].StaleAt.Equal(old.Add(35*time.Minute)) {
			t.Fatalf("%+v", merged)
		}
	}
}

func TestReporterRetentionUsesSampleBeforeProbeOrHeartbeat(t *testing.T) {
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	const payload = `{"machines":{"mac":{"reported_at":"2026-11-28T10:00:00Z",
		"balances":[
			{"name":"old legacy","total":"9","updated_at":"2026-10-29T10:00:00Z"},
			{"name":"old with recent failure","total":"8","updated_at":"2026-10-29T10:00:00Z","probe":{"at":"2026-11-28T09:59:00Z","reason":"timeout"}},
			{"name":"three day boundary","total":"7","updated_at":"2026-11-25T10:00:00Z"},
			{"name":"recent failure","probe":{"at":"2026-11-28T09:58:00Z","reason":"network"}},
			{"name":"old failure","probe":{"at":"2026-10-29T10:00:00Z","reason":"timeout"}},
			{"name":"undated legacy","total":"6"}
		]}}}`
	dir := t.TempDir()
	path := filepath.Join(dir, "extensions", "data", "agyquota")
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "snapshot.json"), []byte(payload), 0600); err != nil {
		t.Fatal(err)
	}
	at := func(tick time.Time) []proto.UsageAccount {
		return mergeUsageAccounts(readAgyQuotaBalances(dir, tick), tick)
	}
	got := at(now)
	if len(got) != 3 {
		t.Fatalf("unexpected retained accounts: %+v", got)
	}
	for _, a := range got {
		switch a.Name {
		case "recent failure", "undated legacy":
			if !a.SampledAt.IsZero() {
				t.Fatal(a)
			}
		case "three day boundary":
		default:
			t.Fatal(a.Name)
		}
	}
	if got := at(now.Add(time.Second)); len(got) != 2 {
		t.Fatal(got)
	}
	if got := at(now.Add(usageHubMaxAge + time.Second)); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestReporterHalfHourScheduleRetainsExhaustedWeeklyWindow(t *testing.T) {
	sampled := time.Date(2026, 11, 29, 13, 9, 0, 0, time.UTC)
	window := uw("7d", 10080, 100, sampled.Add(24*time.Hour))
	for _, schedule := range []int{0, 1800, 3600} {
		account := local("codex", "Codex", sampled, window)
		account.Probe = &proto.UsageProbe{At: &sampled, RefreshSeconds: 300, ScheduleSeconds: schedule}
		interval := time.Duration(max(1800, schedule)) * time.Second
		for _, age := range []time.Duration{29*time.Minute + 59*time.Second, interval, interval + 5*time.Minute, interval + 5*time.Minute + time.Second} {
			got := mergeUsageAccounts([]proto.UsageAccount{account}, sampled.Add(age))[0]
			deadline := sampled.Add(interval + 5*time.Minute)
			if got.Stale != (age > interval+5*time.Minute) || !got.StaleAt.Equal(deadline) || !got.Windows[0].StaleAt.Equal(deadline) || got.Windows[0].UsedPercent != 100 {
				t.Fatalf("schedule=%d age=%v: %+v", schedule, age, got)
			}
		}
	}
}

func TestMissedSleepHiddenOnceNewerSampleArrives(t *testing.T) {
	now := time.Date(2026, 12, 10, 3, 10, 0, 0, time.UTC)
	dir := t.TempDir()
	path := filepath.Join(dir, "extensions", "data", "agyquota")
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	// 02:54Z == 10:54 +08:00; 03:08Z == 11:08 +08:00; 02:24Z == 10:24 +08:00.
	const payload = `{"machines":{"mac":{"reported_at":"2026-12-10T03:08:05Z","missed_sleep_at":"2026-12-10T02:54:11Z",
		"accounts":[
			{"id":"pro","name":"Pro","updated_at":"2026-12-10T03:08:00Z","windows":[{"minutes":10080,"used":0,"resets_at":"2026-12-17T03:08:02Z"}],"probe":{"at":"2026-12-10T03:08:00Z","refresh_seconds":900}},
			{"id":"ultra","name":"Ultra","updated_at":"2026-12-10T02:24:00Z","windows":[{"minutes":10080,"used":12,"resets_at":"2026-12-14T03:49:22Z"}],"probe":{"at":"2026-12-10T02:24:00Z","refresh_seconds":900}}
		],
		"codex_accounts":[
			{"id":"codex-local","name":"Codex Prolite","updated_at":"2026-12-10T02:54:11Z","windows":[{"minutes":10080,"used":77,"resets_at":"2026-12-10T07:40:43Z"}],"probe":{"at":"2026-12-10T02:54:11Z","refresh_seconds":300}}
		],
		"balances":[
			{"id":"deepseek","name":"DeepSeek","total":"59.05","currency":"CNY","available":true,"updated_at":"2026-12-10T03:08:00Z","probe":{"at":"2026-12-10T03:08:00Z","refresh_seconds":1800}}
		]}}}`
	if err := os.WriteFile(filepath.Join(path, "snapshot.json"), []byte(payload), 0600); err != nil {
		t.Fatal(err)
	}
	got := mergeUsageAccounts(readAgyQuotaBalances(dir, now), now)
	if len(got) != 4 {
		t.Fatalf("expected 4 accounts, got %+v", got)
	}
	for _, a := range got {
		switch a.Name {
		case "AGY Pro", "Codex Prolite", "DeepSeek":
			if a.Probe == nil || a.Probe.MissedSleepAt != nil {
				t.Fatalf("%s sampled at %s should not retain missed_sleep_at: %+v", a.Name, a.SampledAt, a.Probe)
			}
		case "AGY Ultra":
			if a.Probe == nil || a.Probe.MissedSleepAt == nil || a.Probe.MissedSleepAt.Minute() != 54 {
				t.Fatalf("AGY Ultra still at 10:24 should retain 10:54 missed_sleep_at: %+v", a.Probe)
			}
		default:
			t.Fatalf("unexpected account: %+v", a)
		}
	}

	// Merging a newer node sample with an older reporter snapshot clears the stale missed_sleep_at without mutating the input probe.
	missed := time.Date(2026, 12, 10, 2, 54, 11, 0, time.UTC)
	olderAt := time.Date(2026, 12, 10, 2, 24, 0, 0, time.UTC)
	newerAt := time.Date(2026, 12, 10, 3, 8, 5, 0, time.UTC)
	reset := time.Date(2026, 12, 10, 7, 40, 43, 0, time.UTC)
	w := uw("7d", 10080, 77, reset)
	staleReport := local("codex", "Codex Prolite", olderAt, w)
	staleReport.Probe = &proto.UsageProbe{At: &olderAt, RefreshSeconds: 300, MissedSleepAt: &missed}
	freshNode := local("codex", "Codex Prolite", newerAt, w)
	merged := mergeUsageAccounts([]proto.UsageAccount{staleReport, freshNode}, now)
	if len(merged) != 1 || merged[0].Probe == nil || merged[0].Probe.MissedSleepAt != nil {
		t.Fatalf("merged newer sample should clear stale missed_sleep_at: %+v", merged)
	}
	if staleReport.Probe.MissedSleepAt == nil {
		t.Fatalf("mergeUsageAccounts mutated caller's Probe pointer")
	}
}
