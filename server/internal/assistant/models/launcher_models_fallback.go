package models

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	verifiedLauncherModelsTTL       = 6 * time.Hour
	eligibilityPeerProbeTimeout     = 10 * time.Second
	eligibilityPeerProbeMaxAttempts = 2
)

type verifiedMachineModelKey struct {
	machine  string
	runtime  string
	launcher string
}

type verifiedLauncherModelKey struct {
	runtime  string
	launcher string
}

type verifiedModelFenceKey struct {
	machine  string
	launcher string
}

type verifiedModelFence struct {
	machineGen uint64
	nameGen    uint64
	scope      string
}

type verifiedLauncherModels struct {
	catalog proto.LauncherModels
	machine string
	scope   string
	at      time.Time
}

type noEligibilityFallbackKey struct{}

var (
	http401Pattern = lazyre.New(`(?i)(?:^|[^0-9])401(?:[^0-9]|$)`)
)

// isLauncherAuthFailureError reports whether err explicitly indicates missing sign-in,
// sign-out, or authentication rejection. Such failures must never be masked and must
// invalidate any verified model catalog cached for the failing machine/launcher.
func isLauncherAuthFailureError(err error) bool {
	if err == nil {
		return false
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		switch strings.ToLower(strings.TrimSpace(re.Code)) {
		case proto.CodeAgyNotLoggedIn,
			proto.CodeClaudeNotLoggedIn,
			proto.CodeCodexNotLoggedIn,
			proto.TurnErrorNotLoggedIn,
			"unauthenticated",
			"unauthorized":
			return true
		}
	}
	text := launcherErrorMatchText(err)
	return containsAuthFailureWords(text)
}

func launcherErrorMatchText(err error) string {
	if err == nil {
		return ""
	}
	text := strings.ToLower(strings.TrimSpace(err.Error()))
	var re *rpc.Error
	if errors.As(err, &re) && re.Message != "" {
		msg := strings.ToLower(strings.TrimSpace(re.Message))
		if !strings.Contains(text, msg) {
			text = text + " " + msg
		}
	}
	return text
}

func containsAuthFailureWords(text string) bool {
	if text == "" {
		return false
	}
	if http401Pattern.MatchString(text) {
		return true
	}
	for _, needle := range []string{
		"unauthenticated",
		"unauthorized",
		"sign-in",
		"sign in",
		"signin",
		"signed out",
		"sign out",
		"not signed in",
		"not logged in",
		"logged out",
		"login required",
		"log-in required",
		"log in required",
		"invalid_grant",
		"invalid credentials",
		"invalid token",
		"authentication required",
		"auth required",
	} {
		if strings.Contains(text, needle) {
			return true
		}
	}
	return false
}

// isLauncherModelsEligibilityRefusal matches regional/account eligibility refusals
// (such as "Eligibility check failed: ... not currently available in your location")
// while explicitly refusing to match auth/sign-out/offline/unknown/timeout failures.
func isLauncherModelsEligibilityRefusal(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, apierr.ErrOffline) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		switch strings.ToLower(strings.TrimSpace(re.Code)) {
		case proto.CodeAgyNotLoggedIn,
			proto.CodeClaudeNotLoggedIn,
			proto.CodeCodexNotLoggedIn,
			proto.TurnErrorNotLoggedIn,
			proto.CodeNodeOutdated,
			"offline",
			"not_found",
			"unauthenticated",
			"unauthorized",
			"permission_denied",
			"bad_request",
			"deadline",
			"timeout":
			return false
		}
	}
	text := launcherErrorMatchText(err)
	if text == "" || containsAuthFailureWords(text) {
		return false
	}
	for _, excluded := range []string{
		"offline",
		"disconnected",
		"not connected",
		"unknown launcher",
		"no such launcher",
		"launcher not found",
		"unknown method",
		"network timeout",
		"context deadline exceeded",
		"context canceled",
	} {
		if strings.Contains(text, excluded) {
			return false
		}
	}
	for _, positive := range []string{
		"eligibility check failed",
		"not eligible",
		"not currently available in your location",
		"not available in your location",
		"not available in your country",
		"not available in your region",
	} {
		if strings.Contains(text, positive) {
			return true
		}
	}
	return false
}

