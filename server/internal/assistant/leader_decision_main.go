package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// leaderDecisionTool marks a leader conversation's owner-facing decision (ask_user or task_review needs_user)
// automatically relayed to the main conversation with direction attribution and options (leader_decision_main.go).
const leaderDecisionTool = "leader_decision"

// mainDecisionSendTimeout bounds the immediate delivery attempt into the main conversation before falling back to
// the durable relay queue (relayOrQueue).
const mainDecisionSendTimeout = 15 * time.Second

// leaderDecisionDedupWindow is how long a leader's own conversation_send to the main conversation (or an automatic
// leader_decision relay) suppresses a duplicate sync of the same decision in either direction.
const leaderDecisionDedupWindow = 15 * time.Minute

// maxLeaderAskAnswerRunes bounds free-text replies passed through interaction_answer for a leader's ask_user.
const maxLeaderAskAnswerRunes = 500

// leaderDedupStopTokens are high-frequency boilerplate / framing bigrams and words that must never drive
// deduplication between unrelated messages from the same leader conversation.
var leaderDedupStopTokens = map[string]bool{
	"任务": true, "进展": true, "用户": true, "完成": true, "推荐": true, "选项": true, // i18n-ignore: dedup stop-words
	"决定": true, "拍板": true, "问题": true, "主管": true, "对话": true, "主对": true, // i18n-ignore: dedup stop-words
	"通知": true, "消息": true, "回复": true, "一下": true, "请看": true, "立刻": true, // i18n-ignore: dedup stop-words
	"看看": true, "处理": true, "目前": true, "当前": true, "已经": true, "刚才": true, // i18n-ignore: dedup stop-words
	"现在": true, "同步": true, "待你": true, "你决": true, "你拍": true, "这边": true, // i18n-ignore: dedup stop-words
	"一个": true, "这个": true, "那个": true, "没有": true, "如果": true, "或者": true, // i18n-ignore: dedup stop-words
	"看下": true, "请立": true, "马上": true, "需要": true, "可以": true, // i18n-ignore: dedup stop-words
	"todo": true, "task": true, "user": true, "main": true, "leader": true,
	"update": true, "status": true, "check": true, "urgent": true,
}

type leaderMainRecord struct {
	At        time.Time
	Text      string
	Direction string
	TodoID    string
	IxID      string
	Summary   string
	Tokens    map[string]bool
}

type leaderDecisionBook struct {
	mu          sync.Mutex
	sentToMain  map[string][]leaderMainRecord // leaderID -> recent conversation_send to main
	relayedMain map[string][]leaderMainRecord // leaderID -> recent auto-relays to main
	relayedIDs  map[string]time.Time          // unique decision key -> relayed time
}

func (b *leaderDecisionBook) pruneLocked(now time.Time) {
	cutoff := now.Add(-leaderDecisionDedupWindow)
	pruneList := func(m map[string][]leaderMainRecord) {
		for k, list := range m {
			kept := list[:0]
			for _, rec := range list {
				if !rec.At.Before(cutoff) {
					kept = append(kept, rec)
				}
			}
			if len(kept) == 0 {
				delete(m, k)
			} else {
				m[k] = kept
			}
		}
	}
	pruneList(b.sentToMain)
	pruneList(b.relayedMain)
	for k, at := range b.relayedIDs {
		if at.Before(cutoff) {
			delete(b.relayedIDs, k)
		}
	}
}

// recordLeaderMainSend notes that leader conversation from sent text to the main conversation via conversation_send.
// Must only be called after the message is actually delivered or queued.
func (s *Service) recordLeaderMainSend(from, direction, text string, now time.Time) {
	if from == "" || strings.TrimSpace(text) == "" {
		return
	}
	b := &s.leaderDecisions
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.sentToMain == nil {
		b.sentToMain = map[string][]leaderMainRecord{}
	}
	b.pruneLocked(now)
	b.sentToMain[from] = append(b.sentToMain[from], makeLeaderMainRecord(now, text, direction, "", "", ""))
}

