package assistant

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/dispatchmatch"
)

const (
	// A just-closed task may still have its Agent. Keep immediate follow-ups on that conversation while it remains linked.
	dispatchRecentClose = 15 * time.Minute

	// Synchronous callers (task_plan, agent_start, plan Start) keep 18 s so interactive requests stay within client
	// timeouts; background open-plan overlap refresh gives CLI launchers 50 s while direct API and fallback calls keep 18 s.
	dispatchSimilarityTimeout         = 18 * time.Second
	dispatchSimilarityLauncherTimeout = 50 * time.Second
	dispatchSimilarityMaxTokens       = 1024
)

func dispatchSimilarityBudget(background bool, runLauncher string) time.Duration {
	if background && runLauncher != "" {
		return dispatchSimilarityLauncherTimeout
	}
	return dispatchSimilarityTimeout
}

func (s *Service) similarDispatch(ctx context.Context, task PlanTask, request *BriefRequest, todos []Todo, background bool) (Todo, bool) {
	return s.similarDispatchFor(ctx, "", task, request, todos, background)
}

func (s *Service) similarDispatchFor(ctx context.Context, self string, task PlanTask, request *BriefRequest, todos []Todo, background bool) (Todo, bool) {
	subjectParts := make([]string, 0, 2)
	if title := strings.TrimSpace(clip(task.Title, 160)); title != "" {
		subjectParts = append(subjectParts, title)
	}
	if goal := strings.TrimSpace(clip(task.Goal, 400)); goal != "" {
		subjectParts = append(subjectParts, goal)
	}
	proposedSubject := strings.Join(subjectParts, "\n")
	proposedBody := strings.TrimSpace(clip(stripContext(task.Prompt), 1200))
	// Only fall back to the raw conversation request when the task itself carries no title, goal or prompt
	// (avoids cross-contaminating unrelated tasks inside a multi-task plan sharing one user message).
	if proposedSubject == "" && proposedBody == "" && request != nil {
		proposedBody = strings.TrimSpace(clip(request.Text, 400))
	}

	isHost := s.hostDirs(ctx)
	taskMachine := strings.TrimSpace(task.Machine)
	taskDir := strings.TrimSpace(taskRunDir(task))
	taskScratch := task.scratchWorkspace() || strings.Contains(strings.ReplaceAll(taskDir, "\\", "/"), "/scratch/todo_")
	taskHost := !taskScratch && taskDir != "" && isHost(taskMachine, taskDir)
	taskRepo := strings.TrimSpace(task.Repo)
	if taskRepo == "" && !taskScratch && taskDir != "" {
		taskRepo = s.cachedTaskRepo(taskMachine, taskDir)
	}
	if taskHost || (taskRepo != "" && isHost(taskMachine, taskRepo)) {
		taskRepo = ""
	}
	taskConcreteDir := ""
	if !taskScratch && !taskHost {
		taskConcreteDir = taskDir
	}
	taskHasConcreteScope := taskRepo != "" || taskConcreteDir != ""

	proposal := dispatchmatch.SimilarityProposal{
		Subject:   proposedSubject,
		Body:      proposedBody,
		Repo:      taskRepo,
		Workspace: dispatchmatch.FormatScopeLabel(taskRepo, taskConcreteDir),
		Paths:     dispatchmatch.ExtractTargetPaths(proposedSubject + "\n" + proposedBody),
	}

	now := time.Now()
	byID := make(map[string]Todo, len(todos))
	var raw []dispatchmatch.SimilarityCandidate
	for _, todo := range todos {
		linked := slices.ContainsFunc(todo.Agents, func(agent TodoAgent) bool {
			return agent.DismissedAt == nil && (agent.active() || todo.DoneAt != nil) && agent.SessionID != ""
		})
		if !dispatchmatch.JudgeCandidate(todo.Cancelled(), todo.DoneAt != nil, todo.DoneAt != nil && now.Sub(*todo.DoneAt) > dispatchRecentClose, linked, s.fromSameMessage(todo.ID, request)) {
			continue
		}
		brief, _ := s.briefOfTodo(todo.ID)
		todoRepo, todoDir := s.similarityTodoScope(todo, isHost)
		todoHasConcreteScope := todoRepo != "" || todoDir != ""
		hasScope := taskHasConcreteScope && todoHasConcreteScope
		sameScope := false
		if hasScope {
			sameScope = s.effectiveScopeMatches(ctx, self, task, todo)
		}
		byID[todo.ID] = todo
		cand := dispatchmatch.NewSimilarityCandidate(
			todo.ID,
			clip(todo.Title, 160)+"\n"+clip(brief.Goal, 400),
			clip(stripContext(todo.Notes), 900),
		).WithScope(todoRepo, dispatchmatch.FormatScopeLabel(todoRepo, todoDir), sameScope, hasScope).
			WithClosed(todo.DoneAt != nil)
		raw = append(raw, cand)
	}
	candidates := dispatchmatch.RankSimilarityCandidatesForProposal(proposal, raw)
	if len(candidates) == 0 {
		return Todo{}, false
	}
	id, matched, err := s.models().JudgeDispatchProposal(ctx, proposal, candidates, background, dispatchSimilarityTimeout, dispatchSimilarityBudget, dispatchSimilarityMaxTokens)
	if err != nil {
		s.logf("dispatch reuse: similarity check unavailable: %v", err)
	}
	if !matched {
		return Todo{}, false
	}
	return byID[id], true
}

func (s *Service) similarityTodoScope(todo Todo, isHost func(string, string) bool) (repo, cwd string) {
	for _, a := range todo.Agents {
		if a.DismissedAt != nil || a.StartError != "" || (!a.active() && todo.DoneAt == nil) {
			continue
		}
		m := strings.TrimSpace(a.MachineID)
		d := strings.TrimSpace(a.Cwd)
		if d == "" || strings.Contains(strings.ReplaceAll(d, "\\", "/"), "/scratch/todo_") {
			continue
		}
		if isHost(m, d) {
			continue
		}
		if cwd == "" {
			cwd = d
		}
		if r := s.cachedTaskRepo(m, d); r != "" && !isHost(m, r) {
			return r, cwd
		}
	}
	return "", cwd
}
