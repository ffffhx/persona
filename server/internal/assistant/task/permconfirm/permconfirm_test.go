package permconfirm_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	placementrank "github.com/nwverse/persona/server/internal/assistant/placement"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/jsonsubset"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSupportsConfirmedMode(t *testing.T) {
	for _, tc := range []struct {
		agent, host, source string
		autoAccept          bool
		mode                string
		want                bool
	}{
		{"agy", "", "zshrc", false, "auto", false},
		{"codex", "", "zshrc", false, "auto", false},
		{"claude", proto.EnginePaseo, "zshrc", false, "auto", false},
		{"claude", "", "zshrc", false, "auto", true},
		{"claude", "", "zshrc", true, "auto", false},
		{"codex", "", "zshrc", false, proto.ModeBypass, true},
		{"agy", proto.HostAgy, "zshrc", false, proto.ModeBypass, true},
		// A resolved launch names the Antigravity companion "companion" (launchadapt), with its own launcher (source agy).
		{"agy", "companion", "agy", false, proto.ModeBypass, true},
		{"agy", "companion", "agy", false, proto.ModeDefault, true}, // the companion applies it (runtime.js)
		{"agy", "companion", "agy", false, "auto", false},
		{"agy", proto.EngineHerdr, "agy", false, proto.ModeBypass, false},
		// Managed Antigravity profiles (e.g. agy@ultra, source agy-profile) run on the companion runtime.
		{"agy", "", proto.AgyProfileSource, false, proto.ModeBypass, true},
		{"agy", "companion", proto.AgyProfileSource, false, proto.ModeBypass, true},
		{"agy", "companion", proto.AgyProfileSource, false, proto.ModeDefault, true},
		{"agy", "companion", proto.AgyProfileSource, false, "auto", false},
		{"agy", proto.EngineHerdr, proto.AgyProfileSource, false, proto.ModeBypass, false},
	} {
		launch := assistantwire.ResolvedLaunchWire{LegacyLauncher: tc.agent, Host: tc.host}
		fit := models.StartAgent{Agent: tc.agent, Snapshot: tc.agent, Source: tc.source, AutoAccept: tc.autoAccept}
		if got := permconfirm.SupportsConfirmedMode("", launch, fit, tc.mode); got != tc.want {
			t.Fatalf("SupportsConfirmedMode(%+v) = %v, want %v", tc, got, tc.want)
		}
	}
}

// A plan task for the Antigravity companion with Full access can start: the preview offers bypass and reports no
// reason, as for any launch the policy supports. The companion applies the mode it is passed (runtime.js), so the
// owner may also pick Ask per request or Accept edits on the card, but not Auto.
func TestEvaluateResolvedPermissionAntigravityCompanionFullAccess(t *testing.T) {
	r := assistantwire.ResolvedLaunchWire{Runtime: "agy", Host: "companion", LegacyMode: proto.ModeBypass}
	fit := models.StartAgent{Agent: "agy", Snapshot: "agy", Source: "agy"}
	var p assistantwire.TaskPermissionPreview
	permconfirm.EvaluateResolvedPermission(&p, "box", "", r, fit, false, false, false, proto.ModeBypass, "", "", "", "", "", nil,
		func() string { return "" }, func() bool { return false })
	if p.Reason != "" || p.Effective != proto.ModeBypass || !slices.Equal(p.AllowedModes, []string{proto.ModeDefault, "acceptEdits", proto.ModeBypass}) {
		t.Fatalf("companion Full access preview = %+v, want effective %q among the companion's modes and no reason", p, proto.ModeBypass)
	}
}

func TestValidateExecutionGrantAndStart(t *testing.T) {
	grant := db.TodoDecisionRow{
		ID:                 "dec_1",
		ExecutionMode:      proto.ModeDefault,
		ExecutionWorkspace: "/code/app",
		ExecutionRole:      "dev",
		ExecutionAgent:     "claude",
		ExecutionLauncher:  "claude",
		ExecutionHost:      "herdr",
	}
	if err := permconfirm.ValidateExecutionGrant(grant, "claude", "herdr", "different", "/code/app", "/code/app", true, true, "", "", false, false, ""); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("changed role accepted: %v", err)
	}
	if err := permconfirm.ValidateExecutionGrant(grant, "claude", "herdr", "dev", "/code/app", "/code/app", true, true, proto.ModeDefault, "", false, false, ""); err != nil {
		t.Fatalf("matching grant refused: %v", err)
	}
	launch := assistantwire.ResolvedLaunchWire{Preset: "dev", LegacyLauncher: "claude", Host: "herdr", LegacyMode: proto.ModeDefault}
	fit := models.StartAgent{Agent: "claude", Snapshot: "claude", Source: "zshrc"}
	if err := permconfirm.ValidateExecutionStart(false, proto.ModeDefault, "box", "herdr", "box", "dec_1", launch, fit, grant, true); err != nil {
		t.Fatalf("matching execution start refused: %v", err)
	}
	if err := permconfirm.ValidateExecutionStart(false, proto.ModeBypass, "box", "herdr", "box", "dec_1", launch, fit, grant, true); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("mismatched mode accepted: %v", err)
	}
}

func TestValidateTaskPermissionStart(t *testing.T) {
	r := assistantwire.ResolvedLaunchWire{Preset: "dev", LegacyLauncher: "claude", LegacyMode: proto.ModeBypass}
	fit := models.StartAgent{Agent: "claude", Snapshot: "claude", Source: "zshrc"}
	p := assistantwire.TaskPermissionPreview{Effective: proto.ModeBypass, AllowedModes: []string{proto.ModeBypass}, Workspace: "/code/app", Revision: "v1"}
	permconfirm.FillTarget(&p, "box", "", r, fit)
	if err := permconfirm.ValidateTaskPermissionStart(&p, false, proto.ModeBypass, "", "box", "", "/code/app", "", r, fit); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*assistantwire.ResolvedLaunchWire){
		func(r *assistantwire.ResolvedLaunchWire) { r.LegacyMode = proto.ModeDefault },
		func(r *assistantwire.ResolvedLaunchWire) { r.Preset = "different" },
		func(r *assistantwire.ResolvedLaunchWire) { r.Host = proto.EnginePaseo },
	} {
		other := r
		change(&other)
		if err := permconfirm.ValidateTaskPermissionStart(&p, false, proto.ModeBypass, "", "box", "", "/code/app", "", other, fit); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
			t.Fatalf("drift accepted: %+v", other)
		}
	}
}

