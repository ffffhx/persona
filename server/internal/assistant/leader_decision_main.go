package assistant

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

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

type leaderMainRecord struct {
	At      time.Time
	Text    string
	TodoID  string
	IxID    string
	Summary string
	Tokens  map[string]struct{}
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
func (s *Service) recordLeaderMainSend(from, text string, now time.Time) {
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
	b.sentToMain[from] = append(b.sentToMain[from], makeLeaderMainRecord(now, text, "", "", ""))
}

// alreadyRelayedLeaderDecision reports whether an automatic leader_decision relay already delivered/queued the same
// decision from leader from to the main conversation recently, so a redundant conversation_send can be deduplicated.
func (s *Service) alreadyRelayedLeaderDecision(from, text string, now time.Time) bool {
	if from == "" || strings.TrimSpace(text) == "" {
		return false
	}
	tokens := decisionTokens(text)
	b := &s.leaderDecisions
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pruneLocked(now)
	for _, rec := range b.relayedMain[from] {
		if leaderDecisionMatches(rec, "", "", text, tokens) {
			return true
		}
	}
	return false
}

// leaderAlreadySentToMain reports whether leader from already sent a matching conversation_send to main recently
// (either recorded in memory or currently waiting in main's relay queue).
func (s *Service) leaderAlreadySentToMain(mainID, from, todoID, ixID, summary, fullText string, now time.Time) bool {
	if from == "" {
		return false
	}
	probe := strings.TrimSpace(summary + "\n" + fullText)
	tokens := decisionTokens(probe)
	b := &s.leaderDecisions
	b.mu.Lock()
	b.pruneLocked(now)
	for _, rec := range b.sentToMain[from] {
		if leaderDecisionMatches(rec, todoID, ixID, probe, tokens) {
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
				rec := makeLeaderMainRecord(m.At, m.Text, "", "", "")
				if leaderDecisionMatches(rec, todoID, ixID, probe, tokens) {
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

func makeLeaderMainRecord(at time.Time, text, todoID, ixID, summary string) leaderMainRecord {
	combined := strings.TrimSpace(summary + "\n" + text)
	return leaderMainRecord{
		At:      at,
		Text:    text,
		TodoID:  todoID,
		IxID:    ixID,
		Summary: summary,
		Tokens:  decisionTokens(combined),
	}
}

func leaderDecisionMatches(rec leaderMainRecord, todoID, ixID, probe string, probeTokens map[string]struct{}) bool {
	if todoID != "" && (rec.TodoID == todoID || strings.Contains(rec.Text, todoID)) {
		return true
	}
	if rec.TodoID != "" && strings.Contains(probe, rec.TodoID) {
		return true
	}
	if ixID != "" && (rec.IxID == ixID || strings.Contains(rec.Text, ixID)) {
		return true
	}
	if rec.IxID != "" && strings.Contains(probe, rec.IxID) {
		return true
	}
	if s := normalizeDecisionCore(rec.Summary); len([]rune(s)) >= 4 {
		if p := normalizeDecisionCore(probe); strings.Contains(p, s) {
			return true
		}
	}
	if len(rec.Tokens) == 0 || len(probeTokens) == 0 {
		return false
	}
	inter := 0
	for tok := range probeTokens {
		if _, ok := rec.Tokens[tok]; ok {
			inter++
		}
	}
	if inter < 3 {
		return false
	}
	smaller := min(len(rec.Tokens), len(probeTokens))
	return float64(inter)/float64(smaller) >= 0.35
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

// decisionTokens extracts normalized ASCII words (len >= 2) and adjacent CJK bigrams for lightweight semantic
// deduplication between a leader's conversation_send and its ask_user / needs_user decision.
func decisionTokens(s string) map[string]struct{} {
	out := map[string]struct{}{}
	var word []rune
	var cjk []rune
	flushWord := func() {
		if len(word) >= 2 {
			out[string(word)] = struct{}{}
		}
		word = word[:0]
	}
	flushCJK := func() {
		for i := 0; i+1 < len(cjk); i++ {
			out[string(cjk[i:i+2])] = struct{}{}
		}
		cjk = cjk[:0]
	}
	for _, r := range strings.ToLower(s) {
		switch {
		case unicode.In(r, unicode.Han):
			flushWord()
			cjk = append(cjk, r)
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-':
			flushCJK()
			word = append(word, r)
		default:
			flushWord()
			flushCJK()
		}
	}
	flushWord()
	flushCJK()
	return out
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
	var probe strings.Builder
	var qs []prompts.LeaderDecisionQuestion
	for _, q := range ix.Questions {
		probe.WriteString(q.Question)
		probe.WriteByte('\n')
		pq := prompts.LeaderDecisionQuestion{
			Question:    clip(oneLine(q.Question), 200),
			MultiSelect: q.MultiSelect,
		}
		for _, o := range q.Options {
			probe.WriteString(o.Label)
			probe.WriteByte(' ')
			pq.Options = append(pq.Options, prompts.LeaderDecisionOption{
				Label:       clip(oneLine(o.Label), 80),
				Detail:      clip(oneLine(o.Description), 160),
				Recommended: q.Recommend != "" && o.Label == q.Recommend,
			})
		}
		qs = append(qs, pq)
	}
	if s.leaderAlreadySentToMain(cfg.Main, leaderID, todoID, ix.ID, summary, probe.String(), now) {
		s.logf("leader %s ask_user %s: skipped main relay (already sent via conversation_send)", short(leaderID), ix.ID)
		return false
	}
	if !s.claimLeaderDecisionKey("ask:"+ix.ID, now) {
		return false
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
		Questions:     qs,
		Deadline:      deadline,
	})
	s.recordLeaderAutoRelay(leaderID, makeLeaderMainRecord(now, probe.String()+"\n"+text, todoID, ix.ID, summary))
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
	reason := clip(oneLine(cmp.Or(strings.TrimSpace(in.Reason), strings.TrimSpace(in.Decision.Reason), strings.TrimSpace(in.Note))), 160)
	summary := cmp.Or(reason, clip(oneLine(t.Title), 80))
	rec := cmp.Or(strings.TrimSpace(in.Recommend), strings.TrimSpace(in.Decision.Recommend))
	opts := in.Decision.Options
	var probe strings.Builder
	probe.WriteString(t.ID)
	probe.WriteByte('\n')
	probe.WriteString(t.Title)
	probe.WriteByte('\n')
	probe.WriteString(reason)
	probe.WriteByte('\n')
	var pOpts []prompts.LeaderDecisionOption
	for _, o := range opts {
		probe.WriteString(o.Label)
		probe.WriteByte(' ')
		probe.WriteString(o.LeadsTo)
		probe.WriteByte('\n')
		pOpts = append(pOpts, prompts.LeaderDecisionOption{
			Label:       clip(oneLine(o.Label), 80),
			Detail:      clip(oneLine(o.LeadsTo), 160),
			Recommended: rec != "" && o.Label == rec,
		})
	}
	if len(pOpts) == 0 && rec != "" {
		pOpts = append(pOpts, prompts.LeaderDecisionOption{Label: clip(oneLine(rec), 80), Recommended: true})
	}
	if s.leaderAlreadySentToMain(cfg.Main, leaderID, t.ID, "", summary, probe.String(), now) {
		s.logf("leader %s task %s needs_user: skipped main relay (already sent via conversation_send)", short(leaderID), t.ID)
		return false
	}
	if !s.claimMainLeaderDecision(ctx, t.ID) {
		return false
	}
	direction := s.leaderDirectionLabel(ctx, leaderID, t.Project)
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
	s.recordLeaderAutoRelay(leaderID, makeLeaderMainRecord(now, probe.String()+"\n"+text, t.ID, "", summary))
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
