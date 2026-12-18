package assistant

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// The handoff belongs to this scope and rework round. The relay is saved before
// closing the task, so a restart between closing and notifying can resume either step.
type taskSubmission struct {
	Scope                      string
	Parts                      []submissionPart
	At                         time.Time
	Main, Notice, Hold, Reason string
	Told                       bool
}

type submissionPart struct {
	Machine, Session                   string
	At                                 time.Time
	Result, Link, Conflict             string
	ClaimsLive, ClaimsMerged, ClaimsCI bool
}

func submissionScope(t Todo) string {
	raw, _ := json.Marshal([]any{t.Origin, t.Title, t.Notes, t.ReopenedAt, t.Supervision.Supervisor, t.Supervision.Round, t.Supervision.DoneWhen})
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

func (s *Service) workerSubmitsToMain(ctx context.Context, t Todo) bool {
	cfg := s.settings(ctx)
	return t.Supervision != nil && !t.isConcern() && cfg.Main != "" && s.listRoutineUpdates(cfg) &&
		(t.Origin == cfg.Main || s.isLeader(ctx, t.Origin) || s.isFreshRunConversation(ctx, t.Origin)) &&
		(t.Supervision.Supervisor == cfg.Main || s.isLeader(ctx, t.Supervision.Supervisor))
}

func submissionLink(evidence []string, result string) string {
	for _, line := range append(slices.Clone(evidence), result) {
		if link := urlRe.FindString(line); link != "" {
			return strings.TrimRight(link, ".,;:!?")
		}
	}
	return ""
}

// Only the current task turn's structured final answer counts, never a status,
// a session preview, an example quoted in the prompt, or a reply to another conversation.
func (s *Service) readTaskSubmissions(ctx context.Context, t Todo, work time.Time) {
	for _, a := range s.submissionWorkers(ctx, t) {
		items, ok := s.lastTurnItems(ctx, a.MachineID, a.SessionID)
		if !ok {
			return
		} // recoverTurn can retry the transcript read
		_, items = splitLastTurn(items)
		_, source := taskTurnSource(t, items)
		if source != "" && source != "meeting" {
			if text, evidence, valid := freshTaskDoneReport(t, items, work); valid {
				part := submittedReport(a.MachineID, a.SessionID, text, evidence, t.Supervision.Progress.At)
				if err := s.recordTaskSubmission(ctx, t, part, work); err != nil {
					return
				}
			}
		}
		if source != "" || taskTurnAwaitingAnswer(items) {
			continue
		}
		_, reply := turnExchange(items)
		c, arts, ok := closeout.Parse(s.taskAnswer(ctx, a.MachineID, a.SessionID, items, reply))
		if !ok || c.Status != proto.CloseoutDone {
			continue
		}
		var refs []string
		for _, art := range arts {
			refs = append(refs, art.Ref)
		}
		if len(c.Did) == 0 && len(refs) == 0 {
			continue
		}
		var at time.Time
		for _, it := range items {
			if it.Kind == proto.KindText && it.Role == "assistant" && strings.TrimSpace(it.Text) == reply {
				at = it.TS
			}
		}
		if at.IsZero() || at.Before(a.LinkedAt) || t.ReopenedAt != nil && !at.After(*t.ReopenedAt) {
			continue
		}
		if !s.taskCompletionCurrent(ctx, t, work) {
			return
		}
		result := strings.Join(c.Did, "；") // i18n-ignore: stored closeout delimiter
		if result == "" {
			result = refs[0]
		}
		p := submissionPart{Machine: a.MachineID, Session: a.SessionID, At: at, Result: result, Link: submissionLink(refs, result),
			Conflict: cmp.Or(c.Missing, c.Waiting), ClaimsLive: c.Deployed == proto.CloseoutYes, ClaimsMerged: c.Merged == proto.CloseoutYes, ClaimsCI: submissionClaimsCI(c.Verified)}
		if err := s.recordTaskSubmission(ctx, t, p, work); err != nil {
			s.logf("task %s: record closeout: %v", t.ID, err)
			return
		}
	}
	s.turnJudged(ctx, t.ID, taskDoneCheck{}, nil, "worker_submission")
}

func submissionClaim(text string, positives, negatives []string) bool {
	for _, clause := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return strings.ContainsRune("，。；;\n", r) }) { // i18n-ignore: match punctuation in the original report
		has := func(phrases []string) bool {
			return slices.ContainsFunc(phrases, func(p string) bool { return strings.Contains(clause, p) })
		}
		if has(positives) && !has(negatives) {
			return true
		}
	}
	return false
}