func TestBuildExecutionOfferAndBlockDependents(t *testing.T) {
	preview := assistantwire.TaskPermissionPreview{
		Effective: proto.ModeBypass, Source: "agent", RoleLabel: "Dev", RoleHandle: "dev",
		Machine: "box", Launcher: "claude", Agent: "claude", Workspace: "/code/app",
		AllowedModes: []string{proto.ModeDefault, proto.ModeBypass}, Revision: "rev1",
	}
	offer := permconfirm.BuildExecutionOffer(preview, "sess1", time.Unix(100, 0).UTC(), "scope1")
	if offer.RoleLabel != "Dev" || offer.RoleHandle != "dev" || offer.Revision == "" {
		t.Fatalf("unexpected offer: %+v", offer)
	}

	previews := []assistantwire.TaskPermissionPreview{
		{Revision: "a"},
		{Revision: "b"},
		{Revision: "c", Reason: "readonly"},
		{},
	}
	afters := [][]string{{}, {"todo_c"}, {}, {}}
	partOfs := []string{"todo_b", "", "", ""}
	reserved := []string{"todo_a", "todo_b", "todo_c", ""}
	reuse := []string{"", "", "", ""}
	ready, blocked := permconfirm.BlockDependents(previews, afters, partOfs, reserved, reuse)
	if ready != 0 || blocked != 3 || previews[0].Reason != "blocked_dependency" || previews[1].Reason != "blocked_dependency" {
		t.Fatalf("ready=%d blocked=%d previews=%+v", ready, blocked, previews)
	}
}

func TestHandleStartGuards(t *testing.T) {
	lang := func(*http.Request) i18n.Lang { return i18n.Lang("en") }
	owner := func(ctx context.Context) context.Context { return ctx }
	writeErr := func(w http.ResponseWriter, _ *http.Request, err error) {
		http.Error(w, err.Error(), http.StatusBadRequest)
	}

	// Read-only role -> 403
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/start", strings.NewReader(`{}`))
	permconfirm.HandleStart[struct{}](w, r, true, func(*http.Request) bool { return false }, owner, lang, nil, writeErr)
	if w.Code != http.StatusForbidden {
		t.Fatalf("readonly = %d, want 403", w.Code)
	}

	// Missing preview on reviewed start -> 409 permission_preview_required
	w = httptest.NewRecorder()
	r = httptest.NewRequest(http.MethodPost, "/start", strings.NewReader(`{}`))
	permconfirm.HandleStart[struct{}](w, r, true, func(*http.Request) bool { return true }, owner, lang, nil, writeErr)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "permission_preview_required") {
		t.Fatalf("missing preview = %d %s", w.Code, w.Body.String())
	}

	// Conflict review -> 409 permission_preview_changed with counts
	w = httptest.NewRecorder()
	body, _ := json.Marshal(map[string]any{"permissions": []assistantwire.TaskPermissionPreview{{Revision: "old"}}})
	r = httptest.NewRequest(http.MethodPost, "/start", strings.NewReader(string(body)))
	permconfirm.HandleStart[struct{}](w, r, true, func(*http.Request) bool { return true }, owner, lang,
		func(context.Context, string, []struct{}, bool, []int, []int, []assistantwire.TaskPermissionPreview, bool) (any, error) {
			return nil, permconfirm.CheckConfirmedReview(
				[]assistantwire.TaskPermissionPreview{{Revision: "old"}},
				[]assistantwire.TaskPermissionPreview{{Revision: "new", Reason: "unsupported"}},
				0, 1, false,
			)
		}, writeErr)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "permission_preview_changed") || !strings.Contains(w.Body.String(), `"blocked_count":1`) {
		t.Fatalf("conflict = %d %s", w.Code, w.Body.String())
	}
}

func TestContinuationHelpersAndRetrySave(t *testing.T) {
	linked := time.Unix(100, 0).UTC()
	asked := linked.Add(10 * time.Second)
	decided := asked.Add(5 * time.Second)
	scopeAt := decided.Add(5 * time.Second)
	rows := []db.TodoDecisionRow{{
		ID: "dec1", TodoID: "t1", GrantsExecute: true, Source: db.DecisionCard,
		SourceMachine: "box", SourceSession: "s1", SourceMessage: "ask:decision:" + asked.Format(time.RFC3339Nano),
		CreatedAt: decided, ExecutionMode: proto.ModeDefault,
	}}
	if got, ok := permconfirm.FindContinuationDecision(rows, "t1", "dec1", "box", "s1", "ask:decision:", linked, scopeAt); !ok || got.ID != "dec1" {
		t.Fatalf("FindContinuationDecision = %+v, %v", got, ok)
	}
	ordinaryCard := rows[0]
	ordinaryCard.GrantsExecute = false
	if got, ok := permconfirm.FindContinuationDecisionCard([]db.TodoDecisionRow{ordinaryCard}, "t1", "dec1", linked, scopeAt); !ok || got.ID != "dec1" {
		t.Fatalf("FindContinuationDecisionCard = %+v, %v", got, ok)
	}
	if _, ok := permconfirm.FindContinuationDecision([]db.TodoDecisionRow{ordinaryCard}, "t1", "dec1", "box", "s1", "ask:decision:", linked, scopeAt); ok {
		t.Fatal("ordinary card answer gained execute authorization")
	}
	if !permconfirm.ContinuationPermissionAllowed("plan", proto.ModeDefault, true, false, false, "box", "box", true, rows[0]) {
		t.Fatal("approved continuation refused")
	}
	if permconfirm.ContinuationPermissionAllowed("plan", proto.ModeBypass, true, false, false, "box", "box", true, rows[0]) {
		t.Fatal("escalated continuation allowed")
	}
}