func normalizeLauncherRuntime(launcher, agent string) string {
	if a := strings.ToLower(strings.TrimSpace(agent)); a != "" {
		return a
	}
	if proto.IsAgyAccountLauncher(launcher) {
		return "agy"
	}
	if kind := AssistantKind(launcher); kind != "" {
		return kind
	}
	return "claude"
}

func cloneAgentModel(m proto.AgentModel) proto.AgentModel {
	m.Efforts = slices.Clone(m.Efforts)
	m.EffortOptions = slices.Clone(m.EffortOptions)
	m.ServiceTiers = slices.Clone(m.ServiceTiers)
	m.Aliases = slices.Clone(m.Aliases)
	m.EffortModels = maps.Clone(m.EffortModels)
	if m.Price != nil {
		p := *m.Price
		if p.CacheRead != nil {
			v := *p.CacheRead
			p.CacheRead = &v
		}
		if p.CacheWrite != nil {
			v := *p.CacheWrite
			p.CacheWrite = &v
		}
		if p.CacheWrite1h != nil {
			v := *p.CacheWrite1h
			p.CacheWrite1h = &v
		}
		m.Price = &p
	}
	if m.Orchestrator != nil {
		o := *m.Orchestrator
		m.Orchestrator = &o
	}
	return m
}

func cloneVerifiedLauncherModels(res proto.LauncherModels) (proto.LauncherModels, bool) {
	if len(res.Models) == 0 {
		return proto.LauncherModels{}, false
	}
	copied := make([]proto.AgentModel, 0, len(res.Models))
	for _, m := range res.Models {
		if m.Custom || m.ID == "" {
			continue
		}
		copied = append(copied, cloneAgentModel(m))
	}
	if len(copied) == 0 {
		return proto.LauncherModels{}, false
	}
	out := res
	out.Models = copied
	// Never propagate another machine's local CLI default warning onto a fallback consumer.
	out.LocalDefault = nil
	return out, true
}

func (c *Component) canonicalMachineKey(machine string) string {
	return cmp.Or(c.host.Canonical(machine), machine)
}

func (c *Component) sameMachineID(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if a == b || c.host.SameMachine(a, b) {
		return true
	}
	ca, cb := c.host.Canonical(a), c.host.Canonical(b)
	return ca != "" && cb != "" && ca == cb
}

func (c *Component) captureVerifiedModelFence(machine, name string) verifiedModelFence {
	zshrcScope := c.knownLauncherQuotaScope(machine, name)
	fk := verifiedModelFenceKey{machine: machine, launcher: name}
	st := &c.models
	st.CacheMu.Lock()
	defer st.CacheMu.Unlock()
	return verifiedModelFence{
		machineGen: st.verifiedModelsFence[fk],
		nameGen:    st.verifiedNameFence[name],
		scope:      cmp.Or(st.verifiedLastScope[fk], zshrcScope),
	}
}

func (c *Component) verifiedModelFenceChangedLocked(machine, name string, fence verifiedModelFence) bool {
	st := &c.models
	return st.verifiedModelsFence[verifiedModelFenceKey{machine: machine, launcher: name}] != fence.machineGen ||
		st.verifiedNameFence[name] != fence.nameGen
}

