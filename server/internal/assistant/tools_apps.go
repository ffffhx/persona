package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// The tools on the knowledge base, which is the assistant's own (kb_*, kb.go), and on what the hub keeps: its
// interaction queue (interaction_answer) and its inbox (inbox_draft), apps that take and return data (app.call
// interactions / inbox). The arguments, the rules and what the model reads are here.

// ---- kb_* (prompts/mcp/kb) ----

func (s *Service) toolKB(ctx context.Context, name string, args json.RawMessage) (string, error) {
	e, err := s.kbGet(ctx)
	if err != nil {
		return "", err
	}
	switch name {
	case "kb_search":
		a := struct {
			Query    string `json:"query"`
			Kind     string `json:"kind"`
			Messages *bool  `json:"messages"`
			Limit    int    `json:"limit"`
		}{}
		_ = json.Unmarshal(args, &a)
		if a.Limit <= 0 {
			a.Limit = 40
		}
		messages, limit := a.Messages == nil || *a.Messages, min(a.Limit, 200)
		var hits []kb.Hit
		switch {
		case a.Kind == "":
			hits = e.Search(a.Query, messages, limit, profileSkip(ctx)...)
		case kbRPCKind(a.Kind):
			hits = e.SearchKind(a.Query, a.Kind, messages, limit, profileSkip(ctx)...)
		default:
			return "", fmt.Errorf("kind %q: one of projects, chats, people, docs, meetings, events, recordings, topics", a.Kind)
		}
		if len(hits) == 0 {
			// A neutral, localized line: it can be relayed to the owner, so it never names the store's disk path.
			l := s.lang(ctx)
			if strings.TrimSpace(a.Query) == "" {
				return i18n.T(l, "assistant-kb_tools.search_empty_no_query"), nil
			}
			return i18n.T(l, "assistant-kb_tools.search_empty", i18n.Args{"query": a.Query}), nil
		}
		var b strings.Builder
		for _, hit := range hits {
			fmt.Fprintf(&b, "%s: %s\n", hit.Path, hit.Line)
		}
		return b.String(), nil
	case "kb_list":
		var a struct {
			Kind, Tag string
			Limit     int
		}
		_ = json.Unmarshal(args, &a)
		if a.Limit <= 0 {
			a.Limit = 30
		}
		items := e.List(a.Kind, a.Tag)
		if a.Kind == kb.KindRecording {
			items = s.recordingLines(ctx, e, items, a.Limit)
		}
		if len(items) > a.Limit {
			items = items[:a.Limit]
		}
		if a.Kind == kb.KindMeeting || a.Kind == kb.KindEvent { // when it is (or was), so "last week's" can be told
			loc := s.location(ctx)
			for i, x := range items {
				if !x.Updated.IsZero() {
					items[i].Extra = strings.TrimSpace(x.Updated.In(loc).Format("2006-01-02 15:04") + " " + x.Extra)
				}
			}
		}
		if len(items) == 0 {
			return i18n.T(s.lang(ctx), "assistant-kb_tools.list_empty"), nil
		}
		return formatKBListItems(items), nil
	case "kb_get":
		var a struct{ Kind, ID string }
		_ = json.Unmarshal(args, &a)
		id := a.ID
		if a.Kind == kb.KindProject { // a project by its name too
			if p := e.FindProject(id); p != nil {
				id = p.Slug
			}
		}
		d, err := e.Get(a.Kind, id, 12000)
		if err != nil {
			return "", fmt.Errorf("%s/%s: %w", a.Kind, a.ID, err)
		}
		// meta.json as the file has it (one edited by hand into something else: its text, as it is), a project's people
		// folded to the first few (kb_get_fit.go).
		meta, folded := []byte(d.Meta), ""
		if a.Kind == kb.KindProject {
			meta, folded = foldPeople(meta, d.Links, filepath.Join(d.Path, "meta.json"))
		}
		var indented bytes.Buffer
		if json.Valid(meta) && json.Indent(&indented, bytes.TrimSpace(meta), "", "  ") == nil {
			meta = append(indented.Bytes(), '\n')
		}
		var b strings.Builder
		fmt.Fprintf(&b, "Path: %s\n\nmeta.json:\n%s%s\n", d.Path, meta, folded)
		if d.Summary != "" {
			fmt.Fprintf(&b, "\nsummary.md:\n%s\n", d.Summary)
		}
		if len(d.Log) > 0 {
			fmt.Fprintf(&b, "\nlog.md (latest):\n%s\n", strings.Join(d.Log, "\n"))
		}
		if len(d.Moments) > 0 {
			loc := s.location(ctx)
			b.WriteString("\n公司圈 posts about it (full text: moments/posts/<id>.md):\n")
			for _, m := range d.Moments {
				fmt.Fprintf(&b, "- %s %s · %d comments · %s — %s\n", m.ID, m.At.In(loc).Format("2006-01-02"), m.Comments, m.Note, m.Text)
			}
		}
		if len(d.Minutes) > 0 { // a meeting's minutes, before the transcript the 12k cut may end early
			var m kb.Minutes
			if json.Unmarshal(d.Minutes, &m) == nil && m.Markdown != "" {
				fmt.Fprintf(&b, "\nminutes.md:\n%s\n", m.Markdown)
				b.WriteString(s.minutesActionLines(ctx, d.ID, &m))
			}
		}
		if len(d.Recap) > 0 { // an all-day recording's recap (kb_day.go): a whole day's transcript is far past the cut
			var rc kb.DayRecap
			if json.Unmarshal(d.Recap, &rc) == nil && rc.Markdown != "" {
				fmt.Fprintf(&b, "\nrecap.md:\n%s\n", rc.Markdown)
				b.WriteString(s.recapActionLines(ctx, d.ID, &rc))
			}
		}
		// A meeting's photos, their words (photos.md): after the minutes' action items, before the transcript.
		if a.Kind == kb.KindRecording {
			if photos := e.PhotosMarkdown(d.ID); photos != "" {
				fmt.Fprintf(&b, "\nphotos.md:\n%s", photos)
			}
		}
		if a.Kind == kb.KindMeeting || a.Kind == kb.KindEvent {
			b.WriteString(s.recordingsAt(ctx, e, a.Kind, d.ID))
		}
		var trimmed struct {
			At   *time.Time `json:"trimmed_at"`
			Kind string     `json:"kind"`
		}
		switch {
		case a.Kind != kb.KindRecording || json.Unmarshal(d.Meta, &trimmed) != nil || trimmed.At == nil:
		case trimmed.Kind == kb.RecordingDay:
			fmt.Fprintf(&b, "\ntranscript.md: expired %s (assistant.recording_days); only the recap above is kept, until "+
				"assistant.minutes_days after the day (0 means forever, the default), and it can't be written again.\n", trimmed.At.In(s.location(ctx)).Format("2006-01-02"))
		default:
			fmt.Fprintf(&b, "\ntranscript.md: expired %s (assistant.recording_days); only the minutes above are kept, until "+
				"assistant.minutes_days after the meeting (0 means forever, the default), and they can't be made again.\n", trimmed.At.In(s.location(ctx)).Format("2006-01-02"))
		}
		switch {
		case d.Recent != "" && a.Kind == kb.KindRecording:
			fmt.Fprintf(&b, "\ntranscript.md:\n%s\n", d.Recent)
		case d.Recent != "":
			fmt.Fprintf(&b, "\nMessages, last 7 days:\n%s\n", d.Recent)
		}
		return fitKBGet(b.String(), d.Path), nil
	case "kb_update":
		if e.Store.ReadOnly() {
			return "", kb.ErrReadOnly
		}
		var a struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
			kb.UserUpdate
		}
		if err := json.Unmarshal(args, &a); err != nil {
			return "", err
		}
		if a.LockLists == nil { // a removal keeps out just that link; locking a whole list is the user's choice in the app
			a.LockLists = new(false)
		}
		ignored := kb.UserUnsupported(a.Kind, a.UserUpdate)
		id, err := e.ApplyUser(a.Kind, a.ID, a.UserUpdate)
		if err != nil {
			return "", err
		}
		if a.Unmerge {
			return "Unmerged " + a.Kind + "/" + id + ".", nil
		}
		out := "Saved " + a.Kind + "/" + id + "."
		for _, f := range ignored { // said, so the model does not take a dropped field for written
			out += "\nNot saved: " + f.Field + " (" + f.Reason + ")."
		}
		return out, nil
	}
	return "", fmt.Errorf("unknown tool %s", name)
}

