package devices

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Subscription rate-limit windows across machines (#2432, docs/server/usage-windows.md). Every node reads its agents'
// local files and answers usage.windows; the manager, which connects the machines (docs/server/machines.md "Who connects to computers"), asks
// the ones that are online (at most every usageHubFresh), remembers each machine's last answer, and merges them into
// one list per account: the same account on two computers shows once, with the newest numbers. Nothing here is
// stored: a restarted manager asks again, and an offline machine's last answer is only kept in memory until it is
// older than usageHubMaxAge. Moved from the hub as it was; the hub relays the route (devicewire.UsageRoutes).

const (
	usageHubFresh                = 30 * time.Second // the merged answer stands this long for every app reading it
	usageHubAsk                  = 8 * time.Second  // per machine
	usageHubStaleAfter           = 30 * time.Minute // short-window / active-poll samples older than this turn stale
	usageHubLongWindowStaleAfter = 48 * time.Hour   // passive long-window-only (e.g. 7d) samples only update on use
	usageHubMaxAge               = 3 * 24 * time.Hour
)

// usageSource is a machine as the aggregator sees it.
type usageSource struct {
	id     string
	name   string // what the computer is called now ("" for its id)
	online bool
	ask    func(ctx context.Context) (proto.UsageSnapshot, error)
}

type usageAnswer struct {
	accounts []proto.UsageAccount
	at       time.Time // when the node answered (the manager's clock)
}

type usageWindowsHub struct {
	reporterID    string
	reporterUntil time.Time
	refreshMu     sync.Mutex
	published     string
	mu            sync.Mutex
	byMachine     map[string]usageAnswer
	merged        []proto.UsageAccount
	at            time.Time
	loading       chan struct{} // closed when the poll in flight is done
	// gateways gives the samples of the account-pool gateways (usagegateways.go, #2595); nil: none.
	gateways func(now time.Time) []proto.UsageAccount
	// extra adds non-secret balance snapshots reported by local extensions (e.g. agyquota DeepSeek balance).
	extra func(now time.Time) []proto.UsageAccount
}

// invalidate drops the merged list so that the next read builds it again (a gateway answered or was edited).
func (u *usageWindowsHub) invalidate() {
	u.mu.Lock()
	u.at = time.Time{}
	u.mu.Unlock()
}

// usageSources are the machines whose node may be asked: the off switch in hub.json is honoured here as well as by
// the node, so a machine that is off is not even called.
func (d *Devices) usageSources() []usageSource {
	var out []usageSource
	for _, m := range d.machinesNow() {
		if !m.usageWindows() {
			continue
		}
		m.mu.Lock()
		online := m.online
		m.mu.Unlock()
		out = append(out, usageSource{id: m.cfg.ID, name: m.name(), online: online, ask: func(ctx context.Context) (proto.UsageSnapshot, error) {
			var snap proto.UsageSnapshot
			err := m.call(ctx, "usage.windows", map[string]any{}, &snap)
			return snap, err
		}})
	}
	return out
}

// poll asks the online machines (in parallel) and returns the merged accounts. Concurrent callers share one poll.
func (u *usageWindowsHub) poll(ctx context.Context, sources []usageSource, now time.Time) []proto.UsageAccount {
	u.mu.Lock()
	if u.merged != nil && !u.at.IsZero() && now.Sub(u.at) < usageHubFresh {
		out := u.merged
		u.mu.Unlock()
		return out
	}
	if wait := u.loading; wait != nil { // someone is asking already: take their answer
		u.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
		}
		u.mu.Lock()
		out := u.merged
		u.mu.Unlock()
		return out
	}
	done := make(chan struct{})
	u.loading = done
	u.mu.Unlock()

	answers := make([]*usageAnswer, len(sources))
	var wg sync.WaitGroup
	for i, s := range sources {
		if !s.online {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, cancel := context.WithTimeout(context.WithoutCancel(ctx), usageHubAsk)
			defer cancel()
			snap, err := s.ask(c)
			if err != nil { // an older node does not know usage.windows; a failed call keeps the last answer
				return
			}
			if !snap.Enabled {
				answers[i] = &usageAnswer{} // the node is off: forget what it said
				return
			}
			answers[i] = &usageAnswer{accounts: snap.Accounts, at: now}
		}()
	}
	wg.Wait()

	u.mu.Lock()
	defer u.mu.Unlock()
	if u.byMachine == nil {
		u.byMachine = map[string]usageAnswer{}
	}
	known := map[string]string{} // id: name
	for i, s := range sources {
		known[s.id] = cmp.Or(s.name, s.id)
		if a := answers[i]; a != nil {
			if a.at.IsZero() {
				delete(u.byMachine, s.id)
			} else {
				u.byMachine[s.id] = *a
			}
		}
	}
	var all []proto.UsageAccount
	for id, a := range u.byMachine {
		name, ok := known[id]
		if !ok || now.Sub(a.at) > usageHubMaxAge { // a machine taken out of hub.json, or one gone for days
			delete(u.byMachine, id)
			continue
		}
		for n, acct := range a.accounts { // a node answers its accounts in a fixed order (sorted by where it read them)
			// what a node says of where it came from is not taken: it is this machine, by the name it has now
			acct.Local, acct.Machines, acct.Sources, acct.Problem, acct.Ref = true, []string{name}, nil, "", ""
			acct.Origin = id + "/" + strconv.Itoa(n)
			all = append(all, acct)
		}
	}
	if u.gateways != nil {
		all = append(all, u.gateways(now)...)
	}
	if u.extra != nil {
		all = append(all, u.extra(now)...)
	}
	u.merged, u.at = mergeUsageAccounts(all, now), now
	u.loading = nil
	close(done)
	return u.merged
}