// alreadyRelayedLeaderDecision reports whether an automatic leader_decision relay already delivered/queued the same
// decision from leader from to the main conversation recently, so a redundant conversation_send or follow-up ask_user
// can be deduplicated.
func (s *Service) alreadyRelayedLeaderDecision(from, direction, todoID, ixID, summary, text string, now time.Time) bool {
	if from == "" || strings.TrimSpace(summary+text) == "" {
		return false
	}
	probe := strings.TrimSpace(summary + "\n" + text)
	tokens := leaderDecisionTokens(probe, direction)
	b := &s.leaderDecisions
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pruneLocked(now)
	for _, rec := range b.relayedMain[from] {
		if leaderDecisionMatches(rec, direction, todoID, ixID, probe, tokens) {
			return true
		}
	}
	return false
}

// leaderAlreadySentToMain reports whether leader from already sent a matching conversation_send to main recently
// (either recorded in memory or currently waiting in main's relay queue).
func (s *Service) leaderAlreadySentToMain(mainID, from, direction, todoID, ixID, summary, fullText string, now time.Time) bool {
	if from == "" {
		return false
	}
	probe := strings.TrimSpace(summary + "\n" + fullText)
	tokens := leaderDecisionTokens(probe, direction)
	b := &s.leaderDecisions
	b.mu.Lock()
	b.pruneLocked(now)
	for _, rec := range b.sentToMain[from] {
		if leaderDecisionMatches(rec, direction, todoID, ixID, probe, tokens) {
			b.mu.Unlock()
			return true
		}
	}
	b.mu.Unlock()

	// Also inspect queued conversation_send messages still waiting for main (covers restart boundary).
	if mainID != "" {
		rb := &s.relays
		rb.mu.Lock()
		var queued []relayMsg
		if s.relayLocked(context.Background()) {
			queued = slices.Clone(rb.st.Queue[mainID])
		}
		rb.mu.Unlock()
		cutoff := now.Add(-leaderDecisionDedupWindow)
		for _, m := range queued {
			if m.Tool == "conversation_send" && m.From == from && !m.At.Before(cutoff) {
				rec := makeLeaderMainRecord(m.At, m.Text, direction, "", "", "")
				if leaderDecisionMatches(rec, direction, todoID, ixID, probe, tokens) {
					return true
				}
			}
		}
	}
	return false
}

func (s *Service) claimLeaderDecisionKey(key string, now time.Time) bool {
	if key == "" {
		return true
	}
	b := &s.leaderDecisions
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.relayedIDs == nil {
		b.relayedIDs = map[string]time.Time{}
	}
	b.pruneLocked(now)
	if _, exists := b.relayedIDs[key]; exists {
		return false
	}
	b.relayedIDs[key] = now
	return true
}

func (s *Service) recordLeaderAutoRelay(from string, rec leaderMainRecord) {
	b := &s.leaderDecisions
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.relayedMain == nil {
		b.relayedMain = map[string][]leaderMainRecord{}
	}
	b.pruneLocked(rec.At)
	b.relayedMain[from] = append(b.relayedMain[from], rec)
}

func makeLeaderMainRecord(at time.Time, text, direction, todoID, ixID, summary string) leaderMainRecord {
	combined := strings.TrimSpace(summary + "\n" + text)
	return leaderMainRecord{
		At:        at,
		Text:      text,
		Direction: direction,
		TodoID:    todoID,
		IxID:      ixID,
		Summary:   summary,
		Tokens:    leaderDecisionTokens(combined, direction),
	}
}

// stripDirectionText removes direction label framing (e.g. "「AI 订阅与账号」") and raw todo/interaction IDs before
// extracting substantive decision tokens so two unrelated messages from the same leader cannot match on direction name.
func stripDirectionText(s, direction string) string {
	if direction != "" {
		s = strings.ReplaceAll(s, "「"+direction+"」", " ")
		s = strings.ReplaceAll(s, direction, " ")
	}
	return s
}

