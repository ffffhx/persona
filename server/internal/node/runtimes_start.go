package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type agyDispatchKey struct{}

// Capture a custom AGY definition before choosing a runtime. A catalog replacement
// between routing and RPC construction must never turn this request into a Pro default.
func (n *Node) withAgyDispatch(ctx context.Context, name string) context.Context {
	if _, already := agyDispatch(ctx, name); already {
		return ctx
	}
	if name != "" && !proto.IsAgyProfileLauncher(name) {
		if m, ok := n.managedLauncher(name); ok && m.AgentType() == agyAgent {
			return context.WithValue(ctx, agyDispatchKey{}, m)
		}
	}
	return ctx
}

func agyDispatch(ctx context.Context, name string) (proto.ManagedLauncher, bool) {
	m, ok := ctx.Value(agyDispatchKey{}).(proto.ManagedLauncher)
	return m, ok && m.Name == name
}

// agyProfileLauncher identifies names that must use the local profile-aware companion.
func (n *Node) agyProfileLauncher(name string) bool {
	if proto.IsAgyProfileLauncher(name) {
		return true
	}
	m, ok := n.managedLauncher(name)
	return ok && m.AgentType() == agyAgent
}

// Resolve a withheld snapshot only from a pull for that exact catalog revision.
// Hold the catalog lock while checking its identity and copying the result, never across RPC.
func (n *Node) agyDispatchLauncher(ctx context.Context, name string) (proto.ManagedLauncher, error) {
	snap, ok := agyDispatch(ctx, name)
	if !ok {
		snap, ok = n.managedLauncher(name)
	}
	if !ok || snap.AgentType() != agyAgent {
		return proto.ManagedLauncher{}, agyDispatchChanged(name)
	}
	if !snap.Withheld {
		m, exists := n.managedLauncher(name)
		if !exists || m.Withheld || m.AgentType() != agyAgent || m.Rev != snap.Rev || m.Env != snap.Env || m.Model != snap.Model {
			return proto.ManagedLauncher{}, agyDispatchChanged(name)
		}
		return snap, nil
	}
	if snap.Rev == "" {
		return proto.ManagedLauncher{}, agyDispatchChanged(name)
	}
	if err := n.ensureManaged(ctx, name); err != nil {
		return proto.ManagedLauncher{}, err
	}
	n.managed.mu.Lock()
	defer n.managed.mu.Unlock()
	catalog := n.managed.byID[name]
	full := n.managed.full[name]
	if !catalog.Withheld || catalog.Rev != snap.Rev || full.Rev != snap.Rev || full.AgentType() != agyAgent {
		return proto.ManagedLauncher{}, agyDispatchChanged(name)
	}
	return full, nil
}

func agyDispatchChanged(name string) error {
	return workStartRefused("work_launcher_changed", fmt.Sprintf("Antigravity launcher %q changed during dispatch; retry", name))
}

// runtimeOf is the runtime that runs launcher name in a terminal host's start: the one offering it, unless the login
// shell or a launcher kept in Persona has that name. Those run instead, as that host's pickers list them under the
// name (except AGY profile launchers, which always use the local companion): a managed launcher made from a Paseo provider of the same name is started with personad launch, not through
// Paseo. nil when no runtime runs it. Where every start goes to an engine runtime that runs only its own launchers
// (Paseo with caps.same_kind) its provider of that name runs instead, whatever else has it: runtimeOfIn. Engine
// runtimes this machine does not enable never offer launchers (runtimeRegistry.hostOff), so they cannot take a name
// from an enabled runtime.
func (n *Node) runtimeOf(name string) *runtimeConn {
	if proto.IsAgyProfileLauncher(name) {
		return n.runtimes.launcherRuntime(name)
	}
	if m, managed := n.managedLauncher(name); managed {
		if m.AgentType() == agyAgent {
			return n.runtimes.launcherRuntime("agy")
		}
		return nil
	}
	if shellLauncherNames()[name] {
		return nil
	}
	return n.runtimes.launcherRuntime(name)
}

// engineHostOff: runtime is an engine host (Paseo, Cindy) this machine does not enable. Its providers start nothing
// here and are not listed (launchers.list), even while its runtime is connected.
func (n *Node) engineHostOff(runtime string) bool {
	_, engine := engineRuntimes[runtime]
	return engine && !n.hostEnabled(runtime)
}

// startRuntime is the runtime a terminal host's start with launcher name goes to, and the model it starts with when
// the form chose none: runtimeOf, or the runtime's own agy launcher for a managed Antigravity launcher, whatever its
// name. Checks about an agent already in a terminal (a launcher switch) ask here; a new start asks startRuntimeIn.
// nil when the start is not a runtime's.
func (n *Node) startRuntime(name string) (h *runtimeConn, model string) {
	h = n.runtimeOf(name)
	if h != nil && !proto.IsAgyProfileLauncher(name) {
		if m, ok := n.managedLauncher(name); ok && m.AgentType() == agyAgent {
			return h, m.Model
		}
	}
	return h, ""
}