// mergeUsageAccounts makes one account of the samples that are the same account, drops what has run out and orders
// the result for the sidebar.
//
// Two samples are the same account when they are of one provider and share a window: the same length that resets
// at the same second (a window's reset time is the account's, wherever it was read: on a machine or at a gateway).
// A per-model window never counts for this, and two accounts of one gateway (different refs) are never one. Their
// windows are then taken per length (and model) from the newest sample, so a machine that was idle since the 5-hour
// window rolled over does not bring the old one back. Windows that have reset by now are dropped (their number is
// the last period's) and an account with none left is not listed. Older than usageHubMaxAge is dropped; older than
// usageHubStaleAfter (a gateway's: usageGatewayStaleAfter, or what it reported itself) is marked stale. The account
// is named by a gateway when one knows it (a name somebody gave it), and says where it was seen (Local and Machines, Sources).
// The most used account comes first, stale ones last; two accounts with one name are numbered by their id.
func mergeUsageAccounts(in []proto.UsageAccount, now time.Time) []proto.UsageAccount {
	var live []proto.UsageAccount
	for _, a := range in {
		// A failed probe or heartbeat cannot extend the life of a known sample.
		at := a.SampledAt
		if at.IsZero() && a.Probe != nil && a.Probe.At != nil {
			at = *a.Probe.At
		}
		if at.IsZero() {
			if a.RetainUntil == nil || now.After(*a.RetainUntil) {
				continue
			}
		} else if now.Sub(at) > usageHubMaxAge {
			continue
		}
		var wins []proto.UsageWindow
		for _, w := range a.Windows {
			if w.ResetsAt != nil && !w.ResetsAt.After(now) {
				continue
			}
			wins = append(wins, w)
		}
		if len(wins) == 0 && a.Balance == nil && a.Probe == nil {
			continue
		}
		a.Windows = wins
		live = append(live, a)
	}

	// union-find over the samples
	parent := make([]int, len(live))
	for i := range parent {
		parent[i] = i
	}
	var find func(i int) int
	find = func(i int) int {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}
	type key struct {
		provider string
		minutes  int
		resets   int64
	}
	seen := map[key]int{}
	// A component can grow through several samples. Checking only the first-seen sample lets a local sample bridge two
	// different accounts of one gateway, so carry every component's refs and reject any conflict before joining it.
	refs := make(map[int][]string, len(live))
	for i, a := range live {
		if a.Ref != "" {
			refs[i] = []string{a.Ref}
		}
	}
	for i, a := range live {
		for _, w := range a.Windows {
			if w.ResetsAt == nil || w.Model != "" {
				continue
			}
			k := key{a.Provider, w.WindowMinutes, w.ResetsAt.Unix()}
			j, ok := seen[k]
			if !ok {
				seen[k] = i
				continue
			}
			left, right := find(i), find(j)
			if left == right {
				continue
			}
			conflict := false
			for _, a := range refs[left] {
				for _, b := range refs[right] {
					if sameSourceOtherAccount(a, b) {
						conflict = true
					}
				}
			}
			if conflict {
				continue
			}
			parent[left] = right
			refs[right] = append(refs[right], refs[left]...)
			delete(refs, left)
		}
	}
	groups := map[int][]proto.UsageAccount{}
	var order []int
	for i, a := range live {
		r := find(i)
		if _, ok := groups[r]; !ok {
			order = append(order, r)
		}
		groups[r] = append(groups[r], a)
	}

	out := []proto.UsageAccount{} // never nil: nil means "not asked yet" to poll
	for _, r := range order {
		members := groups[r]
		sort.SliceStable(members, func(i, j int) bool { return members[i].SampledAt.After(members[j].SampledAt) })
		newest := members[0]
		acct := proto.UsageAccount{Provider: newest.Provider, Name: newest.Name, Plan: newest.Plan, Balance: newest.Balance, RetainUntil: newest.RetainUntil, SampledAt: newest.SampledAt, Problem: newest.Problem}
		// A gateway's name is one somebody gave the account; the machines only know "Codex Pro".
		naming := -1
		for i, m := range members {
			if len(m.Sources) > 0 && !m.Local {
				naming = i
				break
			}
		}
		if naming >= 0 {
			acct.Name, acct.Plan = members[naming].Name, members[naming].Plan
		}
		type slot struct {
			minutes int
			model   string
		}
		// Old nodes can relay the same reporter snapshot without per-window times.
		// Reuse the explicit observation for that exact account sample and slot.
		type observation struct {
			slot
			accountAt int64
		}
		explicit := map[observation]time.Time{}
		for _, m := range members {
			for _, w := range m.Windows {
				if w.SampledAt != nil {
					k := observation{slot{w.WindowMinutes, w.Model}, m.SampledAt.UnixMilli()}
					if w.SampledAt.After(explicit[k]) {
						explicit[k] = *w.SampledAt
					}
				}
			}
		}
		bySlot := map[slot]proto.UsageWindow{}
		windowTimes := map[slot]time.Time{}
		var sources, machines []string
		for _, m := range members {
			if p := m.Probe; p != nil && (acct.Probe == nil || p.At != nil && (acct.Probe.At == nil || p.At.After(*acct.Probe.At))) {
				acct.Probe = p
			}
			if acct.Plan == "" && m.Plan != "" { // the newest sample that knows the plan names the account
				acct.Plan = m.Plan
				if naming < 0 {
					acct.Name = m.Name
				}
			}
			acct.Local = acct.Local || m.Local
			sources = append(sources, m.Sources...)
			machines = append(machines, m.Machines...)
			for _, w := range m.Windows {
				k := slot{w.WindowMinutes, w.Model}
				at := m.SampledAt
				if w.SampledAt != nil {
					at = *w.SampledAt
				} else if known, ok := explicit[observation{k, m.SampledAt.UnixMilli()}]; ok {
					at = known
				}
				prev, exists := windowTimes[k]
				if !exists || at.After(prev) || at.Equal(prev) && w.SampledAt != nil && bySlot[k].SampledAt == nil {
					windowTimes[k] = at
					bySlot[k] = w
				}
			}
		}
		for k, w := range bySlot {
			if at := windowTimes[k]; !at.IsZero() && now.Sub(at) > usageHubMaxAge {
				continue
			}
			if acct.Probe != nil {
				at := windowTimes[k]
				if !at.IsZero() {
					w.SampledAt = &at
					deadline := at.Add(accountStaleAfter(acct, false))
					w.StaleAt = &deadline
				}
			}
			acct.Windows = append(acct.Windows, w)
		}
		if acct.Windows == nil {
			acct.Windows = []proto.UsageWindow{}
		}
		sort.Slice(acct.Windows, func(i, j int) bool {
			a, b := acct.Windows[i], acct.Windows[j]
			if a.WindowMinutes != b.WindowMinutes {
				return a.WindowMinutes < b.WindowMinutes
			}
			return a.Model < b.Model
		})
		acct.Sources, acct.Machines = uniqueSorted(sources), uniqueSorted(machines)
		acct.Ref, acct.Origin = firstOf(members, func(m proto.UsageAccount) string { return m.Ref }), firstOf(members, func(m proto.UsageAccount) string { return m.Origin })
		if acct.Probe != nil && acct.Probe.MissedSleepAt != nil && !missedSleepActive(acct.SampledAt, acct.Probe.MissedSleepAt) {
			p := *acct.Probe
			p.MissedSleepAt = nil
			acct.Probe = &p
		}
		acct.ID = usageAccountID(acct)
		gateway := len(newest.Sources) > 0 && !newest.Local
		after := accountStaleAfter(acct, gateway)
		// stale now (a gateway may say so itself), and when it will be if nothing newer comes (#1905)
		acct.Stale = gateway && newest.Stale
		if !acct.SampledAt.IsZero() {
			staleAt := acct.SampledAt.Add(after)
			acct.StaleAt = &staleAt
			acct.Stale = acct.Stale || now.After(staleAt) || acct.Probe == nil && now.Equal(staleAt)
		}
		out = append(out, acct)
	}

	// Whatever still shares an id (two accounts with only per-model windows that reset together) is numbered in the
	// order of where it was read, so that every id is a row of its own in the clients' lists (#1904).
	sort.Slice(out, func(i, j int) bool {
		if out[i].ID != out[j].ID {
			return out[i].ID < out[j].ID
		}
		return out[i].Origin < out[j].Origin
	})
	ids := map[string]int{}
	for i := range out {
		ids[out[i].ID]++
		if n := ids[out[i].ID]; n > 1 {
			out[i].ID = fmt.Sprintf("%s-%d", out[i].ID, n)
		}
	}
	// two accounts with one name: "Codex Pro", "Codex Pro 2", numbered by id so that it does not change with the numbers
	count := map[string]int{}
	for i := range out {
		count[out[i].Name]++
		if n := count[out[i].Name]; n > 1 {
			out[i].Name = fmt.Sprintf("%s %d", out[i].Name, n)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Stale != out[j].Stale {
			return !out[i].Stale
		}
		if a, b := mostUsed(out[i]), mostUsed(out[j]); a != b {
			return a > b
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// sameSourceOtherAccount: both refs name an account of one gateway ("<source id>:<account id>") and they are not the
// same account. A gateway knows its accounts apart, whatever their reset times look like.
func sameSourceOtherAccount(a, b string) bool {
	sa, _, okA := strings.Cut(a, ":")
	sb, _, okB := strings.Cut(b, ":")
	return okA && okB && sa == sb && a != b
}

// mostUsed is the used percentage of the account's fullest plan window: a per-model allowance that ran out is not the
// account running out, so model windows only count when the account has no plan window (as the clients' fullest).
func mostUsed(a proto.UsageAccount) float64 {
	if len(a.Windows) == 0 {
		return -1
	}
	var plan, model float64
	hasPlan := false
	for _, w := range a.Windows {
		if w.Model == "" {
			plan, hasPlan = max(plan, w.UsedPercent), true
		} else {
			model = max(model, w.UsedPercent)
		}
	}
	if hasPlan {
		return plan
	}
	return model
}

// firstOf is the smallest non-empty value of field among the samples of one account ("" when none has one).
func firstOf(members []proto.UsageAccount, field func(proto.UsageAccount) string) string {
	first := ""
	for _, m := range members {
		if v := field(m); v != "" && (first == "" || v < first) {
			first = v
		}
	}
	return first
}

// usageAccountID is stable while the account's longest window is: it names the window by length and reset time, which
// only change when that window rolls over (a week), not with every number. That tells apart accounts with a reset time
// (two sharing one are one account), but not two accounts of one gateway, which are never one, nor accounts without a
// reset time: the gateway's account id (its Ref) and, without a reset time, where it was read (its Origin) go in too
// (#1904). Both stay in the hash: neither a gateway's account id nor a machine's is sent out.
func usageAccountID(a proto.UsageAccount) string {
	if len(a.Windows) == 0 {
		key := fmt.Sprintf("%s|balance|%s|%s", a.Provider, a.Name, cmp.Or(a.Ref, a.Origin))
		sum := sha256.Sum256([]byte(key))
		return a.Provider + "-" + hex.EncodeToString(sum[:4])
	}
	w := a.Windows[len(a.Windows)-1]
	for i := len(a.Windows) - 1; i >= 0; i-- { // the longest window of the plan itself, not of one model
		if a.Windows[i].Model == "" {
			w = a.Windows[i]
			break
		}
	}
	var resets int64
	if w.ResetsAt != nil {
		resets = w.ResetsAt.Unix()
	}
	key := fmt.Sprintf("%s|%d|%d", a.Provider, w.WindowMinutes, resets)
	switch {
	case a.Ref != "":
		key += "|" + a.Ref
	case w.ResetsAt == nil:
		key += "|" + a.Origin
	}
	sum := sha256.Sum256([]byte(key))
	return a.Provider + "-" + hex.EncodeToString(sum[:4])
}

// accountStaleAfter picks a window-appropriate stale threshold. Short windows (<24h) and active balance polls stay at
// usageHubStaleAfter (30m); passive local accounts whose only live windows are >=24h (e.g. 7d weekly-only after the 5h
// window reset or Codex weekly-only) use usageHubLongWindowStaleAfter (48h) so idle accounts are not flagged expired
// after 30 minutes while their 7-day window still has days remaining.
func accountStaleAfter(acct proto.UsageAccount, gateway bool) time.Duration {
	if acct.Probe != nil {
		interval := 1800 // Legacy snapshots report the provider cache interval, not launchd's schedule.
		if acct.Probe.ScheduleSeconds >= 60 && acct.Probe.ScheduleSeconds <= 86400 {
			interval = acct.Probe.ScheduleSeconds
		}
		if acct.Probe.RefreshSeconds >= 60 && acct.Probe.RefreshSeconds <= 86400 {
			interval = max(interval, acct.Probe.RefreshSeconds)
		}
		return time.Duration(interval)*time.Second + 5*time.Minute
	}
	if gateway {
		return usageGatewayStaleAfter
	}
	if len(acct.Windows) == 0 {
		return usageHubStaleAfter
	}
	for _, w := range acct.Windows {
		if w.WindowMinutes > 0 && w.WindowMinutes < 24*60 {
			return usageHubStaleAfter
		}
	}
	return usageHubLongWindowStaleAfter
}

type reportedWindows struct {
	ID        string    `json:"id"`
	Provider  string    `json:"provider"`
	Name      string    `json:"name"`
	Plan      string    `json:"plan"`
	UpdatedAt time.Time `json:"updated_at"`
	Windows   []struct {
		Label     string     `json:"label"`
		Minutes   int        `json:"minutes"`
		Used      float64    `json:"used"`
		SampledAt *time.Time `json:"sampled_at"`
		ResetsAt  *time.Time `json:"resets_at"`
	} `json:"windows"`
	Probe *proto.UsageProbe `json:"probe,omitempty"`
}

// readAgyQuotaBalances adds the extension’s AGY windows, balance reports and Codex samples to usage.windows.
func readAgyQuotaBalances(personaHome string, now time.Time) []proto.UsageAccount {
	if strings.TrimSpace(personaHome) == "" {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(personaHome, "extensions", "data", "agyquota", "snapshot.json"))
	if err != nil {
		return nil
	}
	var snap struct {
		Machines map[string]struct {
			MachineID     string     `json:"machine_id"`
			MachineName   string     `json:"machine_name"`
			ReportedAt    time.Time  `json:"reported_at"`
			MissedSleepAt *time.Time `json:"missed_sleep_at"`
			Balances      []struct {
				Probe     *proto.UsageProbe `json:"probe,omitempty"`
				ID        string            `json:"id"`
				Provider  string            `json:"provider"`
				Name      string            `json:"name"`
				Plan      string            `json:"plan"`
				Available bool              `json:"available"`
				Currency  string            `json:"currency"`
				Total     string            `json:"total"`
				Granted   string            `json:"granted"`
				ToppedUp  string            `json:"topped_up"`
				UpdatedAt time.Time         `json:"updated_at"`
			} `json:"balances"`
			Accounts      []reportedWindows `json:"accounts"`
			CodexAccounts []reportedWindows `json:"codex_accounts"`
		} `json:"machines"`
	}
	if json.Unmarshal(data, &snap) != nil {
		return nil
	}
	var out []proto.UsageAccount
	for mid, m := range snap.Machines {
		start := len(out)
		machineName := cmp.Or(strings.TrimSpace(m.MachineName), strings.TrimSpace(m.MachineID), mid)
		for idx, b := range m.Balances {
			total := strings.TrimSpace(b.Total)
			if total == "" && b.Probe == nil {
				continue
			}
			sampled := b.UpdatedAt

			provider := cmp.Or(strings.TrimSpace(b.Provider), "claude")
			name := cmp.Or(strings.TrimSpace(b.Name), strings.TrimSpace(b.ID), "Balance")
			probe := reporterProbe(b.Probe)
			if b.ID == "deepseek" {
				if strings.HasPrefix(name, "DeepSeek · 该档案采样失败 · ") { // i18n-ignore: match the reporter’s original failure prefix
					name = "DeepSeek"
				}
				if probe.Reason == "timeout" {
					probe.Reason = "unknown_stage"
				}
			}
			account := proto.UsageAccount{
				Probe:     probe,
				Provider:  provider,
				Name:      name,
				Plan:      strings.TrimSpace(b.Plan),
				Windows:   []proto.UsageWindow{},
				SampledAt: sampled.UTC(),
				Local:     true,
				Machines:  []string{machineName},
				Origin:    fmt.Sprintf("agyquota:%s/%s/%d", mid, cmp.Or(b.ID, name), idx),
			}
			if total != "" {
				account.Balance = &proto.UsageBalance{
					Available: b.Available,
					Currency:  strings.ToUpper(strings.TrimSpace(b.Currency)),
					Total:     total,
					Granted:   strings.TrimSpace(b.Granted),
					ToppedUp:  strings.TrimSpace(b.ToppedUp),
				}
			}
			out = append(out, account)
		}
		for idx, c := range m.CodexAccounts {
			sampled := c.UpdatedAt

			wins := c.liveWindows(now)
			if len(wins) == 0 && c.Probe == nil {
				continue
			}
			name := cmp.Or(strings.TrimSpace(c.Name), "Codex")
			out = append(out, proto.UsageAccount{
				Probe: reporterProbe(c.Probe), Provider: cmp.Or(strings.TrimSpace(c.Provider), "codex"), Name: name, Plan: strings.TrimSpace(c.Plan),
				SampledAt: sampled.UTC(), Windows: wins, Local: true, Machines: []string{machineName},
				Origin: fmt.Sprintf("agyquota-codex:%s/%s/%d", mid, cmp.Or(c.ID, name), idx),
			})
		}
		for _, c := range m.Accounts {
			if len(c.Windows) == 0 && c.UpdatedAt.IsZero() && c.Probe == nil {
				continue
			}
			ref := "agyquota/" + mid + ":" + c.ID
			out = append(out, proto.UsageAccount{
				Provider: "agy", Name: "AGY " + cmp.Or(c.Name, c.ID), SampledAt: c.UpdatedAt.UTC(),
				Windows: c.liveWindows(now), Local: true, Machines: []string{machineName},
				Probe: reporterProbe(c.Probe), Origin: ref, Ref: ref,
			})
		}
		// Without either clock, bound display by this snapshot's arrival, without
		// reporting the arrival as a successful probe or sample.
		until := m.ReportedAt.Add(usageHubMaxAge)
		for i := start; i < len(out); i++ {
			a := &out[i]
			if !strings.HasPrefix(a.Probe.Reason, "agy_protection") && !strings.HasPrefix(a.Probe.Reason, "agy_profile_") && missedSleepActive(a.SampledAt, m.MissedSleepAt) {
				a.Probe.MissedSleepAt = m.MissedSleepAt
			}
			if a.SampledAt.IsZero() && a.Probe.At == nil {
				a.RetainUntil = &until
			}
		}
	}
	return out
}

// missedSleepActive reports whether a missed-sleep timestamp is still newer than
// the account's latest successful sample.
func missedSleepActive(sampledAt time.Time, missed *time.Time) bool {
	if missed == nil || missed.IsZero() {
		return false
	}
	return sampledAt.IsZero() || missed.After(sampledAt)
}

func (c reportedWindows) liveWindows(now time.Time) []proto.UsageWindow {
	var wins []proto.UsageWindow
	for _, w := range c.Windows {
		if w.Minutes <= 0 || w.Used < 0 || w.Used > 100 || w.ResetsAt != nil && !w.ResetsAt.After(now) {
			continue
		}
		wins = append(wins, proto.UsageWindow{Label: cmp.Or(strings.TrimSpace(w.Label), proto.WindowLabel(w.Minutes)), WindowMinutes: w.Minutes, UsedPercent: w.Used, ResetsAt: w.ResetsAt, SampledAt: w.SampledAt})
	}
	return wins
}

// The reporter used a five-minute refresh before it recorded individual attempts.
func reporterProbe(p *proto.UsageProbe) *proto.UsageProbe {
	if p == nil {
		return &proto.UsageProbe{RefreshSeconds: 300}
	}
	return p
}

// usageWindowRoutes: GET /api/v1/usage/windows, the accounts' windows for the sidebar's usage bars. Read-only, from
// local files on the machines (docs/server/usage-windows.md); an empty list when no machine has any.
// (#2432: its own block so that merges with the other route blocks stay additive.)
func (d *Devices) usageWindowRoutes(api *http.ServeMux) {
	api.HandleFunc("GET /api/v1/usage/refresh", d.usageRefresh)
	api.HandleFunc("POST /api/v1/usage/refresh", d.usageRefresh)
	api.HandleFunc("GET /api/v1/usage/windows", func(w http.ResponseWriter, r *http.Request) {
		now := time.Now()
		accounts := d.usageWin.poll(r.Context(), d.usageSources(), now)
		if accounts == nil {
			accounts = []proto.UsageAccount{}
		}
		writeJSON(w, map[string]any{"accounts": accounts, "checked_at": now.UTC()})
	})
}

// Prefer an already-running reporter to an idle Mac, including when another
// device starts polling midway through the round. Pin uncertain starts until
// the node's worker deadline so a lost acknowledgement cannot fan out.
func (d *Devices) usageRefresh(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), usageHubAsk)
	defer cancel()
	u := &d.usageWin
	u.refreshMu.Lock()
	defer u.refreshMu.Unlock()
	var selected *Machine
	reporters := 0
	round := proto.UsageRound{Status: "unavailable"}
	reserved := time.Now().Before(u.reporterUntil)
	for _, m := range d.machinesNow() {
		m.mu.Lock()
		online := m.online && m.info.OS == "darwin"
		m.mu.Unlock()
		if !online || !m.usageWindows() {
			continue
		}
		var state proto.UsageRound
		if err := m.call(ctx, "usage.refresh.status", struct{}{}, &state); err != nil || state.Status == "unavailable" {
			continue
		}
		reporters++
		if state.Status == "running" {
			if round.Status != "running" || m.cfg.ID == u.reporterID {
				selected, round = m, state
			}
			continue
		}
		if round.Status == "running" {
			continue
		}
		if reserved && m.cfg.ID != u.reporterID {
			continue
		}
		if selected == nil || state.FinishedAt.After(round.FinishedAt) {
			selected, round = m, state
		}
	}
	if ctx.Err() != nil {
		http.Error(w, "REPORTER_STATUS_TIMEOUT", http.StatusServiceUnavailable)
		return
	}
	// One card triggers one reporter. With several independent schedulers and
	// no active round, a status read cannot reserve their future automatic starts.
	// Fail closed instead of guessing which machine owns this card.
	if r.Method == http.MethodPost && reporters > 1 && round.Status != "running" {
		writeJSON(w, map[string]any{"round": proto.UsageRound{Status: "failed", Errors: []proto.UsageIssue{{Source: "reporter", Stage: "start", Code: "MULTIPLE_REPORTERS"}}}})
		return
	}
	if selected != nil && r.Method == http.MethodPost && (round.Status != "running" || round.Background && reporters == 1) {
		u.reporterID, u.reporterUntil = selected.cfg.ID, time.Now().Add(100*time.Second)
		if err := selected.call(ctx, "usage.refresh", struct{}{}, &round); err != nil {
			http.Error(w, "REPORTER_UNREACHABLE", http.StatusServiceUnavailable)
			return
		}
	}
	if round.Status == "running" {
		u.reporterID, u.reporterUntil = selected.cfg.ID, time.Now().Add(100*time.Second)
	}
	answer := map[string]any{"round": round}
	if selected != nil && !round.FinishedAt.IsZero() {
		key := selected.cfg.ID + "/" + round.FinishedAt.UTC().Format(time.RFC3339Nano)
		if r.URL.Query().Get("seen") != key {
			// A poll started before the extension's confirmed write must finish
			// before we rebuild the merged sample.
			if u.published != key {
				u.mu.Lock()
				loading := u.loading
				u.at = time.Time{}
				u.mu.Unlock()
				if loading != nil {
					select {
					case <-loading:
					case <-ctx.Done():
						http.Error(w, "USAGE_TIMEOUT", http.StatusServiceUnavailable)
						return
					}
					u.invalidate()
				}
				u.published = key
			}
			answer["accounts"] = u.poll(r.Context(), d.usageSources(), time.Now())
		}
		answer["version"] = key
	}
	writeJSON(w, answer)
}