func formatKBListItems(items []kb.Entry) string {
	var b strings.Builder
	for _, x := range items {
		fmt.Fprintf(&b, "- %s · %s [%s 相关%d] %s %s%s\n", x.ID, x.Name, orDash(x.Importance), x.Relevance,
			strings.Join(x.Tags, ","), x.Extra, prefix(" — ", x.OneLine))
	}
	return b.String()
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func prefix(p, s string) string {
	if s == "" {
		return ""
	}
	return p + s
}

// ---- interaction_answer (prompts/mcp/agents) ----

// toolInteractionAnswer answers another agent's question for the user (docs/assistant/assistant.md). Only a question may be
// answered here: a permission, a plan and a terminal dialog are the user's to decide, and an assistant conversation
// (this one among them) is never answered by the assistant.
func (s *Service) toolInteractionAnswer(ctx context.Context, self string, args json.RawMessage) (string, error) {
	var a struct {
		Machine       string          `json:"machine"`
		SessionID     string          `json:"session_id"`
		InteractionID string          `json:"interaction_id"`
		Answers       json.RawMessage `json:"answers"`
		Reason        string          `json:"reason"`
	}
	_ = json.Unmarshal(args, &a)
	am, c, err := s.findAgent(ctx, a.Machine, a.SessionID)
	if err != nil {
		return "", err
	}
	isMainAnsweringLeader := c.Assistant && c.SessionID != self && s.isMain(ctx, self) && s.isLeader(ctx, c.SessionID)
	if (c.Assistant && !isMainAnsweringLeader) || c.SessionID == self {
		return "", errors.New("that interaction belongs to an assistant conversation; only the user answers it")
	}
	id := strings.TrimSpace(a.InteractionID)
	var got struct {
		Interaction proto.Interaction `json:"interaction"`
		OK          bool              `json:"ok"`
		Status      string            `json:"status"`
	}
	directLocal := false
	if err := s.appCall(ctx, AppInteractions, assistantwire.InteractionsGet, map[string]any{"interaction_id": id}, &got); err != nil {
		return "", err
	}
	if !got.OK && got.Status == "" && isMainAnsweringLeader {
		// Brief race window before askOnPhone registers a brand-new ask_user card in the fleet queue, or unit tests
		// without a fleet queue: check s.questions directly.
		s.questions.mu.Lock()
		q := s.questions.m[id]
		s.questions.mu.Unlock()
		if q != nil && q.ix.ToolName == "ask_user" && q.ix.Kind == proto.IxQuestion {
			got.Interaction, got.OK, directLocal = q.ix, true, true
		}
	}
	if !got.OK {
		return "", interactionEnded(id, got.Status)
	}
	ix := got.Interaction
	if isMainAnsweringLeader {
		if ix.ToolName != "ask_user" {
			return "", errors.New("that interaction belongs to an assistant conversation; only the user answers it")
		}
		if isIrreversibleAsk(ix) {
			return "", fmt.Errorf("interaction %s is marked irreversible (reversible=false): only the user may confirm it directly on the ask_user card", ix.ID)
		}
		if ix.CreatedAt.IsZero() || !s.ownerSpokeAfter(ctx, self, ix.CreatedAt) {
			return "", fmt.Errorf("cannot answer leader interaction %s before the owner replies in the main conversation; wait for the owner's reply first", ix.ID)
		}
	}
	if ix.Kind == proto.IxScreen {
		// A terminal dialog (Claude's Bypass Permissions confirmation, a safety check): its card offers the user its
		// choices; it is never answered for them.
		return "", fmt.Errorf("interaction %s is a screen (a terminal dialog), only the user can answer it in the app, where its card offers its choices", ix.ID)
	}
	if ix.Kind != proto.IxQuestion {
		return "", fmt.Errorf("interaction %s is a %s (approval), only the user can answer it in the app", ix.ID, ix.Kind)
	}
	if ix.MachineID != am.ID || ix.SessionID != c.SessionID {
		return "", fmt.Errorf("interaction %s belongs to another agent: machine=%s session_id=%s", ix.ID, ix.MachineID, ix.SessionID)
	}
	if time.Now().After(ix.ExpiresAt) {
		return "", fmt.Errorf("interaction %s expired", ix.ID)
	}
	var answers map[string]string
	if isMainAnsweringLeader {
		answers, err = leaderAskAnswers(ix, a.Answers)
	} else {
		answers, err = interactionAnswers(ix, a.Answers)
	}
	if err != nil {
		return "", err
	}
	// A card handed to this conversation before the user (ask_route.go): its answer is the task's decision.
	todo, routed := s.routedTo(ix.ID, self, s.isMain(ctx, self))
	if directLocal {
		rawAns, _ := json.Marshal(proto.Resolution{Answers: answers, AnsweredBy: proto.AnsweredByAssistant, Reason: clip(oneLine(a.Reason), 120)})
		if _, err := s.Action(ctx, Action{ActionID: "act_" + randomHex(6), SessionID: ix.SessionID, Op: "answer", InteractionID: ix.ID, InteractionVersion: 1, Answer: rawAns}); err != nil {
			return "", err
		}
	} else {
		var res struct {
			OK     bool   `json:"ok"`
			Status string `json:"status"`
		}
		if err := s.appCall(ctx, AppInteractions, assistantwire.InteractionsAnswer, map[string]any{"machine_id": ix.MachineID,
			"session_id": ix.SessionID, "interaction_id": ix.ID, "answers": answers, "reason": clip(oneLine(a.Reason), 120)}, &res); err != nil {
			return "", err
		}
		if !res.OK {
			return "", interactionEnded(ix.ID, res.Status)
		}
	}
	if routed {
		s.askAnswered(ctx, todo, self, ix, answers, a.Reason)
	}
	var b strings.Builder
	b.WriteString("Answered for the user:\n")
	for _, q := range ix.Questions {
		fmt.Fprintf(&b, "- %s → %s\n", q.Question, answers[q.Question])
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

// interactionEnded says how an interaction that is no longer pending ended (status, from the hub's history), or that
// there is none.
func interactionEnded(id, status string) error {
	switch status {
	case "resolved":
		return fmt.Errorf("interaction %s was already answered", id)
	case "dismissed":
		return fmt.Errorf("interaction %s was dismissed", id)
	case "expired":
		return fmt.Errorf("interaction %s expired", id)
	case "cancelled":
		return fmt.Errorf("interaction %s was cancelled", id)
	}
	return fmt.Errorf("no pending interaction %s (use agents_list)", id)
}

// interactionAnswers checks a question's answers against the questions themselves: every question answered, by the
// wording it was asked, with options it offers (an option written out with its description counts as its label,
// optionLabel). A multi-select takes several labels and becomes the app's own form, "A, B". Free text is refused: the
// user answers that in the app, or through agent_send.
func interactionAnswers(ix proto.Interaction, args json.RawMessage) (map[string]string, error) {
	var raw map[string]json.RawMessage
	if len(args) == 0 || json.Unmarshal(args, &raw) != nil {
		return nil, fmt.Errorf("answers is required: an object of question → option label")
	}
	asked := map[string]bool{}
	for _, q := range ix.Questions {
		asked[q.Question] = true
	}
	for k := range raw {
		if !asked[k] {
			return nil, fmt.Errorf("%q is not a question this interaction asks; it asks: %s", k, askedQuestions(ix))
		}
	}
	answers := make(map[string]string, len(ix.Questions))
	for _, q := range ix.Questions {
		v, ok := raw[q.Question]
		if !ok {
			return nil, fmt.Errorf("every question needs an answer, %q has none (options: %s)", q.Question, optionLabels(q))
		}
		var one string
		var many []string
		if json.Unmarshal(v, &many) != nil {
			if json.Unmarshal(v, &one) != nil {
				return nil, fmt.Errorf("%q takes an option label or an array of them (options: %s)", q.Question, optionLabels(q))
			}
			if !q.MultiSelect {
				answers[q.Question] = optionLabel(q, one)
			} else {
				many = []string{one}
			}
		}
		if many != nil {
			if !q.MultiSelect && len(many) > 1 {
				return nil, fmt.Errorf("%q takes one option; pick one of: %s", q.Question, optionLabels(q))
			}
			for i, a := range many {
				many[i] = optionLabel(q, a)
			}
			answers[q.Question] = strings.Join(many, ", ")
		}
		if err := checkOptions(q, answers[q.Question]); err != nil {
			return nil, err
		}
	}
	return answers, nil
}

// leaderAskAnswers validates answers when the main conversation relays the owner's reply to a leader conversation's
// ask_user card: option labels are normalized with optionLabel, non-empty free-text answers from the owner are
// sanitized (single-line, <= maxLeaderAskAnswerRunes) and accepted, and question keys match exact, oneLine, or
// clipped forms back to the original question wording.
func leaderAskAnswers(ix proto.Interaction, args json.RawMessage) (map[string]string, error) {
	var raw map[string]json.RawMessage
	if len(args) == 0 || json.Unmarshal(args, &raw) != nil {
		return nil, fmt.Errorf("answers is required: an object of question → option label or owner's reply")
	}
	resolveKey := func(k string) (string, bool) {
		for _, q := range ix.Questions {
			if q.Question == k {
				return q.Question, true
			}
		}
		trimmed := strings.TrimSpace(k)
		var matched string
		for _, q := range ix.Questions {
			one := oneLine(q.Question)
			clipped := clip(one, 200)
			if trimmed == strings.TrimSpace(q.Question) || trimmed == one || trimmed == clipped {
				if matched != "" && matched != q.Question {
					return "", false
				}
				matched = q.Question
			}
		}
		if matched != "" {
			return matched, true
		}
		if len(ix.Questions) == 1 && trimmed != "" {
			q := ix.Questions[0]
			one := oneLine(q.Question)
			if strings.HasSuffix(trimmed, "…") {
				prefix := strings.TrimSuffix(trimmed, "…")
				if len([]rune(prefix)) >= 12 && strings.HasPrefix(one, prefix) {
					return q.Question, true
				}
			}
		}
		return "", false
	}
	mapped := make(map[string]json.RawMessage, len(raw))
	for k, v := range raw {
		orig, ok := resolveKey(k)
		if !ok {
			return nil, fmt.Errorf("%q is not a question this interaction asks; it asks: %s", k, askedQuestions(ix))
		}
		mapped[orig] = v
	}
	// Recognize an offered option label BEFORE enforcing the 500-character free-text cap (P1-3), while still capping
	// free text (including joined multi-select free text) to maxLeaderAskAnswerRunes (P0-2).
	matchOffered := func(q proto.Question, raw string) (string, bool) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return "", false
		}
		for _, cand := range []string{trimmed, oneLine(trimmed)} {
			resolved := optionLabel(q, cand)
			for _, o := range q.Options {
				if o.Label == resolved || strings.TrimSpace(o.Label) == resolved {
					return o.Label, true
				}
			}
		}
		return "", false
	}
	sanitizeFreeText := func(s string) (string, error) {
		s = oneLine(strings.TrimSpace(s))
		if s == "" {
			return "", errors.New("empty")
		}
		if len([]rune(s)) > maxLeaderAskAnswerRunes {
			return "", fmt.Errorf("answer exceeds %d characters (summarize the owner's choice concisely)", maxLeaderAskAnswerRunes)
		}
		return s, nil
	}
	answers := make(map[string]string, len(ix.Questions))
	for _, q := range ix.Questions {
		v, ok := mapped[q.Question]
		if !ok {
			return nil, fmt.Errorf("every question needs an answer, %q has none (options: %s)", q.Question, optionLabels(q))
		}
		var one string
		var many []string
		if json.Unmarshal(v, &many) != nil {
			if json.Unmarshal(v, &one) != nil {
				return nil, fmt.Errorf("%q takes an option label, reply string, or an array of them", q.Question)
			}
			if !q.MultiSelect {
				if lbl, ok := matchOffered(q, one); ok {
					answers[q.Question] = lbl
				} else {
					clean, err := sanitizeFreeText(one)
					if err != nil {
						return nil, fmt.Errorf("%q: %v", q.Question, err)
					}
					answers[q.Question] = clean
				}
			} else {
				many = []string{one}
			}
		}
		if many != nil {
			if !q.MultiSelect && len(many) > 1 {
				return nil, fmt.Errorf("%q takes one option; pick one of: %s", q.Question, optionLabels(q))
			}
			cleaned := make([]string, 0, len(many))
			anyFreeText := false
			for _, item := range many {
				if strings.TrimSpace(item) == "" {
					continue
				}
				if lbl, ok := matchOffered(q, item); ok {
					cleaned = append(cleaned, lbl)
					continue
				}
				clean, err := sanitizeFreeText(item)
				if err != nil {
					if err.Error() == "empty" {
						continue
					}
					return nil, fmt.Errorf("%q: %v", q.Question, err)
				}
				anyFreeText = true
				cleaned = append(cleaned, clean)
			}
			if len(cleaned) == 0 {
				return nil, fmt.Errorf("%q needs a non-empty answer", q.Question)
			}
			joined := strings.Join(cleaned, ", ")
			if anyFreeText && len([]rune(joined)) > maxLeaderAskAnswerRunes {
				return nil, fmt.Errorf("%q: answer exceeds %d characters (summarize the owner's choice concisely)", q.Question, maxLeaderAskAnswerRunes)
			}
			answers[q.Question] = joined
		}
	}
	return answers, nil
}

// checkOptions refuses an answer whose labels are not the question's options, listing them.
func checkOptions(q proto.Question, answer string) error {
	offered := map[string]bool{}
	for _, o := range q.Options {
		offered[o.Label] = true
	}
	picked := 0
	for _, label := range strings.Split(answer, ", ") {
		if !offered[label] {
			return fmt.Errorf("%q is not one of %q's options: %s", label, q.Question, optionLabels(q))
		}
		picked++
	}
	if picked == 0 {
		return fmt.Errorf("%q needs an option: %s", q.Question, optionLabels(q))
	}
	if !q.MultiSelect && picked > 1 {
		return fmt.Errorf("%q takes one option; pick one of: %s", q.Question, optionLabels(q))
	}
	return nil
}

// optionLabel is the label of the option answer names: answer itself when it is a label. The delegation input lists
// an option as "label：description" (prompts/agents/delegate_input.md), and a model sometimes copies the whole line
// (#3929), so an answer that writes out exactly one option, its label and then its own description, is that option's
// label too: with "：", ":" or a dash between them, or the description in brackets, and spaces or quotes around the
// label or the whole answer. Anything else, the model's own words after a label or text that reads as two options,
// comes back as it is, for checkOptions to refuse.
func optionLabel(q proto.Question, answer string) string {
	for _, o := range q.Options {
		if o.Label == answer {
			return answer
		}
	}
	label := ""
	for _, o := range q.Options {
		if !writesOut(answer, o) {
			continue
		}
		if label != "" && label != o.Label {
			return answer
		}
		label = o.Label
	}
	if label == "" {
		return answer
	}
	return label
}

// labelSeparators may come between an option's label and its description; a longer one before its prefix.
var labelSeparators = []string{"——", "--", "：", ":", "—", "–", "－", "-"} // i18n-ignore: punctuation matched in a model's answer

// descBrackets may hold the description after an option's label.
var descBrackets = [][2]string{{"（", "）"}, {"(", ")"}} // i18n-ignore: punctuation matched in a model's answer

// labelQuotes may wrap an option's label, or a whole answer.
var labelQuotes = [][2]string{{`"`, `"`}, {"'", "'"}, {"`", "`"}, {"“", "”"}, {"‘", "’"}, {"「", "」"}, {"『", "』"}} // i18n-ignore: punctuation matched in a model's answer

// writesOut: answer is option o written out, its label alone or followed by its own description.
func writesOut(answer string, o proto.QuestionOption) bool {
	label := strings.TrimSpace(o.Label)
	if label == "" {
		return false
	}
	s := unquoted(answer)
	if s == label {
		return true
	}
	desc := plainDescription(o.Description)
	if desc == "" {
		return false
	}
	rest, ok := cutLabel(s, label)
	if !ok {
		return false
	}
	rest = strings.TrimSpace(rest)
	for _, sep := range labelSeparators {
		if d, ok := strings.CutPrefix(rest, sep); ok {
			return plainDescription(d) == desc
		}
	}
	for _, b := range descBrackets {
		if d, ok := strings.CutPrefix(rest, b[0]); ok {
			d, ok = strings.CutSuffix(d, b[1])
			return ok && plainDescription(d) == desc
		}
	}
	return false
}

// unquoted is s without the spaces and quotes around it.
func unquoted(s string) string {
	s = strings.TrimSpace(s)
	for again := true; again; {
		again = false
		for _, p := range labelQuotes {
			if len(s) > len(p[0])+len(p[1]) && strings.HasPrefix(s, p[0]) && strings.HasSuffix(s, p[1]) {
				s, again = strings.TrimSpace(s[len(p[0]):len(s)-len(p[1])]), true
				break
			}
		}
	}
	return s
}

// cutLabel is what follows label at the start of s, the label bare or in quotes.
func cutLabel(s, label string) (string, bool) {
	if rest, ok := strings.CutPrefix(s, label); ok {
		return rest, true
	}
	for _, p := range labelQuotes {
		if rest, ok := strings.CutPrefix(s, p[0]+label+p[1]); ok {
			return rest, true
		}
	}
	return "", false
}

// plainDescription is an option's description as compared: its words one space apart, no full stop at the end.
func plainDescription(s string) string {
	return strings.TrimRight(strings.Join(strings.Fields(s), " "), "。.") // i18n-ignore: punctuation matched in a model's answer
}

func optionLabels(q proto.Question) string {
	labels := make([]string, len(q.Options))
	for i, o := range q.Options {
		labels[i] = o.Label
	}
	return strings.Join(labels, ", ")
}

func askedQuestions(ix proto.Interaction) string {
	qs := make([]string, len(ix.Questions))
	for i, q := range ix.Questions {
		qs[i] = q.Question
	}
	return strings.Join(qs, "; ")
}

// ---- inbox_draft (prompts/mcp/inbox) ----

// placeholderRE: a blank a draft leaves for the user to fill in — text in full-width lenticular brackets, {{…}}.
var placeholderRE = lazyre.New(`【[^】\n]*】|\{\{[^}\n]*\}\}`)

// draftPlaceholder is the first blank in a draft left to fill in; empty when it has none.
func draftPlaceholder(text string) string {
	return placeholderRE.FindString(text)
}

// stringOrSlice accepts either a JSON string or an array of JSON strings (e.g. inbox_draft's image field).
type stringOrSlice []string

func (s *stringOrSlice) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*s = nil
		return nil
	}
	var one string
	if err := json.Unmarshal(trimmed, &one); err == nil {
		if strings.TrimSpace(one) != "" {
			*s = []string{one}
		} else {
			*s = nil
		}
		return nil
	}
	var many []string
	if err := json.Unmarshal(trimmed, &many); err != nil {
		return err
	}
	*s = many
	return nil
}

