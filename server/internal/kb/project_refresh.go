package kb

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/prompts"
)

// projectRetry is a project whose rewrite failed: how many times in a row, and when it may be tried again. Kept in the
// engine's memory, not in the project's file: PutProject would bump its Updated time and tell the clients about a
// change that is not one, and after a restart one more try is cheap.
type projectRetry struct {
	failures int
	at       time.Time
	// about is what failed (a recording's revision, an item's title and time): a source changed since is tried at
	// once, its failures forgotten. "" for steps without a cheap change signal (projects, topics' sources).
	about string
	// chunk: a knowledge points source whose distill call ran out of time: how many timeline lines its next call
	// carries at most (#4350); 0 for no cap.
	chunk int
}

// retrySet is a step's sources whose call failed, by key: the knowledge base's steps that call the model per source
// (projects, topics, recordings, items) put a failing one off this way (retryWait), so it costs a call now and then,
// not every round. Safe for concurrent use: the knowledge points lane runs two calls of a step at once (#4247). It
// lives on the Service's knowledge base state, not the engine, so a new engine (the hub's settings changed) keeps it.
type retrySet struct {
	mu sync.Mutex
	m  map[string]projectRetry
}

// waits: key failed about about and its next try is not due at now. One that changed since waits no more.
func (r *retrySet) waits(key, about string, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	f, ok := r.m[key]
	return ok && f.about == about && now.Before(f.at)
}

// fail counts one more failure in a row of key, about what it was asked about, and returns its new state: how many
// failures, and when it may be tried again. A failure about something else starts the count again.
func (r *retrySet) fail(key, about string) projectRetry {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.m == nil {
		r.m = map[string]projectRetry{}
	}
	f := r.m[key]
	if f.about != about {
		f = projectRetry{about: about}
	}
	f.failures++
	f.at = time.Now().Add(retryWait(f.failures))
	r.m[key] = f
	return f
}

// chunk is how many timeline lines key's next distill call carries at most (shrink); 0 for no cap.
func (r *retrySet) chunk(key string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.m[key].chunk
}

// shrink caps key's next distill call at lines (after fail: it keeps the failure's wait). clear forgets it.
func (r *retrySet) shrink(key string, lines int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if f, ok := r.m[key]; ok {
		f.chunk = lines
		r.m[key] = f
	}
}

// clear forgets key's failures (it succeeded).
func (r *retrySet) clear(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.m, key)
}

// keep forgets the failures of every key not in due (done, merged or gone in the meantime).
func (r *retrySet) keep(due map[string]bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for key := range r.m {
		if !due[key] {
			delete(r.m, key)
		}
	}
}

// deferred: err puts the work off rather than failing it, so nothing waits for it and the step stops: the connection is
// paused, no model is set up for it (the next round asks again, as before; not a source's fault), or the run ended.
func deferred(ctx context.Context, err error) bool {
	return ai.IsPaused(err) || ai.IsNotConfigured(err) || ctx.Err() != nil
}

type projectDigest struct {
	Summary    string     `json:"summary"`
	OneLine    string     `json:"one_line"`
	Goal       string     `json:"goal"`
	Kind       string     `json:"kind"`
	Status     string     `json:"status"`
	Importance string     `json:"importance"`
	Relevance  modelScore `json:"relevance"`
	Tags       []string   `json:"tags"`
	Keywords   []string   `json:"keywords"`
}

const (
	// projectRefreshCooldown is the default minimum wait between two automatic rewrites of the same project,
	// unless at least projectRefreshBatch new timeline lines have accumulated since the last rewrite.
	projectRefreshCooldown = 10 * time.Minute
	projectRefreshBatch    = 10
)

func (e *Engine) projectRefreshCooldown() time.Duration {
	if e.ProjectRefreshCooldown < 0 {
		return 0
	}
	if e.ProjectRefreshCooldown > 0 {
		return e.ProjectRefreshCooldown
	}
	return projectRefreshCooldown
}

func (e *Engine) projectRefreshBatch() int {
	if e.ProjectRefreshBatch < 0 {
		return 0
	}
	if e.ProjectRefreshBatch > 0 {
		return e.ProjectRefreshBatch
	}
	return projectRefreshBatch
}

// projectRefreshDue reports whether a dirty project is eligible for an automatic rewrite at now:
// never refreshed before, past its cooldown window, or accumulated at least projectRefreshBatch new log lines.
func (e *Engine) projectRefreshDue(p *Project, now time.Time) bool {
	cooldown := e.projectRefreshCooldown()
	if cooldown <= 0 || p.RefreshedAt.IsZero() || now.Sub(p.RefreshedAt) >= cooldown {
		return true
	}
	if batch := e.projectRefreshBatch(); batch > 0 {
		if e.Store.logLineCount(p.Slug)-p.RefreshedLines >= batch {
			return true
		}
	}
	return false
}