func (c *Component) recordVerifiedLauncherModels(ctx context.Context, machine, name string, res proto.LauncherModels, started time.Time, fence verifiedModelFence) bool {
	if machine == "" || name == "" || proto.IsExternalLauncher(name) {
		return false
	}
	snap, ok := cloneVerifiedLauncherModels(res)
	if !ok {
		return false
	}
	agent := snap.Agent
	if agent == "" {
		if l, managed := c.ManagedNamed(ctx, name); managed {
			agent = l.AgentType()
		}
	}
	runtime := normalizeLauncherRuntime(name, agent)
	if snap.Agent == "" {
		snap.Agent = runtime
	}
	zshrcAfter := c.knownLauncherQuotaScope(machine, name)
	now := time.Now()
	fk := verifiedModelFenceKey{machine: machine, launcher: name}
	st := &c.models
	st.CacheMu.Lock()
	defer st.CacheMu.Unlock()
	if st.modelRowsChanged.After(started) || c.verifiedModelFenceChangedLocked(machine, name, fence) {
		return false
	}
	lastScope := st.verifiedLastScope[fk]
	if lastScope != "" {
		if fence.scope != "" && lastScope != fence.scope {
			return false
		}
	} else if fence.scope != "" && zshrcAfter != "" && zshrcAfter != fence.scope {
		return false
	}
	scope := cmp.Or(lastScope, fence.scope, zshrcAfter)
	if st.verifiedModelsByMachine == nil {
		st.verifiedModelsByMachine = map[verifiedMachineModelKey]verifiedLauncherModels{}
	}
	if st.verifiedModelsByLauncher == nil {
		st.verifiedModelsByLauncher = map[verifiedLauncherModelKey]verifiedLauncherModels{}
	}
	if scope != "" {
		if st.verifiedLastScope == nil {
			st.verifiedLastScope = map[verifiedModelFenceKey]string{}
		}
		st.verifiedLastScope[fk] = scope
	}
	entry := verifiedLauncherModels{catalog: snap, machine: machine, scope: scope, at: now}
	st.verifiedModelsByMachine[verifiedMachineModelKey{machine: machine, runtime: runtime, launcher: name}] = entry
	st.verifiedModelsByLauncher[verifiedLauncherModelKey{runtime: runtime, launcher: name}] = entry
	return true
}

func (c *Component) knownLauncherQuotaScope(machine, name string) string {
	st := &c.models
	st.ZshrcMu.Lock()
	list := st.Zshrc[machine]
	st.ZshrcMu.Unlock()
	if l, ok := launcherNamed(list, name); ok && l.QuotaScope != "" {
		return l.QuotaScope
	}
	return ""
}

func (c *Component) invalidateVerifiedLauncherModelsOnScopeChange(machine string, currentScopes map[string]string) {
	if machine == "" || len(currentScopes) == 0 {
		return
	}
	canon := c.canonicalMachineKey(machine)
	// Gather any distinct machine keys already tracked so alias/canonical IDs are fenced together
	// without holding CacheMu while calling c.sameMachineID.
	st := &c.models
	st.CacheMu.Lock()
	seenMachines := make([]string, 0, 4)
	addSeen := func(id string) {
		if id != "" && !slices.Contains(seenMachines, id) {
			seenMachines = append(seenMachines, id)
		}
	}
	for k := range st.verifiedModelsByMachine {
		addSeen(k.machine)
	}
	for k := range st.verifiedLastScope {
		addSeen(k.machine)
	}
	st.CacheMu.Unlock()

	matchMachines := []string{machine}
	if canon != "" && canon != machine {
		matchMachines = append(matchMachines, canon)
	}
	for _, id := range seenMachines {
		if !slices.Contains(matchMachines, id) && c.sameMachineID(id, machine) {
			matchMachines = append(matchMachines, id)
		}
	}

	var changed []string
	markChanged := func(name string) {
		if !slices.Contains(changed, name) {
			changed = append(changed, name)
		}
	}
	st.CacheMu.Lock()
	if st.verifiedLastScope == nil {
		st.verifiedLastScope = map[verifiedModelFenceKey]string{}
	}
	for name, scope := range currentScopes {
		if name == "" || scope == "" {
			continue
		}
		for _, m := range matchMachines {
			fk := verifiedModelFenceKey{machine: m, launcher: name}
			if prev := st.verifiedLastScope[fk]; prev != "" && prev != scope {
				markChanged(name)
			}
			st.verifiedLastScope[fk] = scope
		}
	}
	for k, e := range st.verifiedModelsByMachine {
		if !slices.Contains(matchMachines, k.machine) {
			continue
		}
		scope, listed := currentScopes[k.launcher]
		if !listed || scope == "" {
			continue
		}
		if e.scope != "" && e.scope != scope {
			markChanged(k.launcher)
		} else if e.scope == "" {
			e.scope = scope
			st.verifiedModelsByMachine[k] = e
		}
	}
	st.CacheMu.Unlock()
	for _, name := range changed {
		for _, m := range matchMachines {
			c.invalidateVerifiedLauncherModels(m, name)
		}
	}
}