func submissionClaimsCI(text string) bool {
	return submissionClaim(text, []string{"ci passed", "ci green", "ci 通过", "ci通过", "ci 已通过", "ci 检查通过", "ci 全绿", "all checks passed", "checks pass"}, // i18n-ignore: match CI claims in the original report
		[]string{"not passed", "not all checks", "未通过", "尚未", "等待", "待确认"}) // i18n-ignore: match negative CI claims
}

func submittedReport(machine, session, result string, evidence []string, at time.Time) submissionPart {
	p := submissionPart{Machine: machine, Session: session, At: at, Result: result, Link: submissionLink(evidence, result)}
	text := strings.Join(append([]string{result}, evidence...), "\n")
	p.ClaimsCI = submissionClaimsCI(text)
	p.ClaimsLive = submissionClaim(text, []string{"已上线", "已部署", "deployed to production"}, []string{"尚未", "未上线", "未部署", "not deployed", "未确认", "待确认"}) // i18n-ignore: match deployment claims
	p.ClaimsMerged = submissionClaim(text, []string{"已合并", "pr merged", "pr was merged"}, []string{"未合并", "not merged"})                               // i18n-ignore: match merge claims
	if c, _, ok := closeout.Parse(text); ok {
		p.ClaimsLive = c.Deployed == proto.CloseoutYes
		p.ClaimsMerged = c.Merged == proto.CloseoutYes
		p.Conflict = cmp.Or(c.Missing, c.Waiting)
		if c.Status != proto.CloseoutDone {
			p.Conflict = "报告称已交付，交付清单仍标记为未完成" // i18n-ignore: stored submission conflict
		}
	}
	return p
}

func independentSubmissionReview(t Todo) bool {
	negative := []string{"无需", "不需要", "不用", "不必", "取消", "no independent", "not required", "without independent", "not require", "optional"} // i18n-ignore: match negative review instructions
	forms := []string{"独立验收", "独立复核", "独立评审", "独立审查", "independent review", "independent verification"}                                     // i18n-ignore: match independent review criteria
	// A criterion may simply be named "independent review". In a description,
	// require an instruction so work on a review feature is not itself a request for review.
	for _, criterion := range t.Supervision.DoneWhen {
		if submissionClaim(criterion, forms, negative) {
			return true
		}
	}
	var directives []string
	for _, form := range forms {
		for _, prefix := range []string{"需", "需要", "要求", "必须", "请", "经过", "进行", "require ", "requires ", "require an ", "requires an ", "request ", "request an "} { // i18n-ignore: match explicit review requests
			directives = append(directives, prefix+form)
		}
		directives = append(directives, form+" required", form+" is required")
	}
	return submissionClaim(t.Title+"\n"+t.Notes, directives, negative)
}

