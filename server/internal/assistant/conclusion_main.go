package assistant

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

// taskConclusionTool marks an accepted task's short result for the main conversation.
const taskConclusionTool = "task_conclusion"

// mainConclusionSendTimeout bounds the immediate delivery attempt into the main conversation before falling back to
// the durable relay queue (relayOrQueue).
const mainConclusionSendTimeout = 15 * time.Second

// Route verified results from the Hub, a leader or the resident supervisor to the
// current main chat. Side conversations and a leader agent's worker tasks have
// their own audience. The main chat already saw reviews it performed itself.
func (s *Service) shouldDeliverConclusionToMain(ctx context.Context, self string, t Todo, v Supervision, autoChecked bool) (string, bool) {
	cfg := s.settings(ctx)
	if cfg.Main == "" || cfg.MachineID == "" || self == cfg.Main {
		return "", false
	}
	if t.Origin == "" || t.Supervision == nil {
		return "", false
	}
	if s.isLeaderRef(v.Supervisor) {
		return "", false
	}
	if autoChecked {
		// Only report top-level work belonging to the main chat or one of its leaders.
		// A side conversation keeps its own results, even when main supervises it.
		if t.DoneAt == nil || v.State != reviewAccepted ||
			(t.Origin != cfg.Main && !s.isLeader(ctx, t.Origin)) ||
			(v.Supervisor != "" && v.Supervisor != cfg.Main && !s.isLeader(ctx, v.Supervisor)) {
			return "", false
		}
		return cfg.Main, true
	}
	switch {
	case s.backgroundSupervises(ctx, self, t):
		if v.Supervisor != "" && v.Supervisor != cfg.Main {
			return "", false
		}
		if t.Origin != cfg.Main && !s.isBackground(ctx, t.Origin) && !s.isLeader(ctx, t.Origin) {
			return "", false
		}
		return cfg.Main, true
	case s.isLeader(ctx, self):
		if v.Supervisor != "" && v.Supervisor != self && v.Supervisor != cfg.Main && !s.isLeader(ctx, v.Supervisor) {
			return "", false
		}
		return cfg.Main, true
	default:
		return "", false
	}
}

// conclusionDirection returns the direction/source label shown in the main-chat conclusion message and whether a
// leader conversation accepted the task.
func (s *Service) conclusionDirection(ctx context.Context, self string, t Todo, v Supervision) (string, bool) {
	byLeader := s.isLeader(ctx, self)
	leaderID := ""
	switch {
	case s.isLeader(ctx, v.Supervisor):
		leaderID = v.Supervisor
	case byLeader:
		leaderID = self
	case s.isLeader(ctx, t.Origin):
		leaderID = t.Origin
	}
	if leaderID != "" {
		name := s.leaderNames(ctx, []string{leaderID})[leaderID]
		if name == leaderID && t.Project != "" {
			if pn, ok := s.projectNames(ctx); ok && pn[t.Project] != "" {
				name = pn[t.Project]
			}
		}
		return clip(oneLine(name), 40), byLeader
	}
	if t.Project != "" {
		if pn, ok := s.projectNames(ctx); ok && pn[t.Project] != "" {
			return clip(oneLine(pn[t.Project]), 40), false
		}
	}
	if s.isBackground(ctx, t.Origin) {
		return "后台督办", false // i18n-ignore: injected prompt direction label, matches task_conclusion.md
	}
	return "主对话", false // i18n-ignore: injected prompt direction label, matches task_conclusion.md
}

// claimMainConclusion atomically records that todoID's accepted conclusion is being sent to the main conversation;
// false if any earlier review of this task already delivered one (at most one per task).
func (s *Service) claimMainConclusion(ctx context.Context, todoID string) bool {
	_, changed, err := s.updateSupervision(ctx, todoID, func(v *Supervision) bool {
		if slices.ContainsFunc(v.Reviews, func(r TaskReview) bool { return !r.MainToldAt.IsZero() }) {
			return false
		}
		for i := len(v.Reviews) - 1; i >= 0; i-- {
			if v.Reviews[i].Verdict == reviewAccepted {
				v.Reviews[i].MainToldAt = time.Now().UTC()
				return true
			}
		}
		return false
	})
	if err != nil {
		s.logf("task %s: main conclusion claim: %v", todoID, err)
		return false
	}
	return changed
}

// mainConclusionText renders a concise (at most 5 lines) conclusion for the main conversation: direction/source
// attribution, one-sentence result and key links (PR / delivery link, plus task link when distinct), without the
// card's long details or criteria list.
func (s *Service) mainConclusionText(ctx context.Context, t Todo, direction string, byLeader bool, in conclusionInput) string {
	outcome := cmp.Or(strings.TrimSpace(in.Outcome), outcomeDone)
	noteLine, _, _ := strings.Cut(strings.TrimSpace(in.Note), "\n")
	reason := clip(oneLine(cmp.Or(strings.TrimSpace(in.Reason), noteLine)), 120)
	if reason == "" && outcome == outcomeDone {
		reason = i18n.T(s.botLang(ctx), "assistant-reports.verdict_done_default")
	}
	link := s.conclusionLink(ctx, t, in)
	taskLink := todoLink(s.webBase(ctx), t.ID)
	if taskLink == link {
		taskLink = ""
	}
	return prompts.RenderTaskConclusion(prompts.TaskConclusion{
		Direction:   direction,
		ByLeader:    byLeader,
		AutoChecked: in.AutoChecked,
		Title:       clip(oneLine(t.Title), 80),
		Outcome:     outcome,
		Reason:      reason,
		Link:        link,
		TaskLink:    taskLink,
	})
}

// deliverConclusionToMain delivers a concise accepted-task conclusion to the main conversation via the internal relay
// channel (relayOrQueue), at most once per task. Returns true when it claimed and sent/queued the message.
func (s *Service) deliverConclusionToMain(ctx context.Context, self string, t Todo, v Supervision, in conclusionInput) bool {
	main, ok := s.shouldDeliverConclusionToMain(ctx, self, t, v, in.AutoChecked)
	if !ok {
		return false
	}
	if !s.claimMainConclusion(ctx, t.ID) {
		return false
	}
	direction, byLeader := s.conclusionDirection(ctx, self, t, v)
	text := s.mainConclusionText(ctx, t, direction, byLeader, in)
	fromTitle := "任务「" + t.Title + "」" // i18n-ignore: queue label, as task notices'
	if direction != "" {
		fromTitle = "「" + direction + "」· " + fromTitle // i18n-ignore: queue label, as task notices'
	}
	msg := relayMsg{
		From:      t.ID,
		FromTitle: fromTitle,
		Tool:      taskConclusionTool,
		Text:      text,
		At:        time.Now().UTC(),
	}
	dctx, cancel := context.WithTimeout(ctx, mainConclusionSendTimeout)
	defer cancel()
	s.relayOrQueue(dctx, main, msg)
	return true
}