// invalidateVerifiedLauncherModels drops cached verified catalogs for (machine, name)
// after logout, auth failure, or account switch and advances the invalidation fence so
// any in-flight RPC that started before this point cannot republish stale models.
func (c *Component) invalidateVerifiedLauncherModels(machine, name string) {
	if name == "" {
		return
	}
	st := &c.models
	st.CacheMu.Lock()
	defer st.CacheMu.Unlock()
	if machine == "" {
		c.invalidateVerifiedLauncherModelsByNameLocked(name)
		return
	}
	if st.verifiedModelsFence == nil {
		st.verifiedModelsFence = map[verifiedModelFenceKey]uint64{}
	}
	st.verifiedModelsFence[verifiedModelFenceKey{machine: machine, launcher: name}]++
	// Drop any per-machine cached rows and model sets for (machine, name) as well.
	for k := range st.RowsAt {
		m, rest, ok := strings.Cut(k, "\x00")
		if !ok {
			continue
		}
		l, _, _ := strings.Cut(rest, "\x00")
		if l == name && m == machine {
			delete(st.RowsAt, k)
			delete(st.Rows, k)
		}
	}
	for k := range st.CacheAt {
		m, rest, ok := strings.Cut(k, "\x00")
		if !ok {
			continue
		}
		l, _, _ := strings.Cut(rest, "\x00")
		if l == name && m == machine {
			delete(st.CacheAt, k)
			delete(st.Have, k)
			delete(st.declared, k)
			delete(st.aliases, k)
			delete(st.defaults, k)
		}
	}
	var affectedRuntimes []string
	for k := range st.verifiedModelsByMachine {
		if k.launcher == name && k.machine == machine {
			affectedRuntimes = append(affectedRuntimes, k.runtime)
			delete(st.verifiedModelsByMachine, k)
		}
	}
	for lk, entry := range st.verifiedModelsByLauncher {
		if lk.launcher != name {
			continue
		}
		if entry.machine == machine || slices.Contains(affectedRuntimes, lk.runtime) && entry.machine == "" {
			delete(st.verifiedModelsByLauncher, lk)
			// Promote the freshest remaining verified entry from another machine, if any.
			var best verifiedLauncherModels
			for mk, me := range st.verifiedModelsByMachine {
				if mk.runtime == lk.runtime && mk.launcher == name && me.at.After(best.at) {
					best = me
				}
			}
			if !best.at.IsZero() {
				st.verifiedModelsByLauncher[lk] = best
			}
		}
	}
}

func (c *Component) invalidateVerifiedLauncherModelsByNameLocked(name string) {
	st := &c.models
	if st.verifiedNameFence == nil {
		st.verifiedNameFence = map[string]uint64{}
	}
	st.verifiedNameFence[name]++
	for k := range st.verifiedModelsByMachine {
		if k.launcher == name {
			delete(st.verifiedModelsByMachine, k)
		}
	}
	for k := range st.verifiedModelsByLauncher {
		if k.launcher == name {
			delete(st.verifiedModelsByLauncher, k)
		}
	}
}