func TestResumedUnchanged(t *testing.T) {
	encode := func(tasks []string) json.RawMessage { raw, _ := json.Marshal(tasks); return raw }
	reviewed, excluded := []string{"started", "deferred"}, map[int]bool{0: true}
	if !permconfirm.ResumedUnchanged([]string{"started and running", "deferred"}, reviewed, excluded, encode) {
		t.Fatal("progress of an already started task refused the resume")
	}
	if permconfirm.ResumedUnchanged([]string{"started", "resumed elsewhere"}, reviewed, excluded, encode) {
		t.Fatal("a resumed task that changed since the review was claimed")
	}
	if permconfirm.ResumedUnchanged([]string{"started"}, reviewed, excluded, encode) {
		t.Fatal("a plan that lost a task since the review was claimed")
	}
}

func TestApplyPlanEditFieldsClearsRepoOnAuto(t *testing.T) {
	machine, policy, title, prompt, cwd := "box", "", "Fix", "Run", "/repo"
	launcher, model, tier, effort, speed, permission := "", "", "", "", "", ""
	forceMachine, forceReason, repo := true, "pin", "github.com/org/repo"
	var callerPerm *string
	inferredCleared := false

	// Switching to auto clears ForceMachine, ForceReason, Repo, and inferred workspace.
	loc := placementrank.NewWorkspaceLocality(false, false, false, "existing", true, false)
	if err := permconfirm.ApplyPlanEditFields(
		&machine, &policy, "auto", "", loc,
		&title, &prompt, &cwd, &launcher, &model, &tier, &effort, &speed, &permission,
		"", "", "", "", "", "", "", "", "",
		&callerPerm, &forceMachine, &forceReason, &repo, false, "",
		func() {}, func() {}, func() { inferredCleared = true }, func() {}, func() {},
	); err != nil {
		t.Fatalf("ApplyPlanEditFields(auto): %v", err)
	}
	if repo != "" || forceMachine || forceReason != "" || machine != "" || !inferredCleared {
		t.Fatalf("after auto: machine=%q repo=%q force=%v reason=%q inferredCleared=%v", machine, repo, forceMachine, forceReason, inferredCleared)
	}

	// Keeping a pinned machine preserves Repo.
	machine, repo = "box", "github.com/org/repo"
	if err := permconfirm.ApplyPlanEditFields(
		&machine, &policy, "box", "", placementrank.WorkspaceLocality{},
		&title, &prompt, &cwd, &launcher, &model, &tier, &effort, &speed, &permission,
		"", "", "", "", "", "", "", "", "",
		&callerPerm, &forceMachine, &forceReason, &repo, false, "",
		func() {}, func() {}, func() {}, func() {}, func() {},
	); err != nil {
		t.Fatalf("ApplyPlanEditFields(pinned): %v", err)
	}
	if repo != "github.com/org/repo" {
		t.Fatalf("pinned edit cleared repo: %q", repo)
	}
}

func TestBuildPlanReviewSkippedRowEmitsEmptyAllowedModesAndMatchesSchema(t *testing.T) {
	type task struct {
		deferred bool
		title    string
	}
	tasks := []task{
		{deferred: false, title: "Already started"},
		{deferred: true, title: "Deferred task"},
	}
	rev, err := permconfirm.BuildPlanReview(
		tasks,
		nil,
		nil,
		true,
		func(task) bool { return false },
		func(tk task) bool { return tk.deferred },
		func(_ int, _ task) (assistantwire.TaskPermissionPreview, *assistantwire.RolePipelineStage, error) {
			return assistantwire.TaskPermissionPreview{
				Requested: proto.ModeDefault,
				Effective: proto.ModeDefault,
				Source:    "once",
				Revision:  "rev-2",
				Machine:   "box",
				Workspace: "/code/app",
				Launcher:  "claude",
				Agent:     "claude",
				// Nil AllowedModes must be normalized to [] to match schema.
			}, nil, nil
		},
		func(task) []string { return nil },
		func(task) string { return "" },
		func(task) string { return "" },
		func(task) string { return "" },
		func(int, []int, []int) (map[int]bool, map[int]bool, error) {
			return map[int]bool{}, map[int]bool{}, nil
		},
		func(err error) error { return err },
	)
	if err != nil {
		t.Fatalf("BuildPlanReview: %v", err)
	}
	review := rev.Review()
	if review.Permissions[0].AllowedModes == nil || len(review.Permissions[0].AllowedModes) != 0 {
		t.Fatalf("skipped row AllowedModes = %#v, want non-nil empty slice", review.Permissions[0].AllowedModes)
	}
	if review.Permissions[1].AllowedModes == nil || len(review.Permissions[1].AllowedModes) != 0 {
		t.Fatalf("reviewed row AllowedModes = %#v, want non-nil empty slice", review.Permissions[1].AllowedModes)
	}

	raw, err := json.Marshal(review)
	if err != nil {
		t.Fatalf("marshal review: %v", err)
	}
	if strings.Contains(string(raw), `"allowed_modes":null`) {
		t.Fatalf("review JSON emitted null allowed_modes: %s", raw)
	}

	schemaPath := filepath.Join("..", "..", "..", "..", "..", "schema", "wire", "plan-permissions.schema.json")
	schemaBytes, err := os.ReadFile(schemaPath)
	if err != nil {
		t.Fatalf("read schema %s: %v", schemaPath, err)
	}
	root, err := jsonsubset.Compile(schemaBytes)
	if err != nil {
		t.Fatalf("compile schema: %v", err)
	}
	v, err := jsonsubset.Decode(raw)
	if err != nil {
		t.Fatalf("decode review for schema check: %v", err)
	}
	schema, _ := root["$defs"].(map[string]any)["PlanPermissionReview"].(map[string]any)
	if schema == nil {
		t.Fatal("PlanPermissionReview definition missing from schema")
	}
	if problem := jsonsubset.ValidateAt(root, schema, v, "$", 0); problem != "" {
		t.Fatalf("PlanPermissionReview schema validation failed for %s: %s", raw, problem)
	}

	// CheckConfirmedReview accepts both canonical empty slice and legacy nil slice.
	if err := permconfirm.CheckConfirmedReview(review.Permissions, review.Permissions, review.ReadyCount, review.BlockedCount, false); err != nil {
		t.Fatalf("canonical empty slice rejected: %v", err)
	}
	legacy := []assistantwire.TaskPermissionPreview{
		{},
		review.Permissions[1],
	}
	legacy[1].AllowedModes = nil
	if err := permconfirm.CheckConfirmedReview(legacy, review.Permissions, review.ReadyCount, review.BlockedCount, false); err != nil {
		t.Fatalf("legacy nil AllowedModes rejected: %v", err)
	}
}