func (s *Service) submissionEvidence(ctx context.Context, t Todo, p submissionPart) (facts, hold string) {
	hold = p.Conflict
	for _, c := range t.Supervision.Criteria {
		if c.State == "not_met" {
			hold = "仍有未满足的标准：" + c.Criterion // i18n-ignore: review evidence for the conclusion prompt
			break
		}
	}
	pr := p.Link
	if pr == "" || ciPRURL.FindString(pr) != pr {
		pr = t.PRURL
	}
	if ciPRURL.FindString(pr) != pr || pr == "" {
		return
	}
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var f *TodoPRStatus
	// Read the current head: a previously green run may refer to a commit the worker just replaced.
	if forge, ok := s.forge().(prStatusForge); ok {
		match := ciPRURL.FindStringSubmatch(pr)
		number, _ := strconv.Atoi(match[2])
		if current, err := forge.PRStatus(probe, match[1], number); err == nil {
			if old := prFacts(t, pr); current.State == "merged" && old != nil && current.HeadOID != "" && old.HeadOID == current.HeadOID && old.Checks == "success" && old.SuccessfulCheck {
				current.Checks, current.SuccessfulCheck = old.Checks, true
			}
			f = &current
		}
	}
	if f != nil && f.HeadOID != "" {
		switch {
		case f.Checks == "failure":
			facts = "CI 检查失败（" + short(f.HeadOID) + "，" + pr + "）" // i18n-ignore: CI evidence for the conclusion prompt
			if p.ClaimsCI || slices.ContainsFunc(t.Supervision.DoneWhen, submissionClaimsCI) {
				hold = "交付说明或任务标准要求 CI 通过，PR 的 CI 检查失败" // i18n-ignore: stored review hold
			}
		case f.Checks == "success" && f.SuccessfulCheck:
			facts = "CI 检查通过（" + short(f.HeadOID) + "，" + pr + "）" // i18n-ignore: CI evidence for the conclusion prompt
		}
		if p.ClaimsMerged && f.State == "open" {
			hold = "交付报告称已合并，PR 仍处于打开状态" // i18n-ignore: stored review hold
		}
	}
	d := s.checkDeployed(probe, pr)
	switch {
	case d.State == deployIn:
		facts = strings.TrimSpace(facts + " 已上线（Hub " + short(d.Hub) + "）") // i18n-ignore: deployment evidence for the conclusion prompt
	case p.ClaimsLive && d.State == deployOut:
		hold = "交付报告称已上线，运行中的 Hub 未包含这项变更" // i18n-ignore: stored review hold
	case p.ClaimsMerged && d.State == deployUnmerged:
		hold = "交付报告称已合并，PR 仍未合并" // i18n-ignore: stored review hold
	}
	return
}

func (s *Service) clearWorkerSubmission(ctx context.Context, t Todo, machine, session string) {
	if t.Supervision == nil || t.Supervision.Submission == nil {
		return
	}
	_, _, err := s.updateSupervision(ctx, t.ID, func(v *Supervision) bool {
		sub := v.Submission
		if sub == nil {
			return false
		}
		n := len(sub.Parts)
		sub.Parts = slices.DeleteFunc(sub.Parts, func(p submissionPart) bool { return p.Machine == machine && p.Session == session })
		if n == len(sub.Parts) {
			return false
		}
		if len(sub.Parts) == 0 {
			v.Submission = nil
		} else {
			v.Submission = &taskSubmission{Scope: sub.Scope, Parts: sub.Parts}
		}
		return true
	})
	if err != nil {
		s.logf("task %s: invalidate worker submission: %v", t.ID, err)
	}
}

func sameSubmissionAgent(a, b TodoAgent) bool {
	return a.MachineID == b.MachineID && a.SessionID == b.SessionID && a.LinkedAt.Equal(b.LinkedAt) &&
		(a.ReleasedAt == nil) == (b.ReleasedAt == nil) && (a.DismissedAt == nil) == (b.DismissedAt == nil)
}

func (s *Service) submissionWorkers(ctx context.Context, t Todo) []TodoAgent {
	active := slices.DeleteFunc(slices.Clone(t.Agents), func(a TodoAgent) bool { return a.ReleasedAt != nil || a.DismissedAt != nil })
	if len(active) < 2 {
		return active
	}
	agents, reached := s.taskAgentsReached(ctx, t)
	if !reached {
		return active
	}
	superseded := supersededAgents(t, agents)
	return slices.DeleteFunc(active, func(a TodoAgent) bool { return superseded[[2]string{a.MachineID, a.SessionID}] })
}