func leaderDecisionTokens(s, direction string) map[string]bool {
	cleaned := stripDirectionText(s, direction)
	raw := decisionContentTokens(cleaned)
	if len(raw) == 0 {
		return nil
	}
	out := make(map[string]bool, len(raw))
	for tok := range raw {
		if leaderDedupStopTokens[tok] || strings.HasPrefix(tok, "todo_") || strings.HasPrefix(tok, "ix_") {
			continue
		}
		out[tok] = true
	}
	return out
}

func leaderDecisionMatches(rec leaderMainRecord, direction, todoID, ixID, probe string, probeTokens map[string]bool) bool {
	// An interaction ID uniquely identifies one specific ask_user card.
	if ixID != "" && (rec.IxID == ixID || strings.Contains(rec.Text, ixID)) {
		return true
	}
	if rec.IxID != "" && strings.Contains(probe, rec.IxID) {
		return true
	}

	dir := cmp.Or(direction, rec.Direction)
	recTokens := rec.Tokens
	if dir != "" && dir != rec.Direction {
		recTokens = leaderDecisionTokens(strings.TrimSpace(rec.Summary+"\n"+rec.Text), dir)
	}
	if len(recTokens) == 0 || len(probeTokens) == 0 {
		return false
	}

	inter := 0
	for tok := range probeTokens {
		if recTokens[tok] {
			inter++
		}
	}

	// Same task todoID is only a duplicate when the substantive decision content also overlaps (prevents swallowing
	// progress reports, supplemental risk notes, or follow-up replies about the same task).
	sameTodo := (todoID != "" && (rec.TodoID == todoID || strings.Contains(rec.Text, todoID))) ||
		(rec.TodoID != "" && strings.Contains(probe, rec.TodoID))
	if sameTodo {
		if inter >= 2 {
			return true
		}
		if core := normalizeDecisionCore(stripDirectionText(rec.Summary, dir)); utf8.RuneCountInString(core) >= 6 && len(leaderDecisionTokens(rec.Summary, dir)) >= 2 {
			if strings.Contains(normalizeDecisionCore(stripDirectionText(probe, dir)), core) {
				return true
			}
		}
		return false
	}

	if core := normalizeDecisionCore(stripDirectionText(rec.Summary, dir)); utf8.RuneCountInString(core) >= 6 && len(leaderDecisionTokens(rec.Summary, dir)) >= 2 {
		if strings.Contains(normalizeDecisionCore(stripDirectionText(probe, dir)), core) {
			return true
		}
	}

	if inter < 3 {
		return false
	}
	smaller := min(len(recTokens), len(probeTokens))
	if smaller <= 5 {
		return float64(inter)/float64(smaller) >= 0.60
	}
	return float64(inter)/float64(smaller) >= 0.50
}