func TestReplacementOwner(t *testing.T) {
	for _, tc := range []struct {
		name, origin, assigned, supervisor string
		allow                              bool
	}{
		{"planner", "topic", "", "topic", true},
		{"space lead", "topic", "", "lead", true},
		{"chosen supervisor", "topic", "direction", "direction", true},
		{"different supervisor", "topic", "", "another", false},
		{"replaced explicit lead", "topic", "direction", "lead", false},
		{"transferred origin", "another", "", "lead", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := permconfirm.ValidateReplacementOwner("topic", tc.origin, tc.assigned, tc.supervisor, func() string { return "lead" })
			if tc.allow && err != nil || !tc.allow && !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
				t.Fatalf("ownership decision: %v", err)
			}
		})
	}
}

func TestTaskPermissionPlanCeiling(t *testing.T) {
	r := assistantwire.ResolvedLaunchWire{LegacyLauncher: "claude", LegacyMode: proto.ModePlan}
	fit := models.StartAgent{Agent: "claude", Snapshot: "claude", Source: "zshrc"}
	p := assistantwire.TaskPermissionPreview{Effective: proto.ModePlan, AllowedModes: []string{proto.ModePlan}, Workspace: "/code/app", Revision: "v1"}
	permconfirm.FillTarget(&p, "box", "", r, fit)
	for _, tc := range []struct{ approved, want string }{
		{"plan", "workspace"}, {"workspace", "workspace"}, {"full", "full"}, {"", "readonly"}, {"readonly", "readonly"},
	} {
		for _, actual := range []string{"readonly", "workspace", "full"} {
			r.Capability = actual
			err := permconfirm.ValidateTaskPermissionStart(&p, false, proto.ModePlan, tc.approved, "box", "", "/code/app", "", r, fit)
			if (err == nil) != (actual == tc.want) {
				t.Errorf("approved %q, actual %q: %v", tc.approved, actual, err)
			}
		}
	}
}

func TestWorkerPermissionAfterPlanApproval(t *testing.T) {
	for _, tc := range []struct {
		mode, capability, actual string
		start, live              bool
	}{
		{proto.ModePlan, "full", proto.ModePlan, true, true},
		{proto.ModePlan, "full", proto.ModeBypass, false, true},
		{proto.ModePlan, "workspace", "acceptEdits", false, true},
		{proto.ModePlan, "plan", proto.ModeDefault, false, true},
		{proto.ModePlan, "workspace", proto.ModeBypass, false, false},
		{proto.ModePlan, "full", "unknown", false, false},
		{proto.ModeBypass, "full", "acceptEdits", false, false},
		{proto.ModeBypass, "full", "", true, true},
	} {
		if permconfirm.MatchesWorkerMode(tc.mode, tc.capability, tc.actual, false) != tc.start ||
			permconfirm.MatchesWorkerMode(tc.mode, tc.capability, tc.actual, true) != tc.live {
			t.Errorf("unexpected mode check: %+v", tc)
		}
	}
}

func TestCheckLaunchParamsPinsWorkspaceAndMode(t *testing.T) {
	const checkout, source = "/managed/checkout", "/repo"
	target := &assistantwire.TaskPermissionPreview{Workspace: checkout, Effective: proto.ModeDefault}
	params := map[string]any{"cwd": checkout, "permission_mode": proto.ModeDefault}
	if err := permconfirm.CheckLaunchParams("", target, source, proto.ModeDefault, params); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ decision, cwd, mode string }{
		{"decision", checkout, proto.ModeDefault}, // a decision also pins the original directory
		{"", source, proto.ModeDefault},
		{"", checkout + "/other", proto.ModeDefault},
		{"", "", proto.ModeDefault},
		{"", checkout, proto.ModeBypass},
	} {
		params["cwd"], params["permission_mode"] = tc.cwd, tc.mode
		if err := permconfirm.CheckLaunchParams(tc.decision, target, source, proto.ModeDefault, params); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
			t.Fatalf("accepted drift %+v: %v", tc, err)
		}
	}
}

