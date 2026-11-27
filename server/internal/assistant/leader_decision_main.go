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
const mainDecisionSendTimeout = 5 * time.Second

// leaderDecisionDedupWindow is how long a leader's own conversation_send to the main conversation (or an automatic
// leader_decision relay) suppresses a duplicate sync of the same pending decision in either direction.
const leaderDecisionDedupWindow = 15 * time.Minute

// maxLeaderAskAnswerRunes bounds free-text replies passed through interaction_answer for a leader's ask_user.
const maxLeaderAskAnswerRunes = 500

const (
	leaderSourceAsk       = "ask_user"
	leaderSourceNeedsUser = "needs_user"
	leaderSourceSend      = "conversation_send"
)

type leaderMainRecord struct {
	At        time.Time
	Source    string
	Text      string
	Direction string
	TodoID    string
	IxID      string
	ReviewAt  time.Time
	Summary   string
	Options   []string
}

type leaderDecisionBook struct {
	mu          sync.Mutex
	sentToMain  map[string][]leaderMainRecord // leaderID -> recent eligible question conversation_send to main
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

// looksLikeAlertOrStatusNotice reports whether text looks like an operational incident, fault, error, failure, or
// status notification (new fact). Such notices are NEVER deduplicated.
func looksLikeAlertOrStatusNotice(text string) bool {
	low := strings.ToLower(text)
	for _, cue := range []string{
		"🔔 任务", "没开起来", "故障", "告警", "降级", "报警", "宕机", "不可用", // i18n-ignore: incident notice cues
		"异常", "报错", "失败", "超时", "磁盘", "备份", "封号", "被封", "挂了", "崩溃", "熔断", // i18n-ignore: incident notice cues
		"rpc:", "error:", "failed", "timeout", "connection closed", "oom", "panic", "outage", "alert", "degraded",
	} {
		if strings.Contains(low, cue) {
			return true
		}
	}
	return false
}

// isYesNoQuestion reports whether text is a "是否 / 要不要" yes/no question, which is NEVER deduplicated
// (better to deliver twice than risk swallowing an unrelated question or alert).
func isYesNoQuestion(text string) bool {
	return strings.Contains(text, "是否") || strings.Contains(text, "要不要") // i18n-ignore: yes/no question guard
}

// looksLikeQuestionText reports whether text is explicitly framed as a choice/decision question.
func looksLikeQuestionText(text string) bool {
	if strings.ContainsAny(text, "?？") { // i18n-ignore: question mark punctuation detection
		return true
	}
	low := strings.ToLower(text)
	for _, cue := range []string{
		"还是", "选哪", "请选择", "选一个", "选项", "待你决定", "待拍板", // i18n-ignore: question choice cues
		"请拍板", "请决定", "需要你拍板", "需要你决定", "方案a", "方案b", "方案 a", "方案 b", "怎么选", // i18n-ignore: question choice cues
	} {
		if strings.Contains(low, cue) {
			return true
		}
	}
	return false
}

// isDedupEligibleQuestion reports whether text is eligible for leader-to-main decision deduplication:
//   - must be a question-type text,
//   - must NOT look like a fault / alert / degradation / failure / status notice,
//   - must NOT be a "是否" / "要不要" question (those are never deduplicated).
func isDedupEligibleQuestion(text string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	if looksLikeAlertOrStatusNotice(text) {
		return false
	}
	if isYesNoQuestion(text) {
		return false
	}
	return looksLikeQuestionText(text)
}

// extractTodoIDs returns all distinct todo_... identifiers embedded in text.
func extractTodoIDs(text string) []string {
	var out []string
	seen := map[string]bool{}
	for i := 0; i < len(text); {
		idx := strings.Index(text[i:], "todo_")
		if idx < 0 {
			break
		}
		start := i + idx
		end := start + len("todo_")
		for end < len(text) {
			c := text[end]
			if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
				end++
			} else {
				break
			}
		}
		if end > start+len("todo_") {
			id := text[start:end]
			if !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
		i = end
	}
	return out
}

func extractTodoID(text string) string {
	ids := extractTodoIDs(text)
	if len(ids) == 0 {
		return ""
	}
	return ids[0]
}

// leaderRecordStillPending reports whether rec still refers to an active, unresolved pending ask or needs_user round.
func (s *Service) leaderRecordStillPending(ctx context.Context, rec leaderMainRecord) bool {
	switch rec.Source {
	case leaderSourceAsk:
		if rec.IxID == "" {
			return false
		}
		s.loadAskLater(ctx)
		s.questions.mu.Lock()
		_, inQuestions := s.questions.m[rec.IxID]
		s.questions.mu.Unlock()
		if inQuestions {
			return true
		}
		if s.fleetOn() {
			_, pending := s.pendingIx(rec.IxID)
			return pending
		}
		return false
	case leaderSourceNeedsUser:
		if rec.TodoID == "" {
			return false
		}
		t, ok, err := s.todo(ctx, rec.TodoID)
		if err != nil || !ok || t.DoneAt != nil || t.Supervision == nil || t.Supervision.state(t) != reviewNeedsUser {
			return false
		}
		if !rec.ReviewAt.IsZero() {
			for i := len(t.Supervision.Reviews) - 1; i >= 0; i-- {
				if t.Supervision.Reviews[i].Verdict == reviewNeedsUser {
					return t.Supervision.Reviews[i].At.Equal(rec.ReviewAt)
				}
			}
			return false
		}
		return true
	default:
		return false
	}
}

// recordLeaderMainSend notes that leader conversation from sent an eligible question tied to a specific todo to the
// main conversation via conversation_send. Must only be called after the message is actually delivered or queued.
func (s *Service) recordLeaderMainSend(from, direction, text string, now time.Time) {
	if from == "" || !isDedupEligibleQuestion(text) {
		return
	}
	todoID := extractTodoID(text)
	if todoID == "" {
		return
	}
	b := &s.leaderDecisions
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.sentToMain == nil {
		b.sentToMain = map[string][]leaderMainRecord{}
	}
	b.pruneLocked(now)
	b.sentToMain[from] = append(b.sentToMain[from], makeLeaderMainRecord(now, leaderSourceSend, text, direction, todoID, "", time.Time{}, "", nil))
}

// alreadyRelayedLeaderDecision reports whether an automatic leader_decision relay already delivered/queued the exact
// same still-pending decision on the same todo from leader from to main, so a redundant manual conversation_send can
// be deduplicated. Non-questions, fault/alert/status notices, and "是否/要不要" questions are NEVER suppressed.
func (s *Service) alreadyRelayedLeaderDecision(from, direction, todoID, ixID, summary, text string, now time.Time) bool {
	if from == "" || !isDedupEligibleQuestion(text) {
		return false
	}
	probe := strings.TrimSpace(summary + "\n" + text)
	if todoID == "" {
		ids := extractTodoIDs(probe)
		if len(ids) == 0 {
			return false
		}
		b := &s.leaderDecisions
		b.mu.Lock()
		b.pruneLocked(now)
		recs := slices.Clone(b.relayedMain[from])
		b.mu.Unlock()

		ctx := context.Background()
		for _, rec := range recs {
			if !slices.Contains(ids, rec.TodoID) {
				continue
			}
			if !s.leaderRecordStillPending(ctx, rec) {
				continue
			}
			if leaderSamePendingAsk(rec, direction, rec.TodoID, ixID, probe, nil) {
				return true
			}
		}
		return false
	}
	b := &s.leaderDecisions
	b.mu.Lock()
	b.pruneLocked(now)
	recs := slices.Clone(b.relayedMain[from])
	b.mu.Unlock()

	ctx := context.Background()
	for _, rec := range recs {
		if !s.leaderRecordStillPending(ctx, rec) {
			continue
		}
		if leaderSamePendingAsk(rec, direction, todoID, ixID, probe, nil) {
			return true
		}
	}
	return false
}

// alreadyRelayedNeedsUser reports whether a still-pending task_review(needs_user) decision on the same todo from
// leader from was already auto-relayed to main recently, preventing a redundant follow-up ask_user for that same
// pending task decision without suppressing independent ask_user cards or "是否/要不要" questions.
func (s *Service) alreadyRelayedNeedsUser(from, direction, todoID, summary, text string, options []string, now time.Time) bool {
	if from == "" || todoID == "" || !isDedupEligibleQuestion(strings.TrimSpace(summary+"\n"+text)) {
		return false
	}
	probe := strings.TrimSpace(summary + "\n" + text)
	b := &s.leaderDecisions
	b.mu.Lock()
	b.pruneLocked(now)
	recs := slices.Clone(b.relayedMain[from])
	b.mu.Unlock()

	ctx := context.Background()
	for _, rec := range recs {
		if rec.Source != leaderSourceNeedsUser {
			continue
		}
		if !s.leaderRecordStillPending(ctx, rec) {
			continue
		}
		if leaderSamePendingAsk(rec, direction, todoID, "", probe, options) {
			return true
		}
	}
	return false
}

// leaderAlreadySentToMain reports whether leader from already sent a matching eligible question on the same todo to
// main via conversation_send for this pending ask (either recorded in memory or waiting in main's relay queue).
func (s *Service) leaderAlreadySentToMain(mainID, from, direction, todoID, ixID, summary, fullText string, options []string, now time.Time) bool {
	if from == "" || todoID == "" {
		return false
	}
	probe := strings.TrimSpace(summary + "\n" + fullText)
	if !isDedupEligibleQuestion(probe) {
		return false
	}
	b := &s.leaderDecisions
	b.mu.Lock()
	b.pruneLocked(now)
	recs := slices.Clone(b.sentToMain[from])
	b.mu.Unlock()

	for _, rec := range recs {
		if leaderSamePendingAsk(rec, direction, todoID, ixID, probe, options) {
			return true
		}
	}

	// Also inspect queued eligible question conversation_send messages still waiting for main (covers restart boundary).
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
			if m.Tool == "conversation_send" && m.From == from && !m.At.Before(cutoff) && isDedupEligibleQuestion(m.Text) {
				if mTodo := extractTodoID(m.Text); mTodo != "" {
					rec := makeLeaderMainRecord(m.At, leaderSourceSend, m.Text, direction, mTodo, "", time.Time{}, "", nil)
					if leaderSamePendingAsk(rec, direction, todoID, ixID, probe, options) {
						return true
					}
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

func (s *Service) releaseLeaderDecisionKey(key string) {
	if key == "" {
		return
	}
	b := &s.leaderDecisions
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.relayedIDs, key)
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

func makeLeaderMainRecord(at time.Time, source, text, direction, todoID, ixID string, reviewAt time.Time, summary string, options []string) leaderMainRecord {
	return leaderMainRecord{
		At:        at,
		Source:    source,
		Text:      text,
		Direction: direction,
		TodoID:    todoID,
		IxID:      ixID,
		ReviewAt:  reviewAt,
		Summary:   summary,
		Options:   slices.Clone(options),
	}
}

// stripDirectionText removes direction label framing (e.g. "「AI 订阅与账号」") before comparing decision cores.
func stripDirectionText(s, direction string) string {
	if direction != "" {
		s = strings.ReplaceAll(s, "「"+direction+"」", " ") // i18n-ignore: strip CJK corner brackets around direction name
		s = strings.ReplaceAll(s, direction, " ")
	}
	return s
}

// leaderSamePendingAsk reports whether probe on todoID matches the exact same pending ask recorded in rec.
// Requires BOTH:
//  1. Same non-empty todoID (no cross-todo or todo-less fuzzy matching), AND
//  2. Exact pending ask identity (same ixID, exact summary core containment, or >=2 exact offered option labels).
// Standalone Dice/token similarity is intentionally absent so unrelated notices or questions are never swallowed.
func leaderSamePendingAsk(rec leaderMainRecord, direction, todoID, ixID, probe string, probeOptions []string) bool {
	if todoID == "" || rec.TodoID == "" || rec.TodoID != todoID {
		return false
	}
	if ixID != "" && rec.IxID != "" && rec.IxID == ixID {
		return true
	}

	dir := cmp.Or(direction, rec.Direction)
	probeNorm := normalizeDecisionCore(stripDirectionText(probe, dir))
	recNorm := normalizeDecisionCore(stripDirectionText(strings.TrimSpace(rec.Summary+"\n"+rec.Text), dir))

	if core := normalizeDecisionCore(stripDirectionText(rec.Summary, dir)); utf8.RuneCountInString(core) >= 6 {
		if strings.Contains(probeNorm, core) {
			return true
		}
	}
	if firstLine, _, _ := strings.Cut(strings.TrimSpace(probe), "\n"); firstLine != "" {
		if core := normalizeDecisionCore(stripDirectionText(firstLine, dir)); utf8.RuneCountInString(core) >= 6 {
			if strings.Contains(recNorm, core) {
				return true
			}
		}
	}

	countOptionHits := func(opts []string, hay string) int {
		hits := 0
		seen := map[string]bool{}
		for _, o := range opts {
			n := normalizeDecisionCore(o)
			if utf8.RuneCountInString(n) < 2 || seen[n] {
				continue
			}
			seen[n] = true
			if strings.Contains(hay, n) {
				hits++
			}
		}
		return hits
	}
	if len(rec.Options) >= 2 && countOptionHits(rec.Options, probeNorm) >= 2 {
		return true
	}
	if len(probeOptions) >= 2 && countOptionHits(probeOptions, recNorm) >= 2 {
		return true
	}
	return false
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

// recordOwnerDelivered records that an owner's message sent at at was confirmed delivered into sessionID (only called
// on confirmed delivery with that message's own timestamp — never pre-delivery on UserSpoke, never on failed/unknown
// delivery, never with a fabricated time.Now() for an older kept message).
func (s *Service) recordOwnerDelivered(ctx context.Context, sessionID string, at time.Time) {
	if sessionID == "" || at.IsZero() {
		return
	}
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(ctx) {
		return
	}
	if b.st.OwnerDelivered == nil {
		b.st.OwnerDelivered = map[string]time.Time{}
	}
	ts := at.UTC()
	if prev := b.st.OwnerDelivered[sessionID]; prev.After(ts) {
		return
	}
	b.st.OwnerDelivered[sessionID] = ts
	s.saveRelayLocked()
}

// ownerSpokeAfter reports whether an owner message sent strictly after since was confirmed delivered into sessionID.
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
	delivered, ok := b.st.OwnerDelivered[sessionID]
	return ok && delivered.After(since)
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

// leaderDecisionStale reports whether a queued leader_decision relay has already been resolved or closed (or
// superseded by a newer review round) while waiting for the main conversation to become idle, so drainRelays can drop
// it instead of waking main with a stale prompt.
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
	if t.Supervision.state(t) != reviewNeedsUser {
		return true
	}
	if msg.State != "" {
		for i := len(t.Supervision.Reviews) - 1; i >= 0; i-- {
			if t.Supervision.Reviews[i].Verdict == reviewNeedsUser {
				return t.Supervision.Reviews[i].At.UTC().Format(time.RFC3339Nano) != msg.State
			}
		}
		return true
	}
	return false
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
// attribution, full option list, and direct-answer interaction metadata. Returns true if relayed or durably queued.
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
	var optLabels []string
	for _, q := range ix.Questions {
		probe.WriteString(q.Question)
		probe.WriteByte('\n')
		pq := prompts.LeaderDecisionQuestion{
			Question:    strings.TrimSpace(q.Question),
			MultiSelect: q.MultiSelect,
		}
		for _, o := range q.Options {
			label := strings.TrimSpace(o.Label)
			optLabels = append(optLabels, label)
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
	if s.leaderAlreadySentToMain(cfg.Main, leaderID, direction, todoID, ix.ID, summary, probe.String(), optLabels, now) {
		s.logf("leader %s ask_user %s: skipped main relay (already sent via conversation_send)", short(leaderID), ix.ID)
		return false
	}
	// Only suppress against a still-pending needs_user review on the same todo (P1-1); independent ask_user cards with
	// distinct interaction_ids and "是否/要不要" questions always retain delivery eligibility.
	if s.alreadyRelayedNeedsUser(leaderID, direction, todoID, summary, probe.String(), optLabels, now) {
		s.logf("leader %s ask_user %s: skipped main relay (already relayed via needs_user)", short(leaderID), ix.ID)
		return false
	}
	key := "ask:" + ix.ID
	if !s.claimLeaderDecisionKey(key, now) {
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
	msg := relayMsg{
		From:      ix.ID,
		FromTitle: "「" + direction + "」· 待你决定", // i18n-ignore: queue label, as task notices'
		Tool:      leaderDecisionTool,
		Text:      text,
		At:        now.UTC(),
	}
	dctx, cancel := context.WithTimeout(ctx, mainDecisionSendTimeout)
	defer cancel()
	if !s.relayOrQueue(dctx, cfg.Main, msg) {
		s.releaseLeaderDecisionKey(key)
		return false
	}
	// Record ONLY after actual delivery or durable queueing, storing substantive content + options only.
	s.recordLeaderAutoRelay(leaderID, makeLeaderMainRecord(now, leaderSourceAsk, probe.String(), direction, todoID, ix.ID, time.Time{}, summary, optLabels))
	return true
}

// claimMainLeaderDecision atomically records that task todoID's latest needs_user review is being relayed to the main
// conversation; returns the review timestamp and true, or zero/false if that review was already relayed.
func (s *Service) claimMainLeaderDecision(ctx context.Context, todoID string) (time.Time, bool) {
	var reviewAt time.Time
	_, changed, err := s.updateSupervision(ctx, todoID, func(v *Supervision) bool {
		for i := len(v.Reviews) - 1; i >= 0; i-- {
			if v.Reviews[i].Verdict == reviewNeedsUser {
				if !v.Reviews[i].DecisionMainToldAt.IsZero() {
					return false
				}
				v.Reviews[i].DecisionMainToldAt = time.Now().UTC()
				reviewAt = v.Reviews[i].At
				return true
			}
		}
		return false
	})
	if err != nil {
		s.logf("task %s: leader decision claim: %v", todoID, err)
		return time.Time{}, false
	}
	return reviewAt, changed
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
	var optLabels []string
	for _, o := range opts {
		label := strings.TrimSpace(o.Label)
		optLabels = append(optLabels, label)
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
		optLabels = append(optLabels, rec)
	}
	if s.leaderAlreadySentToMain(cfg.Main, leaderID, direction, t.ID, "", summary, probe.String(), optLabels, now) {
		s.logf("leader %s task %s needs_user: skipped main relay (already sent via conversation_send)", short(leaderID), t.ID)
		return false
	}
	reviewAt, claimed := s.claimMainLeaderDecision(ctx, t.ID)
	if !claimed {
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
	roundState := ""
	if !reviewAt.IsZero() {
		roundState = reviewAt.UTC().Format(time.RFC3339Nano)
	}
	msg := relayMsg{
		From:      t.ID,
		FromTitle: "「" + direction + "」· 待你决定", // i18n-ignore: queue label, as task notices'
		Tool:      leaderDecisionTool,
		State:     roundState,
		Text:      text,
		At:        now.UTC(),
	}
	dctx, cancel := context.WithTimeout(ctx, mainDecisionSendTimeout)
	defer cancel()
	if !s.relayOrQueue(dctx, cfg.Main, msg) {
		return false
	}
	// Record ONLY after actual delivery or durable queueing, storing substantive content + options + exact round.
	s.recordLeaderAutoRelay(leaderID, makeLeaderMainRecord(now, leaderSourceNeedsUser, probe.String(), direction, t.ID, "", reviewAt, summary, optLabels))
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