func (c *Component) launcherAuthFailed(ctx context.Context, machine, launcher string) bool {
	h, ok := c.LauncherHealth(ctx, machine, launcher)
	if !ok {
		return false
	}
	now := time.Now()
	if h.State == HealthNotLoggedIn {
		return h.SignedOut(now) || (!h.CheckedAt.IsZero() && now.Sub(h.CheckedAt) < HealthSignedOutTrust)
	}
	if h.State != HealthOK && (h.Kind == ErrKindAuth || h.Kind == ErrKindNotLoggedIn) {
		return h.CheckedAt.IsZero() || now.Sub(h.CheckedAt) < HealthStale
	}
	return false
}

// resolveTargetLauncherRuntime confirms that name exists on the target online machine
// and returns its normalized runtime. Unknown launchers return ("", false) so fallback
// never masks a nonexistent launcher.
func (c *Component) resolveTargetLauncherRuntime(ctx context.Context, machine, name string) (string, bool) {
	if machine == "" || name == "" || proto.IsExternalLauncher(name) {
		return "", false
	}
	if seen, _ := c.ZshrcLaunchersLastSeen(ctx); len(seen) > 0 {
		for _, m := range seen {
			if c.sameMachineID(m.MachineID, machine) {
				if l, ok := launcherNamed(m.Launchers, name); ok {
					return normalizeLauncherRuntime(name, l.Agent), true
				}
			}
		}
	}
	if cfg, ok := c.ConfiguredLauncher(ctx, machine, name); ok {
		return normalizeLauncherRuntime(name, cmp.Or(cfg.AgentType, cfg.Agent)), true
	}
	if canon := c.host.Canonical(machine); canon != "" && canon != machine {
		if cfg, ok := c.ConfiguredLauncher(ctx, canon, name); ok {
			return normalizeLauncherRuntime(name, cmp.Or(cfg.AgentType, cfg.Agent)), true
		}
	}
	if l, managed := c.ManagedNamed(ctx, name); managed && l.Kind != "api" && l.Kind != proto.KindFallback && c.ScopeReason(l, machine) == "" {
		return normalizeLauncherRuntime(name, l.AgentType()), true
	}
	pctx, cancel := context.WithTimeout(WithUnhidden(ctx, name), 5*time.Second)
	defer cancel()
	picker, err := c.PickerLaunchers(pctx, machine)
	if err != nil {
		return "", false
	}
	for _, l := range picker {
		if l.Name == name {
			return normalizeLauncherRuntime(name, cmp.Or(l.AgentType, l.Agent)), true
		}
	}
	return "", false
}

func (c *Component) peerHasLauncherRuntime(ctx context.Context, peerID, name, wantRuntime string, seen []ZshrcLaunchers, allowColdFetch bool) bool {
	peerInventoryKnown := false
	for _, m := range seen {
		if c.sameMachineID(m.MachineID, peerID) {
			if len(m.Launchers) > 0 {
				peerInventoryKnown = true
			}
			if l, ok := launcherNamed(m.Launchers, name); ok {
				return normalizeLauncherRuntime(name, l.Agent) == wantRuntime
			}
		}
	}
	if cfg, ok := c.ConfiguredLauncher(ctx, peerID, name); ok {
		return normalizeLauncherRuntime(name, cmp.Or(cfg.AgentType, cfg.Agent)) == wantRuntime
	}
	if canon := c.host.Canonical(peerID); canon != "" && canon != peerID {
		if cfg, ok := c.ConfiguredLauncher(ctx, canon, name); ok {
			return normalizeLauncherRuntime(name, cmp.Or(cfg.AgentType, cfg.Agent)) == wantRuntime
		}
	}
	if l, managed := c.ManagedNamed(ctx, name); managed && l.Kind != "api" && l.Kind != proto.KindFallback && c.ScopeReason(l, peerID) == "" {
		return normalizeLauncherRuntime(name, l.AgentType()) == wantRuntime
	}
	for _, id := range []string{peerID, c.host.Canonical(peerID)} {
		if id == "" {
			continue
		}
		var listing MachineLauncherListing
		if c.models.LauncherLists.Peek(id, "", c.DeviceConnectedAt(id), &listing) {
			peerInventoryKnown = true
			for _, env := range listing.Launchers {
				if env.Name == name {
					return normalizeLauncherRuntime(name, env.Agent) == wantRuntime
				}
			}
		}
	}
	if allowColdFetch && !peerInventoryKnown {
		pctx, cancel := context.WithTimeout(WithUnhidden(ctx, name), 5*time.Second)
		picker, err := c.PickerLaunchers(pctx, peerID)
		cancel()
		if err == nil {
			for _, l := range picker {
				if l.Name == name {
					return normalizeLauncherRuntime(name, cmp.Or(l.AgentType, l.Agent)) == wantRuntime
				}
			}
		}
	}
	return false
}