// RefreshProjects rewrites the summaries of projects with news, at most max model calls per run, failed ones included
// (they cost a call as much as the others; a project gone meanwhile costs none); it returns how many it rewrote. A
// project recently rewritten waits through its automatic cooldown (projectRefreshCooldown) unless enough new timeline
// lines accumulate (projectRefreshBatch); its Dirty flag stays set so nothing is lost across runs or restarts. A
// project whose rewrite failed waits like a chat whose compression failed (retryWait), so a model that keeps failing
// (2026-11-08: a model name the endpoint did not serve, 404 every two minutes) does not cost a call and a log line
// every round. Only the knowledge base loop calls it.
func (e *Engine) RefreshProjects(ctx context.Context, max int) int {
	return e.refreshProjects(ctx, max, true)
}

// RefreshProjectsNow rewrites up to max dirty projects immediately, bypassing automatic cooldown and failure backoff.
func (e *Engine) RefreshProjectsNow(ctx context.Context, max int) int {
	return e.refreshProjects(ctx, max, false)
}

// RefreshProjectNow rewrites one project immediately, bypassing automatic cooldown and failure backoff.
func (e *Engine) RefreshProjectNow(ctx context.Context, slug string) error {
	if e.Store.ReadOnly() {
		return ErrReadOnly
	}
	if e.Model == nil {
		return nil
	}
	p, ok := e.Store.Project(slug)
	if !ok {
		return ErrNotFound
	}
	_, err := e.refreshProjectCall(ctx, p)
	if err == nil {
		e.retries().projects.clear(p.Slug)
	}
	return err
}

func (e *Engine) refreshProjects(ctx context.Context, max int, throttle bool) int {
	if e.Model == nil {
		return 0
	}
	now := e.now()
	var dirty []*Project
	live := map[string]bool{}
	for _, p := range e.Store.Projects() {
		if p.Dirty && p.Status != "ignored" && p.Live() {
			live[p.Slug] = true
			if throttle && e.retries().projects.waits(p.Slug, "", now) {
				continue
			}
			if throttle && !e.projectRefreshDue(p, now) {
				continue
			}
			dirty = append(dirty, p)
		}
	}
	e.retries().projects.keep(live) // done, merged or gone in the meantime
	sort.Slice(dirty, func(i, j int) bool { return dirty[i].Relevance > dirty[j].Relevance })
	n, calls := 0, 0
	for _, p := range dirty {
		if calls >= max || ctx.Err() != nil {
			break
		}
		called, err := e.refreshProjectCall(ctx, p)
		if called {
			calls++
		}
		if err != nil {
			if deferred(ctx, err) { // the connection is held, no model, or the run ended: the rest wait (still dirty)
				break
			}
			r := e.retries().projects.fail(p.Slug, "")
			e.logf("project %s: %v (failed %d time(s) in a row, next try in %s)", p.Slug, err, r.failures, retryWait(r.failures))
			continue
		}
		e.retries().projects.clear(p.Slug)
		if called {
			n++
		}
	}
	return n
}

func (e *Engine) refreshProject(ctx context.Context, p *Project) error {
	_, err := e.refreshProjectCall(ctx, p)
	return err
}

// refreshProjectCall rewrites p's summary; called: the model was asked (not for a project gone meanwhile).
func (e *Engine) refreshProjectCall(ctx context.Context, p *Project) (called bool, err error) {
	current, ok := e.Store.Project(p.Slug)
	if !ok {
		return false, nil
	}
	p = current
	in := e.projectInput(p)
	var d projectDigest
	cctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	if err := e.modelFor("kb.project").JSONMax(cctx, prompts.RenderKBProject(prompts.KBOwner{Owner: e.ownerName()}), prompts.RenderKBProjectInput(in), 8000, &d); err != nil {
		return true, err
	}
	return true, e.commitProject(p, in, d)
}

func (e *Engine) projectInput(p *Project) prompts.KBProjectInput {
	in := prompts.KBProjectInput{Pinned: p.Pinned, Name: p.Name, Kind: p.Kind, Aliases: sortedStrings(p.Aliases), Tags: e.TopTags(40),
		Summary: e.Store.Summary(KindProject, p.Slug), Log: e.Store.Log(p.Slug, 40)}
	for i, cid := range p.Chats {
		if i >= 8 {
			break
		}
		sum := e.Store.Summary(KindChat, cid)
		if r := []rune(sum); len(r) > 1500 {
			sum = string(r[:1500]) + "…"
		}
		pc := prompts.KBProjectChat{ID: cid, Summary: sum}
		if c, ok := e.Store.Chat(cid); ok && c.State != "" { // the source's fact, so the rewrite need not guess it (#9427)
			pc.State = c.State
			if !c.StateAt.IsZero() {
				pc.StateAt = c.StateAt.In(e.Store.Zone()).Format("2006-01-02")
			}
		}
		in.Chats = append(in.Chats, pc)
	}
	sort.Slice(in.Chats, func(i, j int) bool { return in.Chats[i].ID < in.Chats[j].ID })
	in.Moments = e.projectMomentsForPrompt(p, 5)
	return in
}