// runtimeStart starts a session in the runtime a start in ctx with the launcher goes to (startRuntimeIn: on a host
// whose engine runtime runs only its own launchers, that runtime for every name it offers); false when none does.
func (n *Node) runtimeStart(ctx context.Context, p runtimeStartParams) (*proto.Session, *proto.StartInstead, error, bool) {
	ctx = n.withAgyDispatch(ctx, p.Launcher)
	h, model := n.startRuntimeIn(ctx, p.Launcher)
	if h == nil {
		return nil, nil, nil, false
	}
	if p.Model == "" {
		p.Model = model
	}
	s, instead, err := n.runtimeStartOn(ctx, h, p)
	return s, instead, err, true
}

// addAgyProfile forwards only HOME from the selected launcher to the local ACP
// companion for starts, models and checks. Only a custom managed name may override the preset.
func (n *Node) addAgyProfile(ctx context.Context, h *runtimeConn, name string, params map[string]any) error {
	if h.id() != agyRuntimeID {
		return nil
	}
	if h.isDaemon() {
		return fmt.Errorf("Antigravity profile starts require a local runtime")
	}
	def, ok := h.launcherNamed(name)
	if !ok || name == "" {
		if d, ok2 := h.launcherNamed("agy-pro"); ok2 {
			def = d
		} else if d, ok2 := h.launcherNamed("agy"); ok2 {
			def = d
		}
	}
	var env struct {
		Home string `json:"HOME"`
	}
	if def.AgyProfileProtocol != 1 || json.Unmarshal(def.Env, &env) != nil || env.Home == "" {
		return fmt.Errorf("the connected Antigravity runtime lacks profile support")
	}
	if name != "" && !proto.IsAgyProfileLauncher(name) {
		m, err := n.agyDispatchLauncher(ctx, name)
		if err != nil {
			return err
		}
		for _, kv := range launcherEnvVars(m.Env) {
			if kv[0] == "HOME" {
				env.Home = proto.ExpandHome(kv[1], n.home)
			}
		}
	}
	if !filepath.IsAbs(env.Home) {
		return fmt.Errorf("Antigravity launcher HOME must be absolute")
	}
	params["env"] = map[string]string{"HOME": filepath.Clean(env.Home)}
	if name != "" {
		params["launcher"] = name
	}
	return nil
}

// Copy the account that actually went on the wire into the failure callback.
func callRuntimeStart(ctx context.Context, h *runtimeConn, params map[string]any, res any) error {
	err := h.peer.Call(ctx, "session.start", params, res)
	var re *rpc.Error
	if h.id() != agyRuntimeID || !errors.As(err, &re) {
		return err
	}
	env, ok := params["env"].(map[string]string)
	if !ok {
		return err
	}
	var data map[string]json.RawMessage
	if len(re.Data) > 0 && json.Unmarshal(re.Data, &data) != nil {
		data = map[string]json.RawMessage{"cause_data": re.Data}
	}
	if data == nil {
		data = map[string]json.RawMessage{}
	}
	data["agy_profile"], _ = json.Marshal(proto.AgyHomeProfile(env["HOME"]))
	out := *re
	out.Data, _ = json.Marshal(data)
	return &out
}

