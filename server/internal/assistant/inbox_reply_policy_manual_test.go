//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// replyPolicyManualTestConfig is the test policy with ordinary_coordination kept for the owner's manual draft.
func replyPolicyManualTestConfig() *assistantwire.InboxReplyPolicyConfig {
	cfg := replyPolicyTestConfig()
	cfg.ManualCategories = []string{"ordinary_coordination"}
	return cfg
}

// replyPolicyManualTestClassify gives it a current snapshot under cfg. replyPolicyTestClassify derives the revision
// from the test policy without manual categories, which this policy's revision differs from.
func replyPolicyManualTestClassify(it *InboxItem, cfg *assistantwire.InboxReplyPolicyConfig, category, route string) {
	it.ReplyPolicy = &InboxReplyPolicySnapshot{
		Category: category, Route: route,
		ContentVersion: replyPolicyContentVersion(it), PolicyRevision: compileReplyPolicy(cfg).revision,
	}
}

func TestInboxReplyPolicyManualCategoriesCompile(t *testing.T) {
	base := compileReplyPolicy(replyPolicyTestConfig())
	cfg := replyPolicyTestConfig()
	cfg.ManualCategories = []string{" Ordinary_Coordination ", "ordinary_coordination", ""}
	got := compileReplyPolicy(cfg)
	if len(got.manual) != 1 || !got.manual["ordinary_coordination"] {
		t.Fatalf("manual categories = %v, want only the normalized ordinary_coordination", got.manual)
	}
	if got.revision == base.revision {
		t.Fatalf("revision %q did not change with manual categories: an older snapshot would stay current", got.revision)
	}
	if !got.manualOnly(&InboxReplyPolicySnapshot{Category: "ordinary_coordination"}) ||
		got.manualOnly(&InboxReplyPolicySnapshot{Category: "logistical_followup"}) || got.manualOnly(nil) {
		t.Fatal("manualOnly did not follow the configured category")
	}

	cfg.ManualCategories = []string{"  "}
	if blank := compileReplyPolicy(cfg); blank.revision != base.revision || len(blank.manual) != 0 {
		t.Fatalf("blank manual categories changed the policy: revision %q want %q, manual %v", blank.revision, base.revision, blank.manual)
	}

	legacy := legacyReplyPolicyTestConfig()
	legacy.ManualCategories = []string{"ordinary_coordination"}
	if compileReplyPolicy(legacy).manualOnly(&InboxReplyPolicySnapshot{Category: "ordinary_coordination"}) {
		t.Fatal("the legacy schema took manual categories; they belong to the compiled schema only")
	}
}

func TestInboxReplyPolicyManualCategoryStaysOutOfAutomaticQueue(t *testing.T) {
	cfg := replyPolicyManualTestConfig()
	policy := compileReplyPolicy(cfg)

	manual := replyPolicyTestItem("lark:manual-category:queue", "100", "Synthetic question the owner drafts by hand")
	replyPolicyManualTestClassify(manual, cfg, "ordinary_coordination", "owner_draft")
	if replyPolicyAllowsQueueLocked(manual, policy) {
		t.Fatal("a manual category was allowed into the automatic queue")
	}
	// Gates 2 and 3 decide on the route alone, so the owner's on-demand draft and a handed conversation still pass.
	if err := policy.allowsOwnerDraft(manual.ReplyPolicy, replyPolicyContentVersion(manual)); err != nil {
		t.Fatalf("a manual category lost its owner_draft route: %v", err)
	}
	if err := replyPolicySuggestionGate(manual, SuggestReply, cfg); err != nil {
		t.Fatalf("the suggestion gate refused a manual category: %v", err)
	}

	other := replyPolicyTestItem("lark:manual-category:other", "100", "Synthetic follow-up outside the manual list")
	replyPolicyManualTestClassify(other, cfg, "logistical_followup", "owner_draft")
	if !replyPolicyAllowsQueueLocked(other, policy) {
		t.Fatal("an owner_draft category outside the manual list was kept out of the automatic queue")
	}

	// Listing a category never widens it: one that routes to owner_only stays blocked at every gate.
	restrictedCfg := replyPolicyTestConfig()
	restrictedCfg.ManualCategories = []string{"approval_permission"}
	restrictedPolicy := compileReplyPolicy(restrictedCfg)
	restricted := replyPolicyTestItem("lark:manual-category:restricted", "100", "Synthetic approval request")
	replyPolicyManualTestClassify(restricted, restrictedCfg, "approval_permission", "owner_only")
	if replyPolicyAllowsQueueLocked(restricted, restrictedPolicy) ||
		restrictedPolicy.allowsOwnerDraft(restricted.ReplyPolicy, replyPolicyContentVersion(restricted)) == nil {
		t.Fatal("listing an owner_only category as manual opened it")
	}

	// An item the policy does not cover keeps the behavior it had without a policy.
	mailOnly := replyPolicyManualTestConfig()
	mailOnly.Sources = []string{"mail"}
	if !replyPolicyAllowsQueueLocked(manual, compileReplyPolicy(mailOnly)) {
		t.Fatal("an out-of-scope item was held back by manual categories")
	}
}