func (s *Service) recordTaskSubmission(ctx context.Context, t Todo, p submissionPart, work time.Time) error {
	p.Result = clip(oneLine(strings.TrimSpace(p.Result)), 240)
	if p.Result == "" {
		return nil
	}
	scope := submissionScope(t)
	t, ok := s.todoNow(t.ID)
	if !ok || t.Supervision == nil || submissionScope(t) != scope || autoDoneSkip(t, work, true) != "" {
		return nil
	}
	if sub := t.Supervision.Submission; sub != nil && sub.Scope == scope && sub.Notice != "" {
		s.finishTaskSubmission(ctx, t)
		return nil
	}
	if !slices.ContainsFunc(t.Agents, func(a TodoAgent) bool {
		return a.MachineID == p.Machine && a.SessionID == p.Session && a.ReleasedAt == nil && a.DismissedAt == nil && !p.At.Before(a.LinkedAt)
	}) {
		return nil
	}
	// Keep each worker's receipt even if its peers are still working.
	v, _, err := s.updateSupervision(ctx, t.ID, func(v *Supervision) bool {
		current := t
		current.Supervision = v
		if submissionScope(current) != scope {
			return false
		}
		if v.Submission == nil || v.Submission.Scope != scope {
			v.Submission = &taskSubmission{Scope: scope}
		}
		sub := v.Submission
		if sub.Notice != "" {
			return false
		}
		for i, old := range sub.Parts {
			if old.Machine == p.Machine && old.Session == p.Session {
				if !old.At.Before(p.At) {
					return false
				}
				sub.Parts[i] = p
				return true
			}
		}
		sub.Parts = append(sub.Parts, p)
		return true
	})
	if err != nil {
		return err
	}
	t.Supervision = &v
	return s.completeSubmissionParts(ctx, t, work)
}

func (s *Service) completeSubmissionParts(ctx context.Context, t Todo, work time.Time) error {
	v := t.Supervision
	scope := submissionScope(t)
	if v.Submission == nil || v.Submission.Scope != scope || v.Submission.Notice != "" || t.DoneAt != nil {
		return nil
	}
	parts := v.Submission.Parts
	var required []submissionPart
	for _, a := range s.submissionWorkers(ctx, t) {
		i := slices.IndexFunc(parts, func(part submissionPart) bool {
			return a.MachineID == part.Machine && a.SessionID == part.Session && !part.At.Before(a.LinkedAt)
		})
		if i < 0 {
			return nil
		}
		required = append(required, parts[i])
	}
	if len(required) == 0 {
		return nil
	}
	var results, links, observations []string
	hold := ""
	if independentSubmissionReview(t) {
		hold = "任务要求独立验收" // i18n-ignore: stored review hold
	}
	for _, part := range required {
		results = append(results, part.Result)
		if part.Link != "" {
			links = append(links, part.Link)
		}
		facts, conflict := s.submissionEvidence(ctx, t, part)
		if facts != "" {
			observations = append(observations, facts)
		}
		hold = cmp.Or(conflict, hold)
	}
	if t.Supervision.Waits != nil || t.Supervision.state(t) == reviewNeedsUser || t.Supervision.state(t) == reviewParked ||
		(t.Supervision.AutoReview != nil && t.Supervision.AutoReview.Round == t.Supervision.Round && t.Supervision.AutoReview.State != autoClean) {
		hold = cmp.Or(hold, "任务还有待处理的决定或评审") // i18n-ignore: stored review hold
	}
	main := s.settings(ctx).Main
	reason := clip(strings.Join(results, "；"), 240) // i18n-ignore: stored submission delimiter
	direction, _ := s.conclusionDirection(ctx, "", t, *v)
	taskURL := todoLink(s.webBase(ctx), t.ID)
	// Persona renders the delivered copy's absolute path as a file link on the receiving computer.
	if len(links) == 0 {
		for _, file := range s.taskFilesNow(t.ID) {
			if file.Error == "" && file.local() != "" {
				links = append(links, file.local())
			}
		}
	}
	if len(links) == 0 && t.PRURL != "" {
		links = append(links, t.PRURL)
	}
	text := prompts.RenderTaskConclusion(prompts.TaskConclusion{Submitted: true, Direction: direction, Title: clip(oneLine(t.Title), 80),
		Reason: reason, Link: strings.Join(links, " "), TaskLink: taskURL, VerifiedFacts: strings.Join(observations, "；"), ReviewReason: hold}) // i18n-ignore: conclusion prompt delimiter
	s.tasks.completionMu.Lock()
	cur, ok := s.todoNow(t.ID)
	valid := ok && cur.Supervision != nil && submissionScope(cur) == scope && slices.EqualFunc(cur.Agents, t.Agents, sameSubmissionAgent) && cur.Supervision.UpdatedAt.Equal(v.UpdatedAt) && !s.closedSince(t.ID, work) && s.taskWorkCurrent(t.ID, work)
	var err error
	if valid {
		_, _, err = s.updateSupervision(ctx, t.ID, func(v *Supervision) bool {
			sub := v.Submission
			if sub == nil || sub.Scope != scope || sub.Notice != "" || !slices.Equal(sub.Parts, parts) {
				return false
			}
			if hold == "" && v.State == reviewPending {
				v.State = ""
			}
			sub.At, sub.Main, sub.Notice, sub.Reason, sub.Hold = time.Now().UTC(), main, text, "Agent 已交付："+reason, hold // i18n-ignore: stored supervision reason
			return true
		})
	}
	s.tasks.completionMu.Unlock()
	if err == nil && valid {
		if cur, ok := s.todoNow(t.ID); ok {
			s.finishTaskSubmission(ctx, cur)
		}
	}
	return err
}

