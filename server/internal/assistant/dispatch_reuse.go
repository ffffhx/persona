package assistant

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// dispatchOverlap keeps the full tool guidance while allowing a task card or HTTP start response to name the
// existing task in plain language.
type dispatchOverlap struct {
	error
	todoID       string
	todoTitle    string
	taskIndex    int
	certainty    assistantwire.PlanOverlapCertainty
	todoState    assistantwire.PlanOverlapTodoState
	hardIdentity bool
}

func (e dispatchOverlap) Unwrap() error { return e.error }

func (e dispatchOverlap) certaintyOrDefault() assistantwire.PlanOverlapCertainty {
	if e.certainty == assistantwire.PlanOverlapCertaintyConfirmed || e.certainty == assistantwire.PlanOverlapCertaintySuspected {
		return e.certainty
	}
	return assistantwire.PlanOverlapCertaintySuspected
}

// checkDispatchReuse requires a choice for an exact match or a high-confidence overlap before dispatch.
func (s *Service) checkDispatchReuse(ctx context.Context, self string, task PlanTask, request *BriefRequest) error {
	return s.checkDispatchReuseAt(ctx, self, "", 0, task, request)
}

func (s *Service) checkDispatchReuseAt(ctx context.Context, self, excludePlanID string, taskIndex int, task PlanTask, request *BriefRequest) error {
	if task.Skipped || task.ReuseTodo != "" || strings.TrimSpace(task.Continues) != "" || self == "" {
		return nil
	}
	if request == nil && task.InboxItem == "" && task.Title == "" && task.Goal == "" && task.Prompt == "" {
		return nil
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return fmt.Errorf("cannot check the existing task: %w; nothing was dispatched", err)
	}

	var tokens []string
	if request != nil {
		tokens = strings.FieldsFunc(request.Text, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_')
		})
	}
	s.todos.mu.RLock()
	var eligible []Todo
	for _, todo := range s.todos.todos {
		if todo.Cancelled() || todo.failedStart() || (excludePlanID != "" && todo.PlanID == excludePlanID) {
			continue
		}
		if todo.Origin == self || todo.Supervision != nil && todo.Supervision.Supervisor == self {
			eligible = append(eligible, copyTodoLocked(todo))
		}
	}
	s.todos.mu.RUnlock()

	// Repeating the exact title of current work is deterministic evidence.
	// A separation declaration alone does not establish overlapping scope.
	remaining := eligible[:0]
	for _, todo := range eligible {
		titleMatch := strings.TrimSpace(task.Title) != "" && sameNormalizedTitle(task.Title, todo.Title)
		activeSameTitle := titleMatch && todo.DoneAt == nil && s.todoHasActiveAgent(ctx, todo)
		reusableSameTitle := titleMatch && (todo.DoneAt == nil || time.Since(*todo.DoneAt) <= dispatchRecentClose) && s.reusableDispatchAgent(ctx, todo)
		sameTitle := activeSameTitle || reusableSameTitle
		if !sameTitle {
			remaining = append(remaining, todo)
			continue
		}
		certainty := assistantwire.PlanOverlapCertaintySuspected
		if sameTitle && todo.DoneAt == nil && sameOriginOrDirection(self, task, todo) && s.effectiveScopeMatches(ctx, self, task, todo) {
			certainty = assistantwire.PlanOverlapCertaintyConfirmed
		}
		if err := s.checkMatchedDispatchReuseAt(ctx, taskIndex, task, todo, false, certainty, false); err != nil {
			return err
		}
	}
	// An accepted separation clears only that task, never other request, Inbox
	// or semantic matches. Exclude it so it cannot mask another candidate.
	eligible = remaining

	var exact, bound []Todo
	boundCertainty := map[wireids.TodoID]assistantwire.PlanOverlapCertainty{}
	boundHard := map[wireids.TodoID]bool{}
	for _, todo := range eligible {
		explicit := false
		for _, token := range tokens {
			if token == todo.ID {
				explicit = true
				break
			}
			for _, agent := range todo.Agents {
				if agent.DismissedAt == nil && agent.SessionID != "" &&
					(token == agent.SessionID || sessionIDPrefix(token, agent.SessionID)) {
					explicit = true
					break
				}
			}
		}
		if explicit {
			exact = append(exact, todo)
		}
		if todo.DoneAt != nil {
			continue
		}
		sameRequest := false
		if request != nil && request.MessageID != "" && request.Conversation != "" {
			if brief, ok := s.briefOfTodo(todo.ID); ok && brief.Request != nil {
				sameRequest = brief.Request.Conversation == request.Conversation && brief.Request.MessageID == request.MessageID
			}
		}
		sameInbox := task.InboxItem != "" && todo.InboxItem == task.InboxItem
		if sameRequest || sameInbox {
			bound = append(bound, todo)
			id := wireids.TodoID(todo.ID)
			if sameInbox {
				boundCertainty[id] = assistantwire.PlanOverlapCertaintyConfirmed
				boundHard[id] = true
			} else if sameRequest && sameNormalizedTitle(task.Title, todo.Title) {
				if boundCertainty[id] == "" {
					boundCertainty[id] = assistantwire.PlanOverlapCertaintyConfirmed
				}
			} else if boundCertainty[id] == "" {
				boundCertainty[id] = assistantwire.PlanOverlapCertaintySuspected
			}
		}
	}
	if len(exact) == 0 {
		exact = bound
	}
	var todo Todo
	similar := false
	certainty := assistantwire.PlanOverlapCertaintySuspected
	hardIdentity := false
	if len(exact) == 1 {
		todo = exact[0]
		id := wireids.TodoID(todo.ID)
		if c, ok := boundCertainty[id]; ok {
			certainty = c
		}
		hardIdentity = boundHard[id]
	} else {
		// Several IDs can be mentioned for context. Still check whether the proposed work overlaps a task.
		var found bool
		todo, found = s.similarDispatch(ctx, task, request, eligible)
		if !found {
			return nil
		}
		similar = true
	}
	return s.checkMatchedDispatchReuseAt(ctx, taskIndex, task, todo, similar, certainty, hardIdentity)
}

