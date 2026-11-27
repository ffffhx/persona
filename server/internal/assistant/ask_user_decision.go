package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
)

// askUserRecordedDecision describes a supervised task's pending needs_user decision
// automatically settled from an owner's ask_user answer.
type askUserRecordedDecision struct {
	TodoID string
	Option string
}

type pendingTaskDecision struct {
	todo Todo
	ask  acceptAsk
}

// recordAskUserDecisions settles any pending needs_user task decision that unambiguously
// corresponds to an owner's answer on ask_user interaction ix. It uses decisionTold (record
// only, no duplicate agent_send) because the asking conversation receives the answer right
// away and handles any agent follow-up itself.
func (s *Service) recordAskUserDecisions(ctx context.Context, machine, self string, ix proto.Interaction, r proto.Resolution) []askUserRecordedDecision {
	if ix.ToolName != "ask_user" || r.Cancel || r.Dismiss || len(r.Answers) == 0 || r.AnsweredBy != "" || r.Remembered {
		return nil
	}
	candidates := s.pendingTaskDecisionsFor(ctx, self)
	if len(candidates) == 0 {
		return nil
	}
	topTodoID, perQuestionTodoID := parseAskUserTodoIDs(ix.ToolInput, len(ix.Questions))
	settled := map[string]bool{}
	var recorded []askUserRecordedDecision
	for qi, q := range ix.Questions {
		ans, ok := r.Answers[q.Question]
		ans = strings.TrimSpace(ans)
		if !ok || ans == "" {
			continue
		}
		explicitID := ""
		if qi < len(perQuestionTodoID) && perQuestionTodoID[qi] != "" {
			explicitID = perQuestionTodoID[qi]
		} else if len(ix.Questions) == 1 {
			explicitID = topTodoID
		}
		var (
			bestTodo   string
			bestOption string
			bestScore  int
			tied       bool
		)
		for _, c := range candidates {
			if settled[c.todo.ID] {
				continue
			}
			opt, score := scoreAskUserDecisionCandidate(q, ans, explicitID, c.todo, c.ask)
			if score == 0 || opt == "" {
				continue
			}
			switch {
			case score > bestScore:
				bestTodo, bestOption, bestScore, tied = c.todo.ID, opt, score, false
			case score == bestScore:
				tied = true
			}
		}
		if bestScore == 0 || tied {
			continue
		}
		taken, err := s.decisionTold(ctx, bestTodo, bestOption, machine, self, ans)
		if err != nil {
			s.logf("ask_user %s: record decision on task %s: %v", ix.ID, bestTodo, err)
			continue
		}
		if !taken {
			continue
		}
		settled[bestTodo] = true
		recorded = append(recorded, askUserRecordedDecision{TodoID: bestTodo, Option: bestOption})
		s.logf("ask_user %s: automatically recorded owner's answer %q on task %s", ix.ID, bestOption, bestTodo)
	}
	return recorded
}

func formatAskUserRecordedDecisions(recorded []askUserRecordedDecision) string {
	if len(recorded) == 0 {
		return ""
	}
	var b strings.Builder
	for _, rec := range recorded {
		fmt.Fprintf(&b, "Recorded on task %s as %q (no longer needs_user; not sent to its agent yet).\n", rec.TodoID, rec.Option)
	}
	return b.String()
}

// pendingTaskDecisionsFor snapshots all open needs_user task decisions that conversation self
// is authorized to record (same authorization rule as task_decided).
func (s *Service) pendingTaskDecisionsFor(ctx context.Context, self string) []pendingTaskDecision {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		s.logf("ask_user: load tasks for decision matching: %v", err)
		return nil
	}
	type rawAsk struct {
		id  string
		ask acceptAsk
	}
	b := &s.accept
	b.mu.Lock()
	if !s.loadAcceptLocked(ctx) {
		b.mu.Unlock()
		return nil
	}
	var open []rawAsk
	for id, a := range b.asks {
		if a == nil || !decideAsk(a) || a.AskedAt.IsZero() || !a.AcceptedAt.IsZero() || !a.RecheckAt.IsZero() || len(a.Options) == 0 {
			continue
		}
		open = append(open, rawAsk{id: id, ask: *a})
	}
	b.mu.Unlock()
	if len(open) == 0 {
		return nil
	}
	var out []pendingTaskDecision
	for _, x := range open {
		t, ok := s.todoNow(x.id)
		if !ok || t.DoneAt != nil || t.Supervision == nil || t.Supervision.state(t) != reviewNeedsUser {
			continue
		}
		if acceptAskStale(&x.ask, t) || acceptAskEnded(&x.ask, t) || ownerDecisionReturned(t.Supervision) {
			continue
		}
		if !s.canRecordTaskDecision(ctx, self, t) {
			continue
		}
		out = append(out, pendingTaskDecision{todo: t, ask: x.ask})
	}
	return out
}