func TestConfirmedWorktreeBinding(t *testing.T) {
	const source, preview, checkout = "/repo", "/predicted", "/managed/checkout"
	p := &assistantwire.TaskPermissionPreview{Machine: "box", Workspace: preview, Revision: "card", Effective: proto.ModeDefault}
	ws := &assistantwire.TaskWorkspace{Mode: assistantwire.WorkspaceModeNew, Branch: "topic"}
	r := &assistantwire.TaskWorkspaceResolved{Machine: "box", Path: preview, Branch: "topic"}
	read := func(dir string) proto.RepositoryIdentity {
		return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: dir, Root: dir, CommonDir: "/repo/.git", CommonDirFingerprint: "1:2"}
	}
	w := permconfirm.ReviewWorktree(p, source, ws, r, "", read)
	refused := func(err error) {
		t.Helper()
		if !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
			t.Fatalf("expected permission conflict, got %v", err)
		}
	}
	// Neither a path-only saved card nor a fresh proof for another directory is usable.
	var old permconfirm.Worktree
	if err := json.Unmarshal([]byte(`{"source":"/repo","preview":"/predicted","branch":"topic"}`), &old); err != nil {
		t.Fatal(err)
	}
	_, err := old.Target(p, "box", source, ws, r)
	refused(err)
	refused(w.CheckEngineSource(source, func(string) proto.RepositoryIdentity { return read("/linked") }))
	refused(w.CheckEngineSource(source, func(string) proto.RepositoryIdentity { return proto.RepositoryIdentity{} }))
	target, err := w.Target(p, "box", source, ws, r)
	if err != nil || target != p {
		t.Fatalf("review: %+v, %v", target, err)
	}
	_, err = w.Target(p, "box", "/other", ws, r)
	refused(err)
	r.Path, r.Created = checkout, true
	_, err = w.Target(p, "box", checkout, ws, r)
	refused(err)
	_, err = w.Admit(r, "other")
	refused(err)
	_, err = w.Admit(r, "")
	refused(err)
	_, err = w.AdmitEngine(r, func(dir string) proto.RepositoryIdentity {
		id := read(dir)
		if dir == checkout {
			id.CommonDirFingerprint = "another-clone"
		}
		return id
	})
	refused(err)
	r.Branch = "unrelated"
	_, err = w.AdmitEngine(r, read)
	refused(err)
	r.Branch = "topic"
	bound, err := w.AdmitEngine(r, read)
	if err != nil {
		t.Fatal(err)
	}
	target, err = bound.Target(p, "box", checkout, ws, r)
	if err != nil || target.Workspace != checkout || p.Workspace != preview {
		t.Fatalf("admission: %+v, %v", target, err)
	}
	_, err = bound.Target(p, "elsewhere", checkout, ws, r)
	refused(err)
	ws.Mode = assistantwire.WorkspaceModeExisting
	_, err = bound.Target(p, "box", checkout, ws, r)
	refused(err)
	ws.Mode, r.Path = assistantwire.WorkspaceModeNew, "/substituted"
	_, err = bound.Target(p, "box", r.Path, ws, r)
	refused(err)
	_, err = bound.AdmitEngine(r, read)
	refused(err)
}

func TestConfirmedWorktreeSnapshot(t *testing.T) {
	p := &assistantwire.TaskPermissionPreview{Machine: "box", Workspace: "/planned", Revision: "card"}
	ws := &assistantwire.TaskWorkspace{Mode: assistantwire.WorkspaceModeNew}
	r := &assistantwire.TaskWorkspaceResolved{Machine: "box", Path: p.Workspace}
	w := permconfirm.ReviewWorktree(p, "/repo", ws, r, "repo-a", nil)
	r.Created = true
	if _, err := w.Admit(r, "repo-b"); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("accepted changed source: %v", err)
	}
	if _, err := w.Admit(r, "repo-a"); err != nil {
		t.Fatal(err)
	}
	r.Path = "/other"
	if _, err := w.Admit(r, "repo-a"); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("accepted changed destination: %v", err)
	}
}

func TestEngineReviewNeedsPhysicalRepository(t *testing.T) {
	ws := &assistantwire.TaskWorkspace{Mode: assistantwire.WorkspaceModeNew}
	r := &assistantwire.TaskWorkspaceResolved{Machine: "box", Path: "/planned", Branch: "topic"}
	review := func(id string) assistantwire.TaskPermissionPreview {
		p := assistantwire.TaskPermissionPreview{Machine: "box", Workspace: r.Path, Revision: "card"}
		permconfirm.ReviewWorktree(&p, "/repo", ws, r, "", func(dir string) proto.RepositoryIdentity {
			return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: dir, Root: dir, CommonDir: "/repo/.git", CommonDirFingerprintSupported: true, CommonDirFingerprint: id}
		})
		return p
	}
	if review("").Reason != "unverified" || review("a").Revision == review("b").Revision {
		t.Fatal("card not bound to verified physical directory")
	}
}

func TestEngineIdentityProofCannotBeDowngraded(t *testing.T) {
	ws := &assistantwire.TaskWorkspace{Mode: assistantwire.WorkspaceModeNew}
	for _, fingerprint := range []string{"", "physical-id"} {
		r := &assistantwire.TaskWorkspaceResolved{Machine: "box", Path: "/planned", Branch: "topic"}
		p := &assistantwire.TaskPermissionPreview{Machine: "box", Workspace: r.Path, Revision: "card"}
		// Both generations of v1 nodes preceding the explicit capability.
		read := func(dir string) proto.RepositoryIdentity {
			return proto.RepositoryIdentity{Version: 1, IsRepo: true, PathResolved: true, Cwd: dir, Root: dir,
				CommonDir: "/repo/.git", CommonDirFingerprint: fingerprint, Origin: "file:" + dir + "/local.git"}
		}
		w := permconfirm.ReviewWorktree(p, "/repo", ws, r, "", read)
		if w == nil || p.Revision == "card" {
			t.Fatalf("missing binding for fingerprint %q", fingerprint)
		}
		r.Path, r.Reused = "/linked", true
		bound, err := w.AdmitEngine(r, read)
		if err != nil {
			t.Fatal(err)
		}
		for _, dir := range []string{"/repo", "/linked"} {
			for name, change := range map[string]func(*proto.RepositoryIdentity){
				"missing proof": func(id *proto.RepositoryIdentity) {
					id.CommonDirFingerprintSupported, id.CommonDirFingerprint = true, ""
				},
				"other directory": func(id *proto.RepositoryIdentity) { id.CommonDir = "/other/.git" },
				"unresolved":      func(id *proto.RepositoryIdentity) { id.PathResolved = false },
				"changed proof": func(id *proto.RepositoryIdentity) {
					if fingerprint == "" {
						id.CommonDirFingerprint = "new-id"
					} else {
						id.CommonDirFingerprint = ""
					}
				},
			} {
				_, err := bound.AdmitEngine(r, func(path string) proto.RepositoryIdentity {
					id := read(path)
					if path == dir {
						change(&id)
					}
					return id
				})
				if !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
					t.Fatalf("fingerprint %q, %s at %s: %v", fingerprint, name, dir, err)
				}
			}
		}
	}
}

