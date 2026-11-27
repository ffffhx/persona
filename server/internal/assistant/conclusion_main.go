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

// taskConclusionTool marks a brief accepted-task conclusion relayed back to the main conversation when the background
// supervisor closes a main-chat task (conclusion_main.go); relayMsg.From is the todo id.
const taskConclusionTool = "task_conclusion"

// mainConclusionSendTimeout bounds the immediate delivery attempt into the main conversation before falling back to
// the durable relay queue (relayOrQueue).
const mainConclusionSendTimeout = 15 * time.Second

// shouldDeliverConclusionToMain reports whether an accepted task_review from conversation self should also deliver a
// concise conclusion message to the main conversation: only for supervised tasks owned by the main conversation that
// the background supervisor accepted (never when the main conversation reviewed it itself, never for leader-owned or
// side-conversation tasks, and never for manually created or unsupervised to-dos).
func (s *Service) shouldDeliverConclusionToMain(ctx context.Context, self string, t Todo, v Supervision) (string, bool) {
	cfg := s.settings(ctx)
	if cfg.Main == "" || cfg.MachineID == "" || self == cfg.Main {
		return "", false
	}
	if t.Origin == "" || t.Supervision == nil {
		return "", false
	}
	if !s.backgroundSupervises(ctx, self, t) {
		return "", false
	}
	if s.isLeader(ctx, t.Origin) || s.isLeader(ctx, v.Supervisor) || s.isLeaderRef(v.Supervisor) {
		return "", false
	}
	if v.Supervisor != "" && v.Supervisor != cfg.Main {
		return "", false
	}
	return cfg.Main, true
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

// mainConclusionText renders a concise (at most 5 lines) conclusion for the main conversation: one-sentence result and
// key links (PR / delivery link, plus task link when distinct), without the card's long details or criteria list.
func (s *Service) mainConclusionText(ctx context.Context, t Todo, in conclusionInput) string {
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
		Title:    clip(oneLine(t.Title), 80),
		Outcome:  outcome,
		Reason:   reason,
		Link:     link,
		TaskLink: taskLink,
	})
}

// deliverConclusionToMain delivers a concise accepted-task conclusion to the main conversation via the internal relay
// channel (relayOrQueue), at most once per task. Returns true when it claimed and sent/queued the message.
func (s *Service) deliverConclusionToMain(ctx context.Context, self string, t Todo, v Supervision, in conclusionInput) bool {
	main, ok := s.shouldDeliverConclusionToMain(ctx, self, t, v)
	if !ok {
		return false
	}
	if !s.claimMainConclusion(ctx, t.ID) {
		return false
	}
	text := s.mainConclusionText(ctx, t, in)
	msg := relayMsg{
		From:      t.ID,
		FromTitle: "任务「" + t.Title + "」", // i18n-ignore: queue label, as task notices'
		Tool:      taskConclusionTool,
		Text:      text,
		At:        time.Now().UTC(),
	}
	dctx, cancel := context.WithTimeout(ctx, mainConclusionSendTimeout)
	defer cancel()
	s.relayOrQueue(dctx, main, msg)
	return true
}