func parseAskUserTodoIDs(raw json.RawMessage, n int) (string, []string) {
	if len(raw) == 0 {
		return "", nil
	}
	var a struct {
		TodoID    string `json:"todo_id"`
		Questions []struct {
			TodoID string `json:"todo_id"`
		} `json:"questions"`
	}
	if json.Unmarshal(raw, &a) != nil {
		return "", nil
	}
	perQ := make([]string, n)
	for i := 0; i < n && i < len(a.Questions); i++ {
		perQ[i] = strings.TrimSpace(a.Questions[i].TodoID)
	}
	return strings.TrimSpace(a.TodoID), perQ
}

func scoreAskUserDecisionCandidate(q proto.Question, ans, explicitTodoID string, t Todo, a acceptAsk) (string, int) {
	opt := matchAskUserDecisionOption(ans, a.Options)
	if opt == "" {
		return "", 0
	}
	if explicitTodoID != "" {
		if explicitTodoID == t.ID {
			return opt, 1000
		}
		return "", 0
	}
	if t.ID != "" && (strings.Contains(q.Question, t.ID) || strings.Contains(q.Header, t.ID)) {
		return opt, 900
	}
	matchedOpts := map[string]bool{}
	hasDistinctiveOpt := false
	for _, qo := range q.Options {
		if label := matchAskUserDecisionOption(qo.Label, a.Options); label != "" {
			matchedOpts[label] = true
			if !isGenericDecisionOption(label) {
				hasDistinctiveOpt = true
			}
		}
	}
	textScore := askUserDecisionTextScore(q.Question, q.Header, t.Title, a.Reason)
	optScore := 0
	switch {
	case len(matchedOpts) == len(a.Options) && len(matchedOpts) >= 2:
		if hasDistinctiveOpt {
			optScore = 80
		} else {
			optScore = 20
		}
	case len(matchedOpts) >= 2:
		if hasDistinctiveOpt {
			optScore = 50
		} else {
			optScore = 10
		}
	}
	// Require either substantive question/title/reason correspondence, or a complete match of
	// all distinctive (non-generic) options, so unrelated confirm/cancel questions never settle a task.
	if textScore == 0 && !(len(matchedOpts) == len(a.Options) && len(matchedOpts) >= 2 && hasDistinctiveOpt) {
		return "", 0
	}
	return opt, textScore + optScore
}

// matchAskUserDecisionOption maps an ask_user option label or user answer to the unique
// matching DecisionOption.Label, tolerating whitespace/punctuation/case differences, trailing
// "(Recommended)" / "（推荐）" markers, and optional leading list prefixes like "A." or "1.".
func matchAskUserDecisionOption(text string, options []DecisionOption) string {
	candidates := normalizedOptionForms(text)
	if len(candidates) == 0 {
		return ""
	}
	chosen := -1
	for i, o := range options {
		optForms := normalizedOptionForms(o.Label)
		matched := false
		for _, cf := range candidates {
			if slices.Contains(optForms, cf) {
				matched = true
				break
			}
		}
		if matched {
			if chosen >= 0 && chosen != i {
				return ""
			}
			chosen = i
		}
	}
	if chosen < 0 {
		return ""
	}
	return options[chosen].Label
}

var recommendedSuffixes = []string{
	"(recommended)",
	"（recommended）", // i18n-ignore: input matching suffix
	"(推荐)",          // i18n-ignore: input matching suffix
	"（推荐）",          // i18n-ignore: input matching suffix
	"[recommended]",
	"[推荐]",          // i18n-ignore: input matching suffix
}

func normalizedOptionForms(raw string) []string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	var forms []string
	add := func(v string) {
		if norm := normalizeDecisionComparable(v); norm != "" && !slices.Contains(forms, norm) {
			forms = append(forms, norm)
		}
	}
	add(s)
	stripped := stripRecommendedSuffix(s)
	add(stripped)
	if noPrefix := stripOptionListPrefix(stripped); noPrefix != stripped {
		add(noPrefix)
	}
	if noPrefix := stripOptionListPrefix(s); noPrefix != s {
		add(noPrefix)
	}
	return forms
}

func stripRecommendedSuffix(s string) string {
	for {
		trimmed := strings.TrimSpace(s)
		lower := strings.ToLower(trimmed)
		cut := false
		for _, suffix := range recommendedSuffixes {
			if strings.HasSuffix(lower, suffix) {
				trimmed = strings.TrimSpace(trimmed[:len(trimmed)-len(suffix)])
				s = trimmed
				cut = true
				break
			}
		}
		if !cut {
			return trimmed
		}
	}
}

func stripOptionListPrefix(s string) string {
	trimmed := strings.TrimSpace(s)
	if len(trimmed) < 3 {
		return trimmed
	}
	r, size := utf8.DecodeRuneInString(trimmed)
	isMarker := (r >= 'A' && r <= 'D') || (r >= 'a' && r <= 'd') || (r >= '1' && r <= '4')
	if !isMarker {
		return trimmed
	}
	rest := trimmed[size:]
	sep, sepSize := utf8.DecodeRuneInString(rest)
	switch sep {
	case '.', ':', '：', '、', ')', '）', ']', '-':
		after := strings.TrimSpace(rest[sepSize:])
		if after != "" {
			return after
		}
	}
	return trimmed
}