func TestInboxReplyPolicyManualCategoryRefusesTwinSuggestionButAcceptsHandback(t *testing.T) {
	h, _, it := handledHub(t)
	cfg := replyPolicyManualTestConfig()
	h.setConfig(func(c *assistantwire.InboxConfig) { c.ReplyPolicy = cfg })
	replyPolicyManualTestClassify(it, cfg, "ordinary_coordination", "owner_draft")

	// The item's own processing conversation was started before the category became manual-only.
	_, err := suggestOrdinaryReplyForFixture(t, h, `{"kind":"reply","text":"Synthetic reply the twin wrote by itself"}`)
	var refusal errSuggestion
	if !replyPolicyDenied(err) || !errors.As(err, &refusal) || !strings.Contains(refusal.msg, "manual draft") {
		t.Fatalf("twin suggestion error = %v, want the manual-category refusal", err)
	}
	if g := currentSuggestion(it); g != nil {
		t.Fatalf("the refused twin suggestion was published: %+v", g)
	}

	// A conversation the owner handed the item to still writes back.
	setSettings(t, h.Service, func(v *Settings) { v.Main = "m1" })
	h.in.setModel(fakeModel(t, `{"category":"ordinary_coordination"}`))
	handOff(t, h, it)
	const text = "Synthetic reply written back by the handed conversation"
	if _, err := mainSuggest(h, "m1", fmt.Sprintf(`{"item":%q,"kind":"reply","text":%q}`, it.ID, text)); err != nil {
		t.Fatalf("handed conversation's write-back error = %v, want accepted", err)
	}
	if g := currentSuggestion(it); g == nil || g.Text != text {
		t.Fatalf("handed conversation's suggestion was not published: %+v", g)
	}
}

func TestInboxReplyPolicyManualCategoryKeepsOnDemandDraft(t *testing.T) {
	h, _, it := handledHub(t)
	cfg := replyPolicyManualTestConfig()
	h.setConfig(func(c *assistantwire.InboxConfig) { c.ReplyPolicy = cfg })
	h.Service.inbox.mu.Lock()
	it.Agent = nil
	it.Handling = nil
	it.Context = "Synthetic request: arrange the Thursday project sync"
	it.ReplyPolicy = nil
	h.Service.inbox.mu.Unlock()
	const wantDraft = "Synthetic on-demand reply for a manual category"
	calls := replyPolicyDraftSequenceModel(t, h, nil, `{"category":"ordinary_coordination"}`, wantDraft, `{"category":"ordinary_coordination"}`)

	text, err := h.Service.draftReply(t.Context(), it.ID, "")
	if err != nil || text != wantDraft {
		t.Fatalf("on-demand draft = (%q, %v), want the generated draft", text, err)
	}
	if got := len(calls()); got != 3 {
		t.Errorf("on-demand draft made %d model calls, want classification, generation, and generated-text classification", got)
	}
	h.Service.inbox.mu.Lock()
	defer h.Service.inbox.mu.Unlock()
	if g := currentSuggestion(it); g == nil || g.Text != wantDraft {
		t.Fatalf("on-demand draft was not published as the item's suggestion: %+v", g)
	}
	if replyPolicyAllowsQueueLocked(it, compileReplyPolicy(cfg)) {
		t.Fatal("the on-demand draft's classification let the item into the automatic queue")
	}
}