func (s *Service) checkMatchedDispatchReuseAt(ctx context.Context, taskIndex int, task PlanTask, todo Todo, similar bool, certainty assistantwire.PlanOverlapCertainty, hardIdentity bool) error {
	for _, reason := range task.DistinctFrom {
		if strings.TrimSpace(reason.TodoID) == todo.ID && strings.TrimSpace(reason.Reason) != "" {
			if (ownerStarts(ctx) && strings.TrimSpace(reason.Reason) == ownerOverlapOverrideReason) ||
				(!s.todoHasActiveAgent(ctx, todo) && !s.reusableDispatchAgent(ctx, todo)) ||
				s.dispatchSeparation(ctx, task, todo, reason.Reason) {
				return nil
			}
			break
		}
	}
	target := "its Agent"
	var active []TodoAgent
	for _, agent := range todo.Agents {
		if agent.DismissedAt == nil && agent.SessionID != "" && (agent.active() || todo.DoneAt != nil && time.Since(*todo.DoneAt) <= dispatchRecentClose) {
			active = append(active, agent)
		}
	}
	if len(active) == 1 {
		target = fmt.Sprintf("machine=%s session_id=%s", active[0].MachineID, active[0].SessionID)
	}
	match := "matches this request"
	if similar {
		match = "has high overlap with this dispatch"
	}
	return dispatchOverlap{
		error: fmt.Errorf("existing to-do %s (%q) %s. Use agent_send to %s if available, "+
			"use task_plan with continues and continues_why to replace it on the original to-do, "+
			"or give distinct_from with this todo_id and a concrete reason why the original Agent should not do this work "+
			"(different functional scope or independent validation). Already deployed, awaiting user_check, or new requirements alone do not separate work. "+
			"For follow-up requirements use task_scope with the full expanded done_when, then agent_send "+
			"(resume=true and resume_why if stopped) to the original session. Nothing was dispatched", todo.ID, todo.Title, match, target),
		todoID:       todo.ID,
		todoTitle:    todo.Title,
		taskIndex:    taskIndex,
		certainty:    certainty,
		todoState:    s.todoOverlapState(ctx, todo),
		hardIdentity: hardIdentity,
	}
}

// An available original conversation requires a concrete reason for separation.
// A full context that the runtime can compact remains reusable.
func (s *Service) reusableDispatchAgent(ctx context.Context, t Todo) bool {
	for _, a := range t.Agents {
		if a.DismissedAt != nil || a.SessionID == "" || !a.active() && (t.DoneAt == nil || time.Since(*t.DoneAt) > dispatchRecentClose) {
			continue
		}
		m, c, err := s.findAgent(ctx, a.MachineID, a.SessionID)
		if err != nil || !m.Reachable || c.Archived || c.IsDeleted() || contextFull(c) && !compactable(c) {
			continue
		}
		if c.Capabilities != nil && !c.Capabilities.StopCause.SupervisorMayResume() {
			continue
		}
		if (c.Status == proto.StatusIdle || c.Status == proto.StatusDone) && c.State != proto.StateWorking && c.State != proto.StateNeedsYou || stoppedAgent(c) && c.Capabilities != nil {
			return true
		}
	}
	return false
}

// Validate the explanation semantically; uncertainty keeps the original Agent.
func (s *Service) dispatchSeparation(ctx context.Context, task PlanTask, todo Todo, reason string) bool {
	judgeCtx, cancel := context.WithTimeout(ctx, dispatchSimilarityTimeout)
	defer cancel()
	raw, _ := json.Marshal(map[string]string{"existing": todo.Title, "proposed": task.Title + "\n" + task.Goal + "\n" + stripContext(task.Prompt), "reason": reason})
	var result struct {
		Separate bool   `json:"separate"`
		Evidence string `json:"evidence"`
	}
	if err := s.purposeModelFor("inbox.judge", "dispatch_reuse").JSON(judgeCtx, prompts.RenderDispatchSeparation(), string(raw), &result); err != nil {
		return false
	}
	quote := strings.TrimSpace(result.Evidence)
	return result.Separate && len([]rune(quote)) >= 4 && strings.Contains(reason, quote)
}

func sessionIDPrefix(token, session string) bool {
	if len(token) != 8 || !strings.HasPrefix(session, token) {
		return false
	}
	_, err := hex.DecodeString(token)
	return err == nil
}