func normalizeDecisionComparable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsPunct(r) {
			return -1
		}
		return unicode.ToLower(r)
	}, s)
}

var genericDecisionOptions = map[string]bool{
	"是": true, "否": true, "确认": true, "取消": true, "继续": true, "停止": true, // i18n-ignore: input matching tokens
	"同意": true, "拒绝": true, "好": true, "好的": true, "行": true, "不行": true, // i18n-ignore: input matching tokens
	"要": true, "不要": true, "可以": true, "不可以": true, "保留": true, "删除": true, // i18n-ignore: input matching tokens
	"跳过": true, "重试": true, "通过": true, "不通过": true, "执行": true, "放弃": true, // i18n-ignore: input matching tokens
	"yes": true, "no": true, "ok": true, "okay": true, "confirm": true, "cancel": true,
	"continue": true, "stop": true, "approve": true, "reject": true, "allow": true, "deny": true,
	"skip": true, "retry": true, "keep": true, "delete": true, "proceed": true, "abort": true,
	"pass": true, "fail": true,
}

func isGenericDecisionOption(label string) bool {
	norm := normalizeDecisionComparable(stripRecommendedSuffix(label))
	return genericDecisionOptions[norm]
}

func askUserDecisionTextScore(question, header, title, reason string) int {
	qNorm := normalizeDecisionComparable(question + " " + header)
	if qNorm == "" {
		return 0
	}
	rNorm := normalizeDecisionComparable(reason)
	if rNorm != "" && utf8.RuneCountInString(rNorm) >= 4 && !isBoilerplateText(reason) {
		if strings.Contains(qNorm, rNorm) || (utf8.RuneCountInString(qNorm) >= 4 && strings.Contains(rNorm, qNorm)) {
			return 300
		}
	}
	tNorm := normalizeDecisionComparable(title)
	if tNorm != "" && utf8.RuneCountInString(tNorm) >= 4 && !isBoilerplateText(title) && strings.Contains(qNorm, tNorm) {
		return 200
	}
	qTokens := decisionContentTokens(question + " " + header)
	if len(qTokens) == 0 {
		return 0
	}
	if tokensOverlapEnough(qTokens, decisionContentTokens(reason)) || tokensOverlapEnough(qTokens, decisionContentTokens(title)) {
		return 100
	}
	return 0
}

var boilerplateTokens = map[string]bool{
	"the": true, "and": true, "for": true, "with": true, "from": true, "that": true,
	"this": true, "should": true, "would": true, "could": true, "please": true,
	"confirm": true, "cancel": true, "continue": true, "proceed": true, "choose": true,
	"option": true, "options": true, "decide": true, "decision": true, "want": true,
	"是否": true, "还是": true, "确定": true, "确认": true, "继续": true, "取消": true, // i18n-ignore: input matching stop-words
	"需要": true, "可以": true, "请问": true, "怎么": true, "如何": true, "选择": true, // i18n-ignore: input matching stop-words
	"要不": true, "不要": true, "是否要": true, "要不要": true, "选哪": true, "哪个": true, // i18n-ignore: input matching stop-words
}

func isBoilerplateText(s string) bool {
	return len(decisionContentTokens(s)) == 0
}

func tokensOverlapEnough(qTokens, targetTokens map[string]bool) bool {
	if len(qTokens) == 0 || len(targetTokens) == 0 {
		return false
	}
	overlap := 0
	for tok := range targetTokens {
		if qTokens[tok] {
			overlap++
		}
	}
	if overlap < 2 {
		return false
	}
	return overlap >= 4 || overlap*10 >= len(targetTokens)*4
}

// decisionContentTokens extracts meaningful ASCII/alphanumeric words and CJK bigrams,
// ignoring generic question/confirmation boilerplate.
func decisionContentTokens(s string) map[string]bool {
	out := map[string]bool{}
	var word []rune
	var cjk []rune
	flushWord := func() {
		if len(word) >= 2 {
			tok := string(word)
			if !boilerplateTokens[tok] {
				out[tok] = true
			}
		}
		word = word[:0]
	}
	flushCJK := func() {
		for i := 0; i+1 < len(cjk); i++ {
			bg := string(cjk[i : i+2])
			if !boilerplateTokens[bg] {
				out[bg] = true
			}
		}
		cjk = cjk[:0]
	}
	for _, r := range s {
		switch {
		case unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana):
			flushWord()
			cjk = append(cjk, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			flushCJK()
			word = append(word, unicode.ToLower(r))
		default:
			flushWord()
			flushCJK()
		}
	}
	flushWord()
	flushCJK()
	return out
}