func TestBuildExecutionOfferActionableReasonsAndTargetDrift(t *testing.T) {
	linked := time.Unix(200, 0).UTC()

	nativePreview := assistantwire.TaskPermissionPreview{
		Source: "native", Machine: "box", Launcher: "codex", Agent: "codex", Workspace: "/repo",
		AllowedModes: []string{proto.ModeBypass}, Revision: "rev-native",
	}
	nativeOffer := permconfirm.BuildExecutionOfferWithTarget(nativePreview, "", "box", "s1", linked, "scope1", nil)
	if nativeOffer.Reason != permconfirm.ReasonNativeUnpinned || len(nativeOffer.AllowedModes) != 0 {
		t.Fatalf("native offer = %+v, want reason %q with empty allowed_modes", nativeOffer, permconfirm.ReasonNativeUnpinned)
	}

	offlinePreview := assistantwire.TaskPermissionPreview{
		Reason: "unverified", Source: "device", Machine: "work", Launcher: "agy@ultra", Workspace: "/repo",
		AllowedModes: []string{}, Revision: "rev-offline",
	}
	offlineOffer := permconfirm.BuildExecutionOfferWithTarget(offlinePreview, permconfirm.ReasonMachineUnreachable, "box", "s1", linked, "scope1", "target-work")
	if offlineOffer.Reason != permconfirm.ReasonMachineUnreachable || len(offlineOffer.AllowedModes) != 0 {
		t.Fatalf("offline offer = %+v, want reason %q", offlineOffer, permconfirm.ReasonMachineUnreachable)
	}

	// Per-option refresh preserves distinct targets and flags workspace/machine drift with actionable reasons.
	opts := []assistantwire.TodoDecisionOption{
		{
			Label: "Fix on work", GrantsExecute: true,
			ExecutionPermission: &assistantwire.TodoExecutionPermission{
				Machine: "work", Workspace: "/repo/a", Mode: proto.ModeBypass, Source: "launcher",
				AllowedModes: []string{proto.ModeBypass}, Revision: "r1",
			},
		},
		{
			Label: "Fix on box", GrantsExecute: true,
			ExecutionPermission: &assistantwire.TodoExecutionPermission{
				Machine: "box", Workspace: "/repo/b", Mode: proto.ModeDefault, Source: "agent",
				AllowedModes: []string{proto.ModeDefault}, Revision: "r2",
			},
		},
	}
	refreshed := permconfirm.RefreshAskOptionOffersForEach(opts, func(i int, _ assistantwire.TodoDecisionOption) *assistantwire.TodoExecutionPermission {
		if i == 0 {
			return &assistantwire.TodoExecutionPermission{
				Machine: "work", Workspace: "/repo/a", Launcher: "agy@ultra", Agent: "agy", Host: "companion",
				Mode: proto.ModeBypass, Source: "launcher", AllowedModes: []string{proto.ModeBypass}, Revision: "r1-live",
			}
		}
		return &assistantwire.TodoExecutionPermission{
			Machine: "other-box", Workspace: "/repo/b", Launcher: "claude", Agent: "claude",
			Mode: proto.ModeDefault, Source: "agent", AllowedModes: []string{proto.ModeDefault}, Revision: "r2-drift",
		}
	})
	if refreshed[0].ExecutionPermission.Reason != "" || refreshed[0].ExecutionPermission.Revision != "r1-live" || refreshed[0].ExecutionPermission.Launcher != "agy@ultra" {
		t.Fatalf("option 0 refresh = %+v", refreshed[0].ExecutionPermission)
	}
	if refreshed[1].ExecutionPermission.Reason != permconfirm.ReasonTargetChanged || len(refreshed[1].ExecutionPermission.AllowedModes) != 0 || refreshed[1].ExecutionPermission.Revision != "" {
		t.Fatalf("drifted option 1 refresh = %+v, want reason %q", refreshed[1].ExecutionPermission, permconfirm.ReasonTargetChanged)
	}

	nilRefreshed := permconfirm.RefreshAskOptionOffersForEach(opts[:1], func(int, assistantwire.TodoDecisionOption) *assistantwire.TodoExecutionPermission {
		return nil
	})
	if nilRefreshed[0].ExecutionPermission.Reason != permconfirm.ReasonPredecessorChanged {
		t.Fatalf("nil refresh = %+v, want reason %q", nilRefreshed[0].ExecutionPermission, permconfirm.ReasonPredecessorChanged)
	}
}