// toolInboxDraft gives the inbox the draft of the AI twin working in conversation self (docs/assistant/inbox.md, inboxDraft),
// or — when chat_id or tool is provided from a non-inbox assistant conversation — queues a standalone outgoing message
// draft card into that conversation's Needs you tray so the user can review, edit, send, or discard it.
func (s *Service) toolInboxDraft(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	var a struct {
		Text, Note     string
		Changes        []DocChange
		ProcessingTurn string                         `json:"processing_turn"`
		ChatID         string                         `json:"chat_id"`
		Chat           string                         `json:"chat"`
		Source         string                         `json:"source"`
		ReplyTo        string                         `json:"reply_to"`
		Mentions       []assistantwire.MessageMention `json:"mentions"`
		Image          stringOrSlice                  `json:"image"`
		Images         []string                       `json:"images"`
		Tool           string                         `json:"tool"`
		ToolArgs       json.RawMessage                `json:"tool_args"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", errors.New("text is required")
	}
	var rawImages []string
	rawImages = append(rawImages, a.Image...)
	rawImages = append(rawImages, a.Images...)
	text := strings.TrimSpace(a.Text)
	isStandalone := strings.TrimSpace(a.ChatID) != "" || strings.TrimSpace(a.Tool) != ""
	if text == "" && (!isStandalone || len(rawImages) == 0) {
		return "", errors.New("text is required")
	}
	// The user sends it with one tap: a blank left to fill in (a bracketed "by what time") would go out as it is.
	if p := draftPlaceholder(text); p != "" {
		return "", fmt.Errorf("the draft leaves %s to fill in, and it goes out as it is: leave out what you could not find (say so in note) and submit again", p)
	}
	if isStandalone {
		return s.toolOutgoingDraft(ctx, machine, self, outgoingDraftIn{
			Text:     text,
			Note:     clip(strings.TrimSpace(a.Note), 600),
			ChatID:   strings.TrimSpace(a.ChatID),
			Chat:     strings.TrimSpace(a.Chat),
			Source:   strings.TrimSpace(a.Source),
			ReplyTo:  strings.TrimSpace(a.ReplyTo),
			Mentions: a.Mentions,
			Images:   rawImages,
			Tool:     strings.TrimSpace(a.Tool),
			ToolArgs: a.ToolArgs,
			Changes:  a.Changes,
		})
	}
	if len(rawImages) > 0 {
		return "", errors.New("image/images only apply to standalone outgoing drafts (provide chat_id or tool)")
	}
	itemID, refused, err := s.inboxDraft(ctx, self, text, clip(strings.TrimSpace(a.Note), 600), a.Changes, a.ProcessingTurn)
	if err != nil { // not kept: the event is back where the turn found it, so the draft can be handed in again
		return "", err
	}
	if itemID == "" {
		return "", errors.New("this conversation was not started for an inbox item")
	}
	// Only moves the item offers (a row it lists, one of the column's values).
	if refused != nil {
		return "", fmt.Errorf("change %+v is not one the item lists (ref, field and one of its values)", *refused)
	}
	return "The draft is in the user's inbox; they will send it. You're done.", nil
}

type outgoingDraftIn struct {
	Text, Note, ChatID, Chat, Source, ReplyTo, Tool string
	Mentions                                        []assistantwire.MessageMention
	Images                                          []string
	ToolArgs                                        json.RawMessage
	Changes                                         []DocChange
}

func (s *Service) toolOutgoingDraft(ctx context.Context, machine, self string, in outgoingDraftIn) (string, error) {
	if len(in.Changes) > 0 {
		return "", errors.New("changes only apply to inbox document reply drafts")
	}
	// Inbox handling conversations only draft replies to their own inbox item.
	s.inbox.mu.Lock()
	isInboxAgent := self != "" && s.inbox.itemOfAgent(self) != nil
	s.inbox.mu.Unlock()
	if isInboxAgent {
		return "", errors.New("inbox handling conversations cannot create standalone outgoing drafts; omit chat_id and tool")
	}
	source := in.Source
	toolName := in.Tool
	if source == "" {
		switch {
		case toolName == "" || strings.HasPrefix(toolName, "larkx_"):
			source = "larkx"
		case strings.Contains(toolName, "_"):
			source = toolName[:strings.IndexByte(toolName, '_')]
		default:
			source = "chat"
		}
	}
	if toolName == "" {
		switch strings.ToLower(source) {
		case "larkx", "lark", "feishu":
			toolName = "larkx_send"
		}
	}
	if toolName != "" && s.ext != nil {
		known, readOnly := s.ext.ToolAccess(toolName)
		if !s.ext.ConnectorTool(toolName) || !known || readOnly {
			return "", fmt.Errorf("tool %q is not a sendable connector action", toolName)
		}
	}
	var toolArgs json.RawMessage
	var toolArgsObj map[string]any
	if trimmed := bytes.TrimSpace(in.ToolArgs); len(trimmed) > 0 && string(trimmed) != "null" {
		if err := json.Unmarshal(trimmed, &toolArgsObj); err != nil {
			return "", fmt.Errorf("tool_args must be a JSON object: %v", err)
		}
		toolArgs = trimmed
	}
	rawImages := append([]string(nil), in.Images...)
	if toolArgsObj != nil {
		if rawImg, ok := toolArgsObj["image"].(string); ok && strings.TrimSpace(rawImg) != "" {
			rawImages = append(rawImages, strings.TrimSpace(rawImg))
			delete(toolArgsObj, "image")
			if len(toolArgsObj) == 0 {
				toolArgs = nil
			} else if cleaned, err := json.Marshal(toolArgsObj); err == nil {
				toolArgs = cleaned
			}
		}
	}
	stagedImages, err := s.stageDraftImages(ctx, machine, rawImages)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(in.Text) == "" && len(stagedImages) == 0 {
		return "", errors.New("text is required")
	}
	var mentions []assistantwire.MessageMention
	seen := map[string]bool{}
	for _, m := range in.Mentions {
		m.ID = strings.TrimSpace(m.ID)
		m.Name = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(m.Name), "@"))
		if m.ID == "" && m.Name == "" {
			continue
		}
		key := m.ID + "\x00" + m.Name
		if seen[key] {
			continue
		}
		seen[key] = true
		mentions = append(mentions, m)
	}
	chat := in.Chat
	if chat == "" {
		chat = in.ChatID
	}
	conv := strings.TrimSpace(self)
	if conv == "" {
		conv = strings.TrimSpace(s.settings(ctx).Main)
	}
	if conv == "" {
		return "", errors.New("no conversation available for outgoing draft")
	}
	primaryImage := ""
	if len(stagedImages) > 0 {
		primaryImage = stagedImages[0].Path
	}
	card := MessageCard{
		Source:   source,
		Chat:     chat,
		ChatID:   in.ChatID,
		ReplyTo:  in.ReplyTo,
		Mentions: mentions,
		Image:    primaryImage,
		Images:   stagedImages,
		Tool:     toolName,
		ToolArgs: toolArgs,
		Note:     in.Note,
		Draft:    in.Text,
	}
	item, err := s.appendFeed(ctx, conv, feedMessage, "", card)
	if err != nil {
		return "", err
	}
	if len(stagedImages) > 0 {
		return fmt.Sprintf("The outgoing draft (%s) with %d staged image(s) is waiting in Needs you; nothing has been sent. The user can preview the image(s), edit, send, or discard it from the Needs you tray above the composer.", item.ID, len(stagedImages)), nil
	}
	return fmt.Sprintf("The outgoing draft (%s) is waiting in Needs you; nothing has been sent. The user can review, edit, send, or discard it from the Needs you tray above the composer.", item.ID), nil
}

// recordingsAt is what kb_get adds to calendar item kind/id (meetings or events, id as stored): the recordings matched
// to it by time (kb/minutes.go matchRecordings), as their calendar item or their imported meeting (#8872), which hold
// its minutes; "" when there are none.
func (s *Service) recordingsAt(ctx context.Context, e *kb.Engine, kind, id string) string {
	var at []kb.Entry
	for _, r := range e.Store.Recordings() {
		if matchedAt(r.Meeting, kind, id) || matchedAt(r.ImportedMeeting, kind, id) {
			at = append(at, kb.Entry{Kind: kb.KindRecording, ID: r.ID, Name: r.Name, Updated: r.StartedAt})
		}
	}
	if len(at) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\nRecorded at it (kb_get kind=recordings for the minutes and the transcript):\n")
	for _, x := range s.recordingLines(ctx, e, at, 10) {
		fmt.Fprintf(&b, "- %s · %s %s\n", x.ID, x.Name, x.Extra)
	}
	return b.String()
}

// matchedAt says whether ref names calendar item kind/id (id as stored).
func matchedAt(ref *kb.MeetingRef, kind, id string) bool {
	return ref != nil && ref.Kind == kind && kb.SafeID(ref.ID) == id
}

// recordingLines is kb_list's first limit recordings newest first (what "the meeting just now" asks for), each saying
// when it started, for how long, and whether it has minutes.
func (s *Service) recordingLines(ctx context.Context, e *kb.Engine, items []kb.Entry, limit int) []kb.Entry {
	loc := s.location(ctx)
	sort.SliceStable(items, func(i, j int) bool { return items[i].Updated.After(items[j].Updated) })
	items = items[:min(limit, len(items))]
	for i, x := range items {
		r, ok := e.Store.Recording(x.ID)
		if !ok {
			continue
		}
		extra := r.StartedAt.In(loc).Format("2006-01-02 15:04") + " " + strconv.Itoa(int(r.Duration/60)) + "min " + r.Device
		switch r.MinutesState {
		case kb.MinutesReady:
			extra += " minutes"
		case kb.MinutesPending:
			extra += " minutes-pending"
		case kb.MinutesFailed:
			extra += " minutes-failed"
		}
		if r.Kind == kb.RecordingDay { // an all-day recording (kb_day.go): its recap, not minutes
			extra += " all-day"
			if r.RecapState != "" {
				extra += " recap-" + r.RecapState
			}
		}
		if r.Trimmed() {
			extra += " transcript-expired"
		}
		items[i].Extra = extra
	}
	return items
}