func (c *Component) eligibilityFallbackLauncherModels(ctx context.Context, machine, name string, origErr error) (proto.LauncherModels, bool) {
	if ctx.Value(noEligibilityFallbackKey{}) == true {
		return proto.LauncherModels{}, false
	}
	if !isLauncherModelsEligibilityRefusal(origErr) {
		return proto.LauncherModels{}, false
	}
	d, ok := c.host.Device(ctx, machine)
	if !ok || !d.Online {
		return proto.LauncherModels{}, false
	}
	if c.launcherAuthFailed(ctx, machine, name) {
		return proto.LauncherModels{}, false
	}
	runtime, exists := c.resolveTargetLauncherRuntime(ctx, machine, name)
	if !exists || runtime == "" {
		return proto.LauncherModels{}, false
	}

	now := time.Now()
	devices := c.host.DeviceList(ctx)
	var onlinePeers []assistantwire.Device
	for _, peer := range devices {
		if peer.Online && !c.sameMachineID(peer.ID, machine) {
			onlinePeers = append(onlinePeers, peer)
		}
	}

	// Tier 1a: check another online machine's already-verified in-memory catalog on this Hub.
	if fb, peerID, ok := c.verifiedPeerSnapshotFallback(ctx, onlinePeers, runtime, name, now); ok {
		c.host.Logf("launcher models eligibility fallback: machine=%s runtime=%s launcher=%s source=peer_snapshot peer=%s models=%d",
			machine, runtime, name, peerID, len(fb.Models))
		return fb, true
	}

	// Tier 1b: if an online peer advertises the same (runtime, launcher) and is healthy,
	// read its live catalog once (non-recursively) without forcing a CLI refresh.
	if fb, peerID, ok := c.livePeerLauncherModelsFallback(ctx, onlinePeers, runtime, name); ok {
		c.host.Logf("launcher models eligibility fallback: machine=%s runtime=%s launcher=%s source=peer_live peer=%s models=%d",
			machine, runtime, name, peerID, len(fb.Models))
		return fb, true
	}

	// Tier 2: fall back to the Hub's most recently verified in-memory snapshot for (runtime, launcher).
	if fb, recordedBy, ok := c.hubCacheLauncherModelsFallback(ctx, runtime, name, now); ok {
		c.host.Logf("launcher models eligibility fallback: machine=%s runtime=%s launcher=%s source=hub_cache recorded_by=%s models=%d",
			machine, runtime, name, recordedBy, len(fb.Models))
		return fb, true
	}

	return proto.LauncherModels{}, false
}