func normalizeDecisionCore(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// isIrreversibleAsk reports whether ask_user interaction ix is explicitly marked irreversible (reversible=false),
// either on ix.Reversible, via its deadline metadata, or in raw ToolInput JSON.
func isIrreversibleAsk(ix proto.Interaction) bool {
	if ix.Reversible != nil && !*ix.Reversible {
		return true
	}
	if d, ok := askDeadlineOf(ix); ok && !d.Reversible {
		return true
	}
	if len(ix.ToolInput) > 0 {
		var a struct {
			Reversible *bool `json:"reversible"`
		}
		if json.Unmarshal(ix.ToolInput, &a) == nil && a.Reversible != nil && !*a.Reversible {
			return true
		}
	}
	return false
}

// ownerSpokeAfter reports whether the owner sent a message in sessionID strictly after since.
func (s *Service) ownerSpokeAfter(ctx context.Context, sessionID string, since time.Time) bool {
	if sessionID == "" || since.IsZero() {
		return false
	}
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(ctx) {
		return false
	}
	spoke, ok := b.st.Spoke[sessionID]
	return ok && spoke.After(since)
}

// isRelayAnswer reports whether a message from -> to at now would be an answer on an active hop chain (e.g. a leader
// replying to a follow-up question from the main conversation). Does not mutate relay state.
func (s *Service) isRelayAnswer(from, to string, now time.Time) bool {
	if from == "" || to == "" {
		return false
	}
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(context.Background()) {
		return false
	}
	_, answer := b.hopLocked(from, to, now)
	return answer
}

// leaderDecisionStale reports whether a queued leader_decision relay has already been resolved or closed while waiting
// for the main conversation to become idle, so drainRelays can drop it instead of waking main with a stale prompt.
func (s *Service) leaderDecisionStale(ctx context.Context, msg relayMsg) bool {
	if msg.Tool != leaderDecisionTool || msg.From == "" {
		return false
	}
	if strings.HasPrefix(msg.From, "ix_") {
		s.loadAskLater(ctx)
		s.questions.mu.Lock()
		_, stillInQuestions := s.questions.m[msg.From]
		s.questions.mu.Unlock()
		if stillInQuestions {
			return false
		}
		if s.fleetOn() {
			_, pending := s.pendingIx(msg.From)
			return !pending
		}
		return true
	}
	t, ok, err := s.todo(ctx, msg.From)
	if err != nil || !ok {
		return false // unreadable: keep rather than dropping blindly
	}
	if t.DoneAt != nil || t.Supervision == nil {
		return true
	}
	return t.Supervision.state(t) != reviewNeedsUser
}

// leaderDirectionLabel returns the display name of leader conversation leaderID (falling back to project name or
// conversation name).
func (s *Service) leaderDirectionLabel(ctx context.Context, leaderID, project string) string {
	if leaderID != "" {
		name := s.leaderNames(ctx, []string{leaderID})[leaderID]
		if name == leaderID && project != "" {
			if pn, ok := s.projectNames(ctx); ok && pn[project] != "" {
				name = pn[project]
			}
		}
		if name == leaderID {
			if c, ok := s.session(ctx, s.settings(ctx).MachineID, leaderID); ok {
				if cn := conversationName(c, s.settings(ctx).Main); cn != "" {
					name = cn
				}
			}
		}
		if name != "" {
			return clip(oneLine(name), 40)
		}
	}
	return "主管" // i18n-ignore: fallback direction label for leader decision relay
}

// deliverLeaderAskToMain relays a leader conversation's ask_user question to the main conversation with direction
// attribution, full option list, and direct-answer interaction metadata. Returns true if relayed/queued.
func (s *Service) deliverLeaderAskToMain(ctx context.Context, leaderID string, ix proto.Interaction) bool {
	cfg := s.settings(ctx)
	if cfg.Main == "" || cfg.MachineID == "" || leaderID == "" || leaderID == cfg.Main || !s.isLeader(ctx, leaderID) {
		return false
	}
	if ix.ToolName != "ask_user" || ix.Kind != proto.IxQuestion || len(ix.Questions) == 0 {
		return false
	}
	now := time.Now()
	summary := clip(oneLine(questionLine(ix)), 80)
	topTodoID, perQTodoID := parseAskUserTodoIDs(ix.ToolInput, len(ix.Questions))
	todoID := topTodoID
	if todoID == "" {
		for _, id := range perQTodoID {
			if id != "" {
				todoID = id
				break
			}
		}
	}
	project := ""
	taskTitle, taskLink := "", ""
	if todoID != "" {
		if t, ok := s.todoNow(todoID); ok {
			project = t.Project
			taskTitle = clip(oneLine(t.Title), 80)
			taskLink = todoLink(s.webBase(ctx), t.ID)
		}
	}
	direction := s.leaderDirectionLabel(ctx, leaderID, project)

	var probe strings.Builder
	var qs []prompts.LeaderDecisionQuestion
	for _, q := range ix.Questions {
		probe.WriteString(q.Question)
		probe.WriteByte('\n')
		pq := prompts.LeaderDecisionQuestion{
			Question:    strings.TrimSpace(q.Question),
			MultiSelect: q.MultiSelect,
		}
		for _, o := range q.Options {
			label := strings.TrimSpace(o.Label)
			probe.WriteString(label)
			probe.WriteByte(' ')
			pq.Options = append(pq.Options, prompts.LeaderDecisionOption{
				Label:       label,
				Detail:      clip(oneLine(o.Description), 160),
				Recommended: q.Recommend != "" && o.Label == q.Recommend,
			})
		}
		qs = append(qs, pq)
	}
	if s.leaderAlreadySentToMain(cfg.Main, leaderID, direction, todoID, ix.ID, summary, probe.String(), now) {
		s.logf("leader %s ask_user %s: skipped main relay (already sent via conversation_send)", short(leaderID), ix.ID)
		return false
	}
	if s.alreadyRelayedLeaderDecision(leaderID, direction, todoID, ix.ID, summary, probe.String(), now) {
		s.logf("leader %s ask_user %s: skipped main relay (already relayed to main)", short(leaderID), ix.ID)
		return false
	}
	if !s.claimLeaderDecisionKey("ask:"+ix.ID, now) {
		return false
	}
	deadline := ""
	if d, ok := askDeadlineOf(ix); ok && !d.At.IsZero() {
		deadline = d.At.In(s.location(ctx)).Format(toolTimeLayout)
		if d.Reversible {
			deadline += "（超时默认采用推荐项）" // i18n-ignore: matches leader_decision.md
		}
	}
	machineID := cmp.Or(ix.MachineID, cfg.MachineID)
	text := prompts.RenderLeaderDecision(prompts.LeaderDecision{
		Direction:     direction,
		LeaderID:      leaderID,
		MachineID:     machineID,
		Summary:       summary,
		TodoID:        todoID,
		TaskTitle:     taskTitle,
		TaskLink:      taskLink,
		InteractionID: ix.ID,
		Irreversible:  isIrreversibleAsk(ix),
		Questions:     qs,
		Deadline:      deadline,
	})
	// Index ONLY substantive content (probe), never the rendered template or direction framing.
	s.recordLeaderAutoRelay(leaderID, makeLeaderMainRecord(now, probe.String(), direction, todoID, ix.ID, summary))
	msg := relayMsg{
		From:      ix.ID,
		FromTitle: "「" + direction + "」· 待你决定", // i18n-ignore: queue label, as task notices'
		Tool:      leaderDecisionTool,
		Text:      text,
		At:        now.UTC(),
	}
	dctx, cancel := context.WithTimeout(ctx, mainDecisionSendTimeout)
	defer cancel()
	s.relayOrQueue(dctx, cfg.Main, msg)
	return true
}

// claimMainLeaderDecision atomically records that task todoID's latest needs_user review is being relayed to the main
// conversation; false if that review was already relayed.
func (s *Service) claimMainLeaderDecision(ctx context.Context, todoID string) bool {
	_, changed, err := s.updateSupervision(ctx, todoID, func(v *Supervision) bool {
		for i := len(v.Reviews) - 1; i >= 0; i-- {
			if v.Reviews[i].Verdict == reviewNeedsUser {
				if !v.Reviews[i].DecisionMainToldAt.IsZero() {
					return false
				}
				v.Reviews[i].DecisionMainToldAt = time.Now().UTC()
				return true
			}
		}
		return false
	})
	if err != nil {
		s.logf("task %s: leader decision claim: %v", todoID, err)
		return false
	}
	return changed
}

// deliverLeaderNeedsUserToMain relays a leader conversation's task_review(needs_user) decision to the main
// conversation with direction attribution, full option list, and task_decided instructions. Returns true if relayed.
func (s *Service) deliverLeaderNeedsUserToMain(ctx context.Context, leaderID string, t Todo, v Supervision, in conclusionInput) bool {
	cfg := s.settings(ctx)
	if cfg.Main == "" || cfg.MachineID == "" || leaderID == "" || leaderID == cfg.Main || !s.isLeader(ctx, leaderID) {
		return false
	}
	now := time.Now()
	direction := s.leaderDirectionLabel(ctx, leaderID, t.Project)
	reason := clip(oneLine(cmp.Or(strings.TrimSpace(in.Reason), strings.TrimSpace(in.Decision.Reason), strings.TrimSpace(in.Note))), 160)
	summary := cmp.Or(reason, clip(oneLine(t.Title), 80))
	rec := cmp.Or(strings.TrimSpace(in.Recommend), strings.TrimSpace(in.Decision.Recommend))
	opts := in.Decision.Options
	var probe strings.Builder
	probe.WriteString(t.Title)
	probe.WriteByte('\n')
	probe.WriteString(reason)
	probe.WriteByte('\n')
	var pOpts []prompts.LeaderDecisionOption
	for _, o := range opts {
		label := strings.TrimSpace(o.Label)
		probe.WriteString(label)
		probe.WriteByte(' ')
		probe.WriteString(o.LeadsTo)
		probe.WriteByte('\n')
		pOpts = append(pOpts, prompts.LeaderDecisionOption{
			Label:       label,
			Detail:      clip(oneLine(o.LeadsTo), 160),
			Recommended: rec != "" && o.Label == rec,
		})
	}
	if len(pOpts) == 0 && rec != "" {
		pOpts = append(pOpts, prompts.LeaderDecisionOption{Label: rec, Recommended: true})
	}
	if s.leaderAlreadySentToMain(cfg.Main, leaderID, direction, t.ID, "", summary, probe.String(), now) {
		s.logf("leader %s task %s needs_user: skipped main relay (already sent via conversation_send)", short(leaderID), t.ID)
		return false
	}
	if !s.claimMainLeaderDecision(ctx, t.ID) {
		return false
	}
	deadline := ""
	if !in.Deadline.IsZero() {
		deadline = in.Deadline.In(s.location(ctx)).Format(toolTimeLayout)
		if in.Reversible && rec != "" {
			deadline += "（超时默认采用推荐项：" + clip(oneLine(rec), 40) + "）" // i18n-ignore: matches leader_decision.md
		}
	}
	text := prompts.RenderLeaderDecision(prompts.LeaderDecision{
		Direction: direction,
		LeaderID:  leaderID,
		MachineID: cfg.MachineID,
		Summary:   clip(oneLine(summary), 80),
		TodoID:    t.ID,
		TaskTitle: clip(oneLine(t.Title), 80),
		TaskLink:  todoLink(s.webBase(ctx), t.ID),
		Questions: []prompts.LeaderDecisionQuestion{{
			Question: cmp.Or(reason, clip(oneLine(t.Title), 80)),
			Options:  pOpts,
		}},
		CostOfWaiting: clip(oneLine(in.Decision.CostOfWaiting), 160),
		Deadline:      deadline,
	})
	// Index ONLY substantive content (probe), never the rendered template or direction framing.
	s.recordLeaderAutoRelay(leaderID, makeLeaderMainRecord(now, probe.String(), direction, t.ID, "", summary))
	msg := relayMsg{
		From:      t.ID,
		FromTitle: "「" + direction + "」· 待你决定", // i18n-ignore: queue label, as task notices'
		Tool:      leaderDecisionTool,
		Text:      text,
		At:        now.UTC(),
	}
	dctx, cancel := context.WithTimeout(ctx, mainDecisionSendTimeout)
	defer cancel()
	s.relayOrQueue(dctx, cfg.Main, msg)
	return true
}

// heldDecisionLeader returns the leader conversation id that raised held decision a for task t, or "" if it was
// raised by the background supervisor or main conversation.
func (s *Service) heldDecisionLeader(ctx context.Context, t Todo, a *acceptAsk) string {
	if a != nil && s.isLeader(ctx, a.RaisedBy) {
		return a.RaisedBy
	}
	if t.Supervision != nil && s.isLeader(ctx, t.Supervision.Supervisor) {
		return t.Supervision.Supervisor
	}
	return ""
}