// runtimeStartOn starts a session in runtime h (session.start): the directory, the first message, the launcher picked
// and what the form chose with it (model, permission mode, effort), the kind of agent a launcher it does not have
// starts (agent_type, caps.same_kind), the session to continue. Fields are sent only when set: a runtime that knows
// none of them still starts its own way. Its answer is the session and what it was asked for and does not run with
// (instead: a runtime that runs only its own launchers says it), nil when it runs as asked.
func (n *Node) runtimeStartOn(ctx context.Context, h *runtimeConn, p runtimeStartParams) (*proto.Session, *proto.StartInstead, error) {
	if p.PermissionMode == "plan" {
		// Only a runtime that promises read-only starts (caps.readonly) gets one: without that promise its provider
		// may ignore the mode, or fall back to a writable one.
		h.mu.Lock()
		readonly := h.hello.Caps.Readonly
		h.mu.Unlock()
		if !readonly {
			return nil, nil, readonlyStartUnsupported()
		}
	}
	if p.AgentType != "" && !sameKind(h) {
		p.AgentType = "" // only a runtime that runs a launcher it lacks by its kind is told the kind
	}
	ctx, cancel := context.WithTimeout(ctx, runtimeCallTimeout)
	defer cancel()
	params := map[string]any{"cwd": p.Cwd, "prompt": p.Prompt}
	for k, v := range map[string]string{"launcher": p.Launcher, "model": p.Model, "permission_mode": p.PermissionMode,
		"effort": p.Effort, "workspace_id": p.WorkspaceID, "resume": p.Resume, "session_id": p.SessionID, "agent_type": p.AgentType} {
		if v != "" {
			params[k] = v
		}
	}
	if err := n.addAgyProfile(ctx, h, p.Launcher, params); err != nil {
		return nil, nil, err
	}
	if env, ok := params["env"].(map[string]string); ok && h.id() == agyRuntimeID && proto.AgyHomeProfile(env["HOME"]) == "pro" && runtimeIDRe.MatchString(p.AgyRequestID) {
		params["request_id"] = p.AgyRequestID
	}
	if p.Shell {
		params["shell_launcher"] = true
	}
	if p.OpenElsewhere {
		params["open_elsewhere"] = true
	}
	var res struct {
		Session json.RawMessage     `json:"session"`
		Instead *proto.StartInstead `json:"instead"`
	}
	if err := callRuntimeStart(ctx, h, params, &res); err != nil {
		return nil, nil, err
	}
	var s proto.Session
	var row struct {
		Transcript string `json:"transcript"`
	}
	if len(res.Session) > 0 {
		if err := json.Unmarshal(res.Session, &s); err != nil {
			return nil, nil, fmt.Errorf("%s: the started session: %w", h.label(), err)
		}
		_ = json.Unmarshal(res.Session, &row)
	}
	started, err := n.listStarted(h, s, row.Transcript)
	if err != nil {
		return nil, nil, err
	}
	return started, cleanInstead(res.Instead), nil
}

// listStarted lists a session h just started right away, before the runtime's next runtime.sessions, so the chat
// that opens next finds it. Who answers for it is decided as for any list (recomputeOwners): a runtime that starts
// sessions elsewhere (pi's companion starts them in pi-web) reports them offline, and the one running it, if it has
// listed it already, keeps it. transcript: the Claude transcript the started row names as its conversation (a session
// taken over keeps its own, runtimetranscript.go), taken as a list naming it would be: a watch right after the start
// is the transcript's, and the next list naming it moves nothing (transcriptMoved).
func (n *Node) listStarted(h *runtimeConn, started proto.Session, transcript string) (*proto.Session, error) {
	list := normalizeRuntimeSessions(h, []proto.Session{started})
	if len(list) == 0 {
		return nil, fmt.Errorf("%s started a session without a valid id", h.label())
	}
	s := list[0]
	known := !h.isDaemon() && namesTranscript(s.SessionID, transcript) && n.transcriptPath(transcript) != ""
	b := n.runtimes
	b.mu.Lock()
	h.mu.Lock()
	found := false
	for i := range h.sessions {
		if h.sessions[i].SessionID == s.SessionID {
			h.sessions[i], found = s, true
		}
	}
	if !found {
		h.sessions = append(h.sessions, s)
	}
	if known {
		if h.transcripts == nil {
			h.transcripts = map[string]string{}
		}
		h.transcripts[s.SessionID] = transcript
	}
	h.mu.Unlock()
	b.recomputeOwners()
	if startedHere(s) { // not while it is only starting: a takeover that fails leaves the session this machine's (#8130)
		b.remember(h, s.SessionID, time.Now())
	}
	b.noteStarted(h, s.SessionID, time.Now())
	var tell *runtimeConn // runs it already, and is to hear that the hub started it (runtime.driven)
	if o := b.owner[s.SessionID]; o != nil && o != h {
		o.mu.Lock()
		for _, r := range o.sessions {
			if r.SessionID == s.SessionID {
				s = r // the running one's row: its status, title, agent
				if r.Status != proto.StatusOffline && !o.drivenTold[r.SessionID] {
					if o.drivenTold == nil {
						o.drivenTold = map[string]bool{}
					}
					o.drivenTold[r.SessionID] = true
					tell = o
				}
			}
		}
		o.mu.Unlock()
	}
	b.mu.Unlock()
	if tell != nil && tell.peer != nil {
		_ = tell.peer.Notify("runtime.driven", map[string]any{"session_id": s.SessionID})
	}
	n.publish(n.sessionList(context.Background(), false))
	return &s, nil
}

// noteRuntimeWorking marks h's cached row for id working as soon as session.send succeeds, before the runtime's
// debounced runtime.sessions push arrives, unless the session is currently waiting on a user interaction.
func (n *Node) noteRuntimeWorking(h *runtimeConn, id string) {
	if h == nil || id == "" {
		return
	}
	h.mu.Lock()
	for i := range h.sessions {
		if h.sessions[i].SessionID == id && h.sessions[i].Status != proto.StatusBlocked {
			h.sessions[i].Status = proto.StatusWorking
			h.sessions[i].UpdatedAt = time.Now().UTC()
		}
	}
	h.mu.Unlock()
}