func TestOfferSelectableAndValidateDecisionExecutionOffers(t *testing.T) {
	if !permconfirm.OfferSelectable(nil) {
		t.Fatal("nil offer should be selectable")
	}
	if !permconfirm.OfferSelectable(&assistantwire.TodoExecutionPermission{
		Mode: proto.ModeBypass, AllowedModes: []string{proto.ModeBypass},
	}) {
		t.Fatal("verified bypass offer should be selectable")
	}
	if !permconfirm.OfferSelectable(&assistantwire.TodoExecutionPermission{
		Mode: "auto", Reason: "unsupported", AllowedModes: []string{proto.ModeDefault},
	}) {
		t.Fatal("narrowed default fallback for unsupported mode should be selectable")
	}
	for _, blocked := range []*assistantwire.TodoExecutionPermission{
		{Mode: proto.ModeDefault, Source: "native", Reason: permconfirm.ReasonNativeUnpinned, AllowedModes: []string{}},
		{Mode: proto.ModeBypass, Source: "device", Reason: permconfirm.ReasonMachineUnreachable, AllowedModes: []string{}},
		{Mode: proto.ModePlan, Reason: "readonly", AllowedModes: []string{}},
		{Mode: proto.ModeBypass, Reason: "unverified", AllowedModes: []string{proto.ModeBypass}},
		{Mode: proto.ModeBypass, Reason: "", AllowedModes: []string{proto.ModeDefault}},
	} {
		if permconfirm.OfferSelectable(blocked) {
			t.Fatalf("expected offer to be unselectable: %+v", blocked)
		}
	}

	opts := []assistantwire.TodoDecisionOption{
		{Label: "Run codex", GrantsExecute: true},
		{Label: "Keep read-only", GrantsExecute: false},
		{Label: "Run on offline", GrantsExecute: true},
	}
	err := permconfirm.ValidateDecisionExecutionOffers(opts, func(i int) *assistantwire.TodoExecutionPermission {
		switch i {
		case 0:
			return &assistantwire.TodoExecutionPermission{
				Machine: "devbox", Launcher: "codex", RoleHandle: "codex", Mode: proto.ModeDefault,
				Source: "native", Reason: permconfirm.ReasonNativeUnpinned, AllowedModes: []string{},
			}
		case 2:
			return &assistantwire.TodoExecutionPermission{
				Machine: "offline-box", Launcher: "agy@ultra", Mode: proto.ModeBypass,
				Source: "device", Reason: permconfirm.ReasonMachineUnreachable, AllowedModes: []string{},
			}
		default:
			t.Fatalf("resolver should not be called for non-grant option %d", i)
			return nil
		}
	})
	if err == nil {
		t.Fatal("expected refusal for blocked grants_execute options")
	}
	for _, want := range []string{
		`options[0] ("Run codex")`, permconfirm.ReasonNativeUnpinned, "execution_target", "permission_mode",
		`options[2] ("Run on offline")`, permconfirm.ReasonMachineUnreachable, "execution_target.machine",
		"before saving or sending",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error missing %q: %v", want, err)
		}
	}

	// Non-blocked grants_execute options pass cleanly.
	okErr := permconfirm.ValidateDecisionExecutionOffers(opts[:2], func(i int) *assistantwire.TodoExecutionPermission {
		return &assistantwire.TodoExecutionPermission{
			Machine: "devbox", Launcher: "codex", Mode: proto.ModeBypass,
			AllowedModes: []string{proto.ModeBypass},
		}
	})
	if okErr != nil {
		t.Fatalf("unexpected error for selectable offer: %v", okErr)
	}
}

func TestDiagnoseContinuationDecisionDistinctReasons(t *testing.T) {
	linked := time.Unix(100, 0).UTC()
	approvedScope := linked.Add(-10 * time.Second)
	asked := linked.Add(10 * time.Second)
	decided := asked.Add(5 * time.Second)
	scopeAt := decided.Add(5 * time.Second)

	base := db.TodoDecisionRow{
		ID: "dec1", TodoID: "t1", GrantsExecute: true, Source: db.DecisionCard,
		SourceMachine: "box", SourceSession: "s1", SourceMessage: "ask:decision:" + asked.Format(time.RFC3339Nano),
		CreatedAt: decided, ExecutionMachine: "work", ExecutionMode: proto.ModeBypass,
		ExecutionScopeRevision: approvedScope.Format(time.RFC3339Nano),
	}
	if got, reason := permconfirm.DiagnoseContinuationDecision([]db.TodoDecisionRow{base}, "t1", "dec1", "box", "s1", "ask:decision:", linked, scopeAt, approvedScope); reason != "" || got.ID != "dec1" {
		t.Fatalf("valid decision diagnosed as %q (%+v)", reason, got)
	}
	// Intermediate scope change after approval (both persisted scope revision and legacy fallback) must fail closed.
	if _, reason := permconfirm.DiagnoseContinuationDecision([]db.TodoDecisionRow{base}, "t1", "dec1", "box", "s1", "ask:decision:", linked, scopeAt, decided.Add(time.Second)); reason != permconfirm.ScopeReasonScopeChanged {
		t.Fatalf("intermediate scope change reason = %q, want %q", reason, permconfirm.ScopeReasonScopeChanged)
	}
	legacyNoScopeRev := base
	legacyNoScopeRev.ExecutionScopeRevision = ""
	if _, reason := permconfirm.DiagnoseContinuationDecision([]db.TodoDecisionRow{legacyNoScopeRev}, "t1", "dec1", "box", "s1", "ask:decision:", linked, scopeAt, decided.Add(time.Second)); reason != permconfirm.ScopeReasonScopeChanged {
		t.Fatalf("legacy post-approval scope change reason = %q, want %q", reason, permconfirm.ScopeReasonScopeChanged)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*db.TodoDecisionRow)
		id     string
		want   string
	}{
		{"not found", nil, "dec_missing", permconfirm.ScopeReasonDecisionNotFound},
		{"no grant", func(r *db.TodoDecisionRow) { r.GrantsExecute = false }, "dec1", permconfirm.ScopeReasonDecisionNoGrant},
		{"not card", func(r *db.TodoDecisionRow) { r.Source = db.DecisionManual }, "dec1", permconfirm.ScopeReasonDecisionNotCard},
		{"predecessor mismatch", func(r *db.TodoDecisionRow) { r.SourceSession = "other" }, "dec1", permconfirm.ScopeReasonPredecessorMismatch},
		{"stale created", func(r *db.TodoDecisionRow) { r.CreatedAt = linked.Add(-time.Second) }, "dec1", permconfirm.ScopeReasonDecisionStale},
		{"missing round", func(r *db.TodoDecisionRow) { r.SourceMessage = "ix_plain" }, "dec1", permconfirm.ScopeReasonDecisionMissingRound},
		{"scope revision mismatch", func(r *db.TodoDecisionRow) {
			r.ExecutionScopeRevision = approvedScope.Add(time.Second).Format(time.RFC3339Nano)
		}, "dec1", permconfirm.ScopeReasonScopeChanged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := base
			if tc.mutate != nil {
				tc.mutate(&row)
			}
			_, reason := permconfirm.DiagnoseContinuationDecision([]db.TodoDecisionRow{row}, "t1", tc.id, "box", "s1", "ask:decision:", linked, scopeAt, approvedScope)
			if reason != tc.want {
				t.Fatalf("reason = %q, want %q", reason, tc.want)
			}
		})
	}
}