func (c *Component) verifiedPeerSnapshotFallback(ctx context.Context, onlinePeers []assistantwire.Device, runtime, name string, now time.Time) (proto.LauncherModels, string, bool) {
	if len(onlinePeers) == 0 {
		return proto.LauncherModels{}, "", false
	}
	type peerKey struct {
		peerID string
		canon  string
	}
	peerKeys := make([]peerKey, 0, len(onlinePeers))
	for _, peer := range onlinePeers {
		peerKeys = append(peerKeys, peerKey{peerID: peer.ID, canon: c.canonicalMachineKey(peer.ID)})
	}
	type candidate struct {
		peerID string
		entry  verifiedLauncherModels
	}
	var candidates []candidate
	st := &c.models
	st.CacheMu.Lock()
	for _, pk := range peerKeys {
		for _, id := range []string{pk.canon, pk.peerID} {
			if id == "" {
				continue
			}
			if e, ok := st.verifiedModelsByMachine[verifiedMachineModelKey{machine: id, runtime: runtime, launcher: name}]; ok {
				if !e.at.IsZero() && now.Sub(e.at) < verifiedLauncherModelsTTL {
					candidates = append(candidates, candidate{peerID: pk.peerID, entry: e})
				}
				break
			}
		}
	}
	st.CacheMu.Unlock()
	slices.SortFunc(candidates, func(a, b candidate) int {
		if a.entry.at.After(b.entry.at) {
			return -1
		}
		if b.entry.at.After(a.entry.at) {
			return 1
		}
		return cmp.Compare(a.peerID, b.peerID)
	})
	for _, cand := range candidates {
		if c.launcherAuthFailed(ctx, cand.peerID, name) {
			continue
		}
		if fb, ok := cloneVerifiedLauncherModels(cand.entry.catalog); ok {
			fb.Agent = cmp.Or(fb.Agent, runtime)
			return fb, cand.peerID, true
		}
	}
	return proto.LauncherModels{}, "", false
}

func (c *Component) livePeerLauncherModelsFallback(ctx context.Context, onlinePeers []assistantwire.Device, runtime, name string) (proto.LauncherModels, string, bool) {
	if len(onlinePeers) == 0 {
		return proto.LauncherModels{}, "", false
	}
	seen, _ := c.ZshrcLaunchersLastSeen(ctx)
	attempts := 0
	for _, peer := range onlinePeers {
		if attempts >= eligibilityPeerProbeMaxAttempts {
			break
		}
		if !c.peerHasLauncherRuntime(ctx, peer.ID, name, runtime, seen, true) {
			continue
		}
		if c.launcherAuthFailed(ctx, peer.ID, name) {
			continue
		}
		attempts++
		started := time.Now()
		fence := c.captureVerifiedModelFence(peer.ID, name)
		pctx, cancel := context.WithTimeout(context.WithValue(ctx, noEligibilityFallbackKey{}, true), eligibilityPeerProbeTimeout)
		res, err := c.LauncherModelRows(pctx, peer.ID, name, false)
		cancel()
		if err != nil {
			if isLauncherAuthFailureError(err) {
				c.invalidateVerifiedLauncherModels(peer.ID, name)
			}
			continue
		}
		if res.Agent != "" && !strings.EqualFold(strings.TrimSpace(res.Agent), runtime) {
			continue
		}
		fb, ok := cloneVerifiedLauncherModels(res)
		if !ok {
			continue
		}
		fb.Agent = cmp.Or(fb.Agent, runtime)
		if !c.recordVerifiedLauncherModels(ctx, peer.ID, name, fb, started, fence) {
			continue
		}
		return fb, peer.ID, true
	}
	return proto.LauncherModels{}, "", false
}

func (c *Component) hubCacheLauncherModelsFallback(ctx context.Context, runtime, name string, now time.Time) (proto.LauncherModels, string, bool) {
	st := &c.models
	st.CacheMu.Lock()
	entry, ok := st.verifiedModelsByLauncher[verifiedLauncherModelKey{runtime: runtime, launcher: name}]
	st.CacheMu.Unlock()
	if !ok || entry.at.IsZero() || now.Sub(entry.at) >= verifiedLauncherModelsTTL {
		return proto.LauncherModels{}, "", false
	}
	if entry.machine != "" && c.launcherAuthFailed(ctx, entry.machine, name) {
		c.invalidateVerifiedLauncherModels(entry.machine, name)
		return proto.LauncherModels{}, "", false
	}
	fb, ok := cloneVerifiedLauncherModels(entry.catalog)
	if !ok {
		return proto.LauncherModels{}, "", false
	}
	fb.Agent = cmp.Or(fb.Agent, runtime)
	return fb, entry.machine, true
}
