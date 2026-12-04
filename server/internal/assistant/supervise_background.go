package assistant

import (
	"context"
	"errors"
	"maps"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// The background supervisor (#4927, docs/assistant/unified-entry.md "Background supervisor"). One built-in assistant
// conversation follows up every supervised task no leader supervises, so the main conversation stays free for the
// owner: the supervision messages the main conversation got for a task's own signals go to it (digestTo), and it
// reviews the tasks with task_review as a leader does. It is made on first use on the assistant's machine, stays
// listed (keptSessions), is no leader (not in assistant.leaders, no direction, no slot of the 20) and cannot be
// archived. On by default; assistant.main_supervises_own_tasks turns it off, and signals raised from then on go to the
// main conversation again.
//
// Nothing is written on the tasks for it: a task's ledger keeps the main conversation as its supervisor and the task's
// origin stays where it was planned. So task cards, the dock, receipts, the to-do events and the direction tree (tasks
// without a leader sit under Persona) are what they were, the main conversation's own right to review is the rule it
// always had, a switch of the setting moves every open task at once, and a background supervisor that is gone leaves
// no task naming a conversation that does not exist. Who gets a task's signals is decided when they are sent
// (ownSupervisor), and what the background supervisor may do to a task follows the same rule (backgroundSupervises).
//
// Each of its rounds starts from its first turn, with only that round's facts and tools (#7315, supervise_round.go),
// unless assistant.background_supervisor_keeps_context is on.

// purposeSupervise is the model purpose the background supervisor runs under; it inherits the main chat's.
const purposeSupervise = "assistant.supervise"

// backgroundGrace is how long after its start the background supervisor counts as there without its machine listing
// it yet; backgroundRetry how long after a start that failed the next one is tried (its tasks' signals go to the main
// conversation meanwhile).
var backgroundGrace, backgroundRetry = 2 * time.Minute, 10 * time.Minute

// envResidentBackgroundSupervisor is the emergency rollback opt-in env toggle for the decommissioned resident
// background supervisor LLM session. Unset / false by default.
const envResidentBackgroundSupervisor = "PERSONA_RESIDENT_BACKGROUND_SUPERVISOR"

// errBackgroundSupervisorDisabled is returned when a caller tries to start or wake the decommissioned resident
// background supervisor LLM session while it is disabled.
var errBackgroundSupervisorDisabled = errors.New("resident background supervisor LLM session is disabled")

// backgroundBook holds the background supervisor's start still: one at a time, and not again right after a failure.
// rounds is what its rounds' answers said (supervise_round.go), under its own lock.
// enabled is an in-process opt-in (used by tests / runtime rollback) that defaults to false (decommissioned).
type backgroundBook struct {
	mu       sync.Mutex
	failedAt time.Time
	rounds   superviseRounds
	enabled  atomic.Bool
}

// residentBackgroundEnabled reports whether the resident background supervisor LLM session has been explicitly
// opted back in (off by default).
func (s *Service) residentBackgroundEnabled() bool {
	if s.background.enabled.Load() {
		return true
	}
	v := strings.TrimSpace(os.Getenv(envResidentBackgroundSupervisor))
	return v == "1" || strings.EqualFold(v, "true")
}

// backgroundOn reports whether the resident background supervisor LLM session is active.
// Off by default (decommissioned); requires an explicit opt-in and still honors noBackground and
// assistant.main_supervises_own_tasks so turning it off takes effect immediately without restart.
func (s *Service) backgroundOn(cfg Settings) bool {
	return !s.noBackground &&
		(cfg.MainSupervisesOwnTasks == nil || !*cfg.MainSupervisesOwnTasks) &&
		s.residentBackgroundEnabled()
}

// An explicit preference also applies while the resident supervisor is disabled.
// Keep the previous routing default for installations without a stored preference.
func (s *Service) mainReviewsTasks(cfg Settings) bool {
	if cfg.MainSupervisesOwnTasks != nil {
		return *cfg.MainSupervisesOwnTasks
	}
	return !s.backgroundOn(cfg)
}

// An opted-in resident supervisor retains its main-chat fallback if it cannot start.
func (s *Service) listRoutineUpdates(cfg Settings) bool {
	return cfg.MainSupervisesOwnTasks != nil && !*cfg.MainSupervisesOwnTasks && !s.backgroundOn(cfg)
}

func (s *Service) mainSupervisesOwnTasks(ctx context.Context) bool {
	return s.mainReviewsTasks(s.settings(ctx))
}

// ownSupervisor returns the conversation that receives signals for tasks with no leader: cfg.Main while the resident
// background supervisor is off (default), or the active background supervisor on the assistant's machine when
// explicitly opted back in.
func (s *Service) ownSupervisor(cfg Settings) string {
	if id := cfg.BackgroundSupervisor; s.backgroundOn(cfg) && id != "" && id != cfg.Main && cfg.BackgroundSupervisorMachineID == cfg.MachineID {
		return id
	}
	return cfg.Main
}

// isBackground: conversation id is the one kept as the background supervisor, on or off. It stays listed, is neither
// archived nor made a leader.
func (s *Service) isBackground(ctx context.Context, id string) bool {
	if id == "" {
		return false
	}
	cfg := s.settings(ctx)
	return id != cfg.Main && cfg.BackgroundSupervisor == id
}

// isDisabledBackground reports whether id is a decommissioned/disabled legacy background supervisor session.
func (s *Service) isDisabledBackground(cfg Settings, id string) bool {
	return id != "" && id == cfg.BackgroundSupervisor && id != cfg.Main && !s.backgroundOn(cfg)
}

// backgroundSupervises: conversation self is the active background supervisor (only while backgroundOn is true) and
// task t is one whose signals it gets: a supervised task whose ledger names no current leader conversation and no task
// leader's agent. Once disabled (including hot disable), a legacy background supervisor immediately loses permission
// to review, cancel, change scope, answer cards, or otherwise mutate tasks.
func (s *Service) backgroundSupervises(ctx context.Context, self string, t Todo) bool {
	if t.Origin == "" || t.Supervision == nil || !s.isBackground(ctx, self) {
		return false
	}
	if !s.backgroundOn(s.settings(ctx)) {
		return false
	}
	sup := t.Supervision.Supervisor
	return !s.isLeader(ctx, sup) && !s.isLeaderRef(sup)
}

// followUpWords tells conversation self, in the answer of the tool that just made an agent its supervised task
// (agent_supervise, agent_send with a task), who follows the task up: the background supervisor for the main
// conversation while it is on, else self, in the words these answers always had.
func (s *Service) followUpWords(ctx context.Context, self string) string {
	if s.backgroundOn(s.settings(ctx)) && s.isMain(ctx, self) {
		return "the background supervisor follows it up: its supervision messages (📋) go there and it reviews the task with " +
			"task_review, so none comes to you for it. You still hear of what it hands to the user, and may review the task " +
			"yourself (task_review)"
	}
	return "you get a supervision message (📋) when it needs you, and close it with task_review"
}

// ensureBackground returns the background supervisor to send to now when explicitly enabled (starting/replacing it if
// needed). While disabled (the default), it never creates or wakes a resident BackgroundSupervisor LLM session, and
// returns any legacy BackgroundSupervisor id as gone so stranded queue entries are rescued to the main conversation.
func (s *Service) ensureBackground(ctx context.Context) (id, gone string) {
	b := &s.background
	b.mu.Lock()
	defer b.mu.Unlock()
	cfg := s.settings(ctx)
	if !s.backgroundOn(cfg) {
		if cfg.BackgroundSupervisor != "" && cfg.BackgroundSupervisor != cfg.Main {
			return "", cfg.BackgroundSupervisor
		}
		return "", ""
	}
	if cfg.Main == "" || cfg.MachineID == "" {
		return "", ""
	}
	if id := s.ownSupervisor(cfg); id != cfg.Main {
		if s.backgroundThere(ctx, cfg, id) {
			if why := s.backgroundOutgrown(ctx, cfg, id); why != "" {
				if next := s.replaceBackground(ctx, cfg, id, why); next != id {
					return next, id
				}
			}
			return id, ""
		}
		s.logf("supervise: the background supervisor %s is gone from %s", short(id), cfg.MachineID)
	}
	if cfg.BackgroundSupervisor != cfg.Main {
		gone = cfg.BackgroundSupervisor
	}
	if !b.failedAt.IsZero() && time.Since(b.failedAt) < backgroundRetry {
		return "", gone
	}
	id, err := s.startBackground(ctx)
	if err != nil {
		b.failedAt = time.Now()
		s.logf("supervise: the background supervisor did not start: %v; its tasks' signals go to the main conversation", err)
		return "", gone
	}
	b.failedAt = time.Time{}
	return id, gone
}

// backgroundLost takes back what was still queued for background supervisor old, which is gone. The signals of the
// supervision message that waited there are returned with their deduplication entries forgotten, so they are told
// again where they go now, and that message is dropped. When the signals are not known (the manager restarted since it
// was queued: supervise.queued is memory only, the deduplication history is not) the message itself moves to
// conversation to, the new background supervisor or the main conversation, as do the other messages that waited
// there: nothing queued is dropped unread. A background supervisor reserved for its replacement (backgroundOutgrown)
// takes messages again from here: it is no longer the background supervisor, and nothing waits for it. dedupMu is
// held.
func (s *Service) backgroundLost(ctx context.Context, old, to, web string) []superviseSignal {
	if old == "" || old == to {
		return nil
	}
	if to == "" {
		// No destination conversation (e.g. Main not set yet): never silently discard queued signals or messages.
		r := &s.relays
		r.mu.Lock()
		delete(r.replacing, old)
		r.mu.Unlock()
		return nil
	}
	b := &s.supervise
	b.mu.Lock()
	lost := b.queued[old]
	b.setQueuedLocked(old, nil)
	b.mu.Unlock()
	moved := 0
	r := &s.relays
	r.mu.Lock()
	if s.relayLocked(ctx) && len(r.st.Queue[old]) > 0 && !r.draining[old] {
		var kept []relayMsg
		for _, msg := range r.st.Queue[old] {
			if msg.Tool == superviseTool && len(lost) > 0 {
				continue // told again from its signals
			}
			if to != "" {
				if msg.Tool == superviseTool {
					msg.Rescued = true // never overwritten by later in-process digest merges (replaceQueuedSupervise)
				}
				r.st.Queue[to] = append(r.st.Queue[to], msg)
				moved++
			} else {
				kept = append(kept, msg)
			}
		}
		if len(kept) > 0 {
			r.st.Queue[old] = kept
		} else {
			delete(r.st.Queue, old)
		}
		s.saveRelayLocked()
	}
	delete(r.replacing, old)
	r.mu.Unlock()
	if moved > 0 {
		s.logf("supervise: %d message(s) queued for the background supervisor %s, which is gone, wait for %s now", moved, short(old), short(to))
		if cfg := s.settings(ctx); cfg.MachineID != "" {
			if c, ok := s.session(ctx, cfg.MachineID, to); ok {
				s.drainRelays(cfg.MachineID, []proto.Session{c})
			}
		}
		s.publish(ctx)
	}
	if len(lost) > 0 {
		s.logf("supervise: %d signal(s) queued for the background supervisor %s, which is gone, are told again", len(lost), short(old))
		s.forgetSupervision(ctx, lost, web)
	}
	return lost
}

// backgroundStranded, from the watch loop: rescues any message still queued for a legacy background supervisor
// from before decommissioning, moving it to the main conversation so nothing waits forever. Never deletes the
// queue while cfg.Main is empty.
func (s *Service) backgroundStranded(ctx context.Context) {
	cfg := s.settings(ctx)
	id := cfg.BackgroundSupervisor
	if id == "" || cfg.Main == "" || id == cfg.Main {
		return
	}
	b := &s.supervise
	b.mu.Lock()
	waiting := len(b.queued[id]) > 0
	b.mu.Unlock()
	if !waiting && s.queuedFor(id) == 0 {
		return
	}
	if s.backgroundOn(cfg) && cfg.BackgroundSupervisorMachineID == cfg.MachineID && s.backgroundThere(ctx, cfg, id) {
		return
	}
	b.dedupMu.Lock()
	defer b.dedupMu.Unlock()
	lost := s.backgroundLost(ctx, id, cfg.Main, s.webBase(ctx))
	if len(lost) == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.init()
	for _, g := range lost {
		if b.sent[g.id()] == g.Key {
			delete(b.sent, g.id())
		}
		if _, newer := b.pending[g.id()]; !newer {
			b.pending[g.id()] = g
		}
	}
	s.retryDigestLocked(s.superviseTimings().urgent)
}

// backgroundThere: background supervisor id is still a conversation of the assistant's machine. One started within
// backgroundGrace is (its machine may not list it yet), and so is one whose machine cannot say now: what is sent to it
// queues until the machine is back. It is gone only when the machine is connected and lists its assistant
// conversations without it. A list with no assistant conversation at all is not that: the manager answers session.get
// and sessions.list from what the node last listed, which is empty from a manager's start until the node has
// connected and listed, and calling it gone then would replace a background supervisor that is still there.
func (s *Service) backgroundThere(ctx context.Context, cfg Settings, id string) bool {
	if s.backgroundFresh(cfg, id) {
		return true
	}
	var res struct {
		Session proto.Session `json:"session"`
		OK      bool          `json:"ok"`
	}
	if err := s.call(ctx, cfg.MachineID, DeviceSessionGet, map[string]any{"session_id": id}, &res); err != nil {
		return true
	}
	if res.OK {
		return res.Session.Assistant && !s.backgroundSignedOut(cfg, res.Session)
	}
	if d, ok := s.device(ctx, cfg.MachineID); !ok || !d.Online || !d.Reachable {
		return true
	}
	list, err := s.sessions(ctx, cfg.MachineID)
	if err != nil {
		return true
	}
	listed := false // the node listed since this manager started: an assistant conversation is in its list
	for _, c := range list {
		if c.SessionID == id {
			return c.Assistant && !s.backgroundSignedOut(cfg, c)
		}
		listed = listed || c.Assistant
	}
	return !listed
}

// backgroundSignedOut: background supervisor c, started before this manager, ended its last turn "Not logged in". It was
// made in a new private profile with no login, as every conversation the hub started was until #6015, and a conversation
// cannot move to another profile: it counts as gone, so one that starts signed in replaces it (ensureBackground) and what
// waited for it moves on. One this manager started is already in the signed-in profile (startConversation): replacing it
// would not sign it in, only make a new conversation at every signal.
func (s *Service) backgroundSignedOut(cfg Settings, c proto.Session) bool {
	at := cfg.BackgroundSupervisorAt
	return signedOut(c) && c.SessionID == cfg.BackgroundSupervisor && at != nil && at.Before(s.born)
}

// backgroundFresh: conversation id is the background supervisor, started within backgroundGrace.
func (s *Service) backgroundFresh(cfg Settings, id string) bool {
	at := cfg.BackgroundSupervisorAt
	return id != "" && id == cfg.BackgroundSupervisor && at != nil && time.Since(*at) < backgroundGrace
}

// startBackground starts the background supervisor on the assistant's machine when explicitly opted back in.
// Refuses with an error while decommissioned (default).
func (s *Service) startBackground(ctx context.Context) (string, error) {
	if !s.backgroundOn(s.settings(ctx)) {
		return "", errBackgroundSupervisorDisabled
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 100*time.Second)
	defer cancel()
	sctx = context.WithValue(sctx, supervisionStartup{}, true)
	c, err := s.startConversation(sctx, startParams{Text: prompts.RenderSupervisorStart(prompts.SupervisorStart{Owner: s.owner(ctx)}),
		Purpose: purposeSupervise, Origin: OriginTask, Source: &proto.MessageSource{Kind: proto.SourceSupervision}})
	if err != nil {
		return "", err
	}
	s.holdPushes(sctx, c.SessionID)
	now := time.Now().UTC()
	s.availStartedBy(c.MachineID, c.SessionID, proto.SourceSupervision, now) // its first round, as every later one (availability.go)
	if _, err := s.updateSettings(sctx, func(v *Settings) error {
		v.BackgroundSupervisor, v.BackgroundSupervisorMachineID, v.BackgroundSupervisorAt = c.SessionID, c.MachineID, &now
		return nil
	}); err != nil {
		return "", err
	}
	s.titleSet(c.MachineID, c.SessionID, i18n.T(s.lang(ctx), "assistant-conversations.background_supervisor"), titleByAssistant)
	s.logf("supervise: started the background supervisor %s on %s", short(c.SessionID), c.MachineID)
	s.settingsChanged(sctx)
	return c.SessionID, nil
}

// backgroundNeeded reports whether one of the signals in list would route to the background supervisor when enabled.
// Returns false while decommissioned (default).
func (s *Service) backgroundNeeded(cfg Settings, list []superviseSignal) bool {
	if !s.backgroundOn(cfg) {
		return false
	}
	const probe = "\x00background"
	cfg.BackgroundSupervisor, cfg.BackgroundSupervisorMachineID = probe, cfg.MachineID
	for _, g := range list {
		if _, handled, _ := s.leaderRoute(g); !handled && s.digestTo(cfg, g) == probe {
			return true
		}
	}
	return false
}

// backgroundModel puts what the background supervisor runs on (purposeSupervise) on params, a message to it: a change
// of that purpose's model applies from its next message, as the main chat's does. params are left as they are when
// the purpose cannot be resolved: the conversation then goes on with what it ran last.
func (s *Service) backgroundModel(ctx context.Context, params map[string]any) {
	p := maps.Clone(params)
	if err := s.applyModel(ctx, purposeSupervise, p); err != nil {
		s.logf("supervise: the background supervisor's model: %v; it keeps what it ran last", err)
		return
	}
	maps.Copy(params, p)
}

// backgroundAnnounceReceipt names the announcement among assistant.context's receipts (ContextResult.Receipts): the
// node sends the receipts back once the message carrying the context is delivered, and only then is it said.
const backgroundAnnounceReceipt = "background_supervisor"

// announceBackground: the main conversation is told that the background supervisor follows up its tasks (a default
// never changes without a word): the background supervisor's id, with every message until one carrying it was
// delivered (announcedBackground), "" before there is one and after. Asking marks nothing: a message that fails to go
// out, or goes without its context, leaves it for the next one.
func (s *Service) announceBackground(ctx context.Context) string {
	cfg := s.settings(ctx)
	id := s.ownSupervisor(cfg)
	if id == cfg.Main || cfg.BackgroundSupervisorAnnounced {
		return ""
	}
	return id
}

// announcedBackground takes the announcement's receipt out of ack, what the node confirms of a message delivered to
// conversation: from the main conversation, for the background supervisor there is now, it is said for good.
func (s *Service) announcedBackground(ctx context.Context, conversation string, ack []assistantwire.ViewErrorReceipt) []assistantwire.ViewErrorReceipt {
	rest := ack[:0:0]
	for _, r := range ack {
		if r.ItemID != backgroundAnnounceReceipt {
			rest = append(rest, r)
			continue
		}
		cfg := s.settings(ctx)
		if conversation != cfg.Main || r.Digest == "" || r.Digest != cfg.BackgroundSupervisor || cfg.BackgroundSupervisorAnnounced {
			continue
		}
		if _, err := s.updateSettings(ctx, func(v *Settings) error { v.BackgroundSupervisorAnnounced = true; return nil }); err != nil {
			s.logf("supervise: note the background supervisor's announcement: %v; it is said again", err)
		}
	}
	return rest
}