func TestExecutionOfferModelPreferenceDoesNotAlterRevision(t *testing.T) {
	linked := time.Unix(300, 0).UTC()
	p1 := assistantwire.TaskPermissionPreview{
		Effective: proto.ModeBypass, Requested: proto.ModeBypass, Source: "launcher",
		Machine: "work", Launcher: "agy@ultra", Agent: "agy", Host: "companion",
		Workspace: "/repo/worktree", Model: "gemini-3-pro", AllowedModes: []string{proto.ModeBypass},
	}
	p2 := p1
	p2.Model = "claude-opus-4-6"
	o1 := permconfirm.BuildExecutionOfferWithTarget(p1, "", "box", "s1", linked, "scope1", "target")
	o2 := permconfirm.BuildExecutionOfferWithTarget(p2, "", "box", "s1", linked, "scope1", "target")
	if o1.Revision == "" || o1.Revision != o2.Revision {
		t.Fatalf("non-binding model preference changed offer revision: %q vs %q", o1.Revision, o2.Revision)
	}
	p3 := p1
	p3.Workspace = "/repo/other"
	o3 := permconfirm.BuildExecutionOfferWithTarget(p3, "", "box", "s1", linked, "scope1", "target")
	if o3.Revision == o1.Revision {
		t.Fatalf("bound workspace change did not alter offer revision: %q", o3.Revision)
	}
}

func TestRollbackLegacyProjectionBlockedOnBothGrantAndFallbackPaths(t *testing.T) {
	linked := time.Unix(100, 0).UTC()
	asked := linked.Add(10 * time.Second)
	decided := asked.Add(5 * time.Second)
	scopeAt := decided.Add(5 * time.Second)
	// Simulates a cross-machine grant row as projected by fork/main after rollback:
	// legacy grants_execute=false, execution_mode="bypassPermissions", source_machine="machineA".
	rolledBackRow := db.TodoDecisionRow{
		ID:                 "dec_cross",
		TodoID:             "t1",
		Source:             db.DecisionCard,
		SourceMachine:      "machineA",
		SourceSession:      "s1",
		SourceMessage:      "ask:decision:" + asked.Format(time.RFC3339Nano),
		CreatedAt:          decided,
		GrantsExecute:      false,
		ExecutionMode:      proto.ModeBypass,
		ExecutionLauncher:  "codex",
		ExecutionWorkspace: "/code/app",
	}
	if _, ok := permconfirm.FindContinuationDecision([]db.TodoDecisionRow{rolledBackRow}, "t1", "dec_cross", "machineA", "s1", "ask:decision:", linked, scopeAt); ok {
		t.Fatal("rolled-back cross-machine row unlocked FindContinuationDecision on source machine")
	}
	if _, ok := taskapp.OwnerReadonlyApproval([]db.TodoDecisionRow{rolledBackRow}, linked); ok {
		t.Fatal("rolled-back cross-machine row unlocked OwnerReadonlyApproval on source machine")
	}
}

func TestCrossMachineGrantTargetBinding(t *testing.T) {
	grant := db.TodoDecisionRow{
		ID:                 "dec_rw",
		SourceMachine:      "audit-box",
		ExecutionMachine:   "work-box",
		ExecutionMode:      proto.ModeBypass,
		ExecutionWorkspace: "/repo/worktree",
		ExecutionLauncher:  "agy@ultra",
		ExecutionHost:      "companion",
		ExecutionAgent:     "agy",
	}
	if got := permconfirm.GrantTargetMachine(grant); got != "work-box" {
		t.Fatalf("GrantTargetMachine = %q, want work-box", got)
	}
	legacy := grant
	legacy.ExecutionMachine = ""
	if got := permconfirm.GrantTargetMachine(legacy); got != "audit-box" {
		t.Fatalf("legacy GrantTargetMachine = %q, want audit-box", got)
	}
	if !permconfirm.ContinuationPermissionAllowed("plan", proto.ModeBypass, true, false, false, "audit-box", "work-box", true, grant) {
		t.Fatal("approved cross-machine target grant refused")
	}
	if permconfirm.ContinuationPermissionAllowed("plan", proto.ModeBypass, true, false, false, "audit-box", "audit-box", true, grant) {
		t.Fatal("old audit machine accepted despite work-box grant")
	}
	if permconfirm.ContinuationPermissionAllowed("plan", proto.ModeDefault, true, false, false, "audit-box", "work-box", true, grant) {
		t.Fatal("mismatched mode accepted on cross-machine grant")
	}
	launch := assistantwire.ResolvedLaunchWire{Runtime: "agy", LegacyLauncher: "agy@ultra", Host: "companion", LegacyMode: proto.ModeBypass}
	fit := models.StartAgent{Agent: "agy", Snapshot: "agy", Source: proto.AgyProfileSource}
	if err := permconfirm.ValidateExecutionStart(false, proto.ModeBypass, "work-box", "herdr", "work-box", "dec_rw", launch, fit, grant, true); err != nil {
		t.Fatalf("matching agy@ultra cross-machine execution start refused: %v", err)
	}
	if err := permconfirm.ValidateExecutionStart(false, proto.ModeBypass, "audit-box", "herdr", "audit-box", "dec_rw", launch, fit, grant, true); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("wrong machine accepted on execution start: %v", err)
	}
}