func (s *Service) finishTaskSubmission(ctx context.Context, t Todo) {
	if _, busy := s.submissionSends.LoadOrStore(t.ID, true); busy {
		return
	}
	defer s.submissionSends.Delete(t.ID)
	cur, ok := s.todoNow(t.ID)
	if !ok || cur.Supervision == nil {
		return
	}
	sub := cur.Supervision.Submission
	if sub == nil || sub.Notice == "" || sub.Told || sub.Scope != submissionScope(cur) || cur.Cancelled() {
		return
	}
	if cur.DoneAt != nil && (cur.DoneBy != db.DoneByAuto || cur.DoneReason != sub.Reason) {
		return
	}
	if sub.Hold == "" && cur.DoneAt == nil {
		s.tasks.completionMu.Lock()
		current, exists := s.todoNow(cur.ID)
		closed := false
		var err error
		if exists && current.Supervision != nil && current.Supervision.Submission != nil && current.Supervision.Submission.At.Equal(sub.At) &&
			submissionScope(current) == sub.Scope && s.taskWorkCurrent(cur.ID, sub.At) && !s.closedSince(cur.ID, sub.At) {
			closed, err = s.autoDoneTodo(ctx, cur.ID, sub.Reason, sub.At)
		}
		s.tasks.completionMu.Unlock()
		if err != nil || !closed {
			return
		}
	}
	if sub.Hold != "" && cur.DoneAt == nil {
		// A configured independent reviewer gets the exception. Otherwise leave it
		// available for an explicit review and send the exceptional signal to its owner.
		if !s.autoReviewBegin(ctx, cur, sub.At, sub.Hold) {
			_, _, err := s.updateSupervision(ctx, cur.ID, func(v *Supervision) bool {
				if st := v.state(cur); st != "" && st != reviewRework {
					return false
				}
				v.State = reviewPending
				return true
			})
			if err != nil {
				return
			}
		}
	}
	send, cancel := context.WithTimeout(ctx, mainConclusionSendTimeout)
	defer cancel()
	msg := relayMsg{From: cur.ID, FromTitle: cur.Title, Tool: taskConclusionTool, At: sub.At, Text: sub.Notice}
	if !s.relayOrQueue(send, sub.Main, msg) {
		return
	}
	v, _, err := s.updateSupervision(ctx, cur.ID, func(v *Supervision) bool {
		if v.Submission == nil || v.Submission.Notice != sub.Notice || !v.Submission.At.Equal(sub.At) {
			return false
		}
		v.Submission.Told = true
		return true
	})
	if err != nil {
		s.logf("task %s: saving delivery receipt: %v", cur.ID, err)
		return
	}
	if sub.Hold != "" && v.State == reviewPending {
		s.signal(superviseSignal{Todo: cur.ID, Kind: sigReview, Key: reviewKey(&v), Detail: sub.Hold})
	}
}

func (s *Service) retryTaskSubmissions(ctx context.Context) {
	for _, t := range s.todosWhere(ctx, "*", func(t *Todo) bool {
		return t.Supervision != nil && t.Supervision.Submission != nil && !t.Supervision.Submission.Told && t.Supervision.Submission.Scope == submissionScope(*t)
	}) {
		sub := t.Supervision.Submission
		if sub.Notice != "" {
			s.finishTaskSubmission(ctx, t)
			continue
		}
		if n := len(sub.Parts); n > 0 {
			work := sub.Parts[0].At
			for _, p := range sub.Parts {
				if p.At.After(work) {
					work = p.At
				}
			}
			if err := s.completeSubmissionParts(ctx, t, work); err != nil {
				s.logf("task %s: retry submission: %v", t.ID, err)
			}
		}
	}
}
