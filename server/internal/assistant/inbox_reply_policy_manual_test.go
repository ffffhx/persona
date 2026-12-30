//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/prompts"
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
	policy := compileReplyPolicy(cfg)
	it.ReplyPolicy = &InboxReplyPolicySnapshot{
		Category: category, Route: route,
		ContentVersion: replyPolicyContentVersion(it), PolicyRevision: policy.revision,
	}
	policy.markIncoming(it.ReplyPolicy) // as the queue gate's classification of the incoming message stores it
}

// replyPolicyManualTestInstruction stamps when the item's newest message arrived, and returns an owner instruction
// given that long after it (before it, when negative).
func replyPolicyManualTestInstruction(it *InboxItem, after time.Duration) *InboxChainEntry {
	it.ArrivedOf, it.ArrivedAt = it.Last, time.Now().UTC().Add(-time.Hour)
	return &InboxChainEntry{ID: "c1", Kind: ChainInstructed, At: it.ArrivedAt.Add(after), Detail: "Synthetic instruction: make it shorter"}
}

// The feature-status fixtures: a question the classifier files as feature_status_question, and two markers a
// proposed reply can carry so that the second classification (the incoming message together with the reply) lands in
// a chosen category whatever the incoming message was.
const (
	manualTestQuestion      = "这个功能现在是什么样？是不是都按开处理"
	manualTestOrdinary      = "Thursday works for the sync, see you then"
	manualTestOrdinaryDraft = "[reply-reads-as-ordinary]"
	manualTestStatusDraft   = "[reply-reads-as-feature-status]"
)

// replyPolicyFeatureStatusConfig is the policy as it would be switched on for the Feishu plugin: two draftable
// categories, the feature-status one kept for the owner's manual draft, limited to source.
func replyPolicyFeatureStatusConfig(source string) *assistantwire.InboxReplyPolicyConfig {
	return &assistantwire.InboxReplyPolicyConfig{
		Enabled: true, Revision: "feature-status-manual", Sources: []string{source},
		Categories:       map[string]string{"feature_status_question": "owner_draft", "other_reply": "owner_draft"},
		ManualCategories: []string{"feature_status_question"},
		Rules:            "A colleague asking how a feature currently behaves is feature_status_question. Everything else is other_reply.",
	}
}

// replyPolicyFeatureStatusClassifier answers like the configured classifier would, and returns the categories it gave
// in order: a reply marker decides first, then the incoming question.
func replyPolicyFeatureStatusClassifier(t *testing.T) (*ai.Client, func() []string) {
	t.Helper()
	return replyPolicyFeatureStatusClassifierWith(t, nil)
}

// replyPolicyFeatureStatusClassifierWith also calls during with each request's number (from 1) and input before it
// answers. The caller is then inside the window in which the write-back path holds no lock, so during may change the
// item the way the owner or the queue gate could meanwhile.
func replyPolicyFeatureStatusClassifierWith(t *testing.T, during func(call int, user string)) (*ai.Client, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var given []string
	model, _ := replyPolicyClassifierModel(t, func(_ int, _, user string, _ *http.Request) (int, string) {
		if during != nil {
			mu.Lock()
			n := len(given) + 1
			mu.Unlock()
			during(n, user)
		}
		category := "other_reply"
		switch {
		case strings.Contains(user, manualTestOrdinaryDraft):
		case strings.Contains(user, manualTestStatusDraft), strings.Contains(user, manualTestQuestion):
			category = "feature_status_question"
		}
		mu.Lock()
		given = append(given, category)
		mu.Unlock()
		return http.StatusOK, `{"category":"` + category + `","reason":"synthetic"}`
	})
	return model, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), given...)
	}
}

// replyPolicyLarkxItem is a sorted "Needs you" item as the Feishu plugin (connector id larkx, kinds dm, mention and
// group) hands it over: no Lark block, the sender's and the chat's ids in its tags.
func replyPolicyLarkxItem(id, kind, text string) *InboxItem {
	return alertChatItem(id, "larkx", kind, func(it *InboxItem) {
		it.Preview, it.Summary, it.Context = text, "Example request", "Example Sender: "+text
		it.StartedAt = it.UpdatedAt.Add(-time.Minute)
		it.Connector.CanReply = true
	})
}

// replyPolicyManualRefusal reports whether err is the refusal the item's own processing conversation gets for a
// manual-only category.
func replyPolicyManualRefusal(err error) bool {
	var refusal errSuggestion
	return errors.As(err, &refusal) && strings.Contains(refusal.msg, "manual draft")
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

func TestInboxReplyPolicyKeepManualAcrossClassificationsOfTheSameContent(t *testing.T) {
	cfg := replyPolicyFeatureStatusConfig("lark")
	policy := compileReplyPolicy(cfg)
	it := replyPolicyTestItem("lark:keep-manual:1", "1", manualTestQuestion)
	replyPolicyManualTestClassify(it, cfg, "feature_status_question", "owner_draft")
	if !it.ReplyPolicy.ManualOnly {
		t.Fatal("the incoming classification was not marked manual-only")
	}
	next := func(contentVersion string) *InboxReplyPolicySnapshot {
		return &InboxReplyPolicySnapshot{Category: "other_reply", Route: "owner_draft", ContentVersion: contentVersion, PolicyRevision: policy.revision}
	}

	same := next(it.ReplyPolicy.ContentVersion)
	policy.keepManual(same, it.ReplyPolicy)
	it.ReplyPolicy = same
	if !same.ManualOnly || replyPolicyAllowsQueueLocked(it, policy) {
		t.Fatalf("a draft's other category reopened automatic handling for the same content: %+v", same)
	}
	if err := policy.allowsOwnerDraft(same, same.ContentVersion); err != nil {
		t.Fatalf("the kept mark changed the route decision: %v", err)
	}

	newer := next("another-content-version")
	policy.keepManual(newer, same)
	if newer.ManualOnly {
		t.Fatal("the mark outlived the content it was made for")
	}
	failed := &InboxReplyPolicySnapshot{Category: "feature_status_question", ContentVersion: same.ContentVersion, PolicyRevision: policy.revision, Error: "synthetic classifier failure"}
	afterFailure := next(same.ContentVersion)
	policy.keepManual(afterFailure, failed)
	if afterFailure.ManualOnly {
		t.Fatal("a failed classification passed on a manual-only mark")
	}
	plain := compileReplyPolicy(replyPolicyTestConfig())
	unlisted := &InboxReplyPolicySnapshot{Category: "ordinary_coordination", Route: "owner_draft"}
	plain.keepManual(unlisted, &InboxReplyPolicySnapshot{ManualOnly: true})
	if unlisted.ManualOnly {
		t.Fatal("a policy without manual categories marked a snapshot")
	}
}

// The counter-example: the incoming message's classification, as it stands, is manual-only; the item already has a
// processing conversation and the owner gave no instruction; the second classification, made with the proposed
// reply, returns another draftable category. And its mirror: an ordinary incoming message, a reply filed manual-only.
func TestInboxReplyPolicyManualRefusesTwinWhenTheTwoClassificationsDiffer(t *testing.T) {
	for _, tc := range []struct {
		name, incomingText, incomingCategory, reply string
	}{
		{"incoming manual, reply ordinary", manualTestQuestion, "feature_status_question", manualTestOrdinaryDraft + " yes, all of them are on"},
		{"incoming ordinary, reply manual", manualTestOrdinary, "other_reply", manualTestStatusDraft + " the feature is on for everyone"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := replyPolicyFeatureStatusConfig("lark")
			model, given := replyPolicyFeatureStatusClassifier(t)
			h, _ := newReplyPolicyHub(t, *cfg, model)
			it := replyPolicyTestItem("lark:manual-differs:1", "1", tc.incomingText)
			seedHandledReplyPolicyItem(t, h, it)
			h.Service.inbox.mu.Lock()
			replyPolicyManualTestClassify(it, cfg, tc.incomingCategory, "owner_draft")
			h.Service.inbox.mu.Unlock()

			_, err := suggestReplyWithTurn(t, h, "turn-1", tc.reply)
			if !replyPolicyManualRefusal(err) {
				t.Fatalf("the processing conversation's suggestion error = %v, want the manual-category refusal", err)
			}
			got := given()
			if len(got) != 1 || got[0] == tc.incomingCategory {
				t.Fatalf("classifier answers %v: the second classification did not differ from the incoming %q", got, tc.incomingCategory)
			}
			h.Service.inbox.mu.Lock()
			defer h.Service.inbox.mu.Unlock()
			if it.Suggestion != nil {
				t.Fatalf("the refused suggestion was published: %+v", it.Suggestion)
			}
			if it.ReplyPolicy == nil || it.ReplyPolicy.Category != tc.incomingCategory {
				t.Fatalf("the refusal replaced the incoming classification: %+v", it.ReplyPolicy)
			}
		})
	}
}

// replyPolicyManualTestIncomingState puts the item's own classification of its incoming message into one of the
// states a processing conversation can find it in when a message arrived or the policy changed while it worked.
func replyPolicyManualTestIncomingState(it *InboxItem, cfg *assistantwire.InboxReplyPolicyConfig, state string) {
	revision, cv := compileReplyPolicy(cfg).revision, replyPolicyContentVersion(it)
	ordinary := func(contentVersion, policyRevision string) *InboxReplyPolicySnapshot {
		return &InboxReplyPolicySnapshot{Category: "other_reply", Route: "owner_draft", IncomingCategory: "other_reply",
			ContentVersion: contentVersion, PolicyRevision: policyRevision}
	}
	switch state {
	case "missing":
		it.ReplyPolicy = nil
	case "failed":
		it.ReplyPolicy = &InboxReplyPolicySnapshot{ContentVersion: cv, PolicyRevision: revision, Error: "synthetic classifier failure"}
	case "of the content before the newest message":
		it.ReplyPolicy = ordinary("the-content-before-the-newest-message", revision)
	case "of an earlier policy revision":
		it.ReplyPolicy = ordinary(cv, "an-earlier-revision")
	case "current":
		it.ReplyPolicy = ordinary(cv, revision)
	}
}

var replyPolicyManualTestStaleStates = []string{"missing", "failed", "of the content before the newest message", "of an earlier policy revision"}

// The item still has its processing conversation, and its classification of the incoming message is missing, failed,
// of earlier content or of an earlier revision. The conversation hands in a reply that reads as an ordinary one. The
// reply's classification is not what decides: the incoming message is classified on its own first.
func TestInboxReplyPolicyManualTwinWriteBackClassifiesTheIncomingMessageFirst(t *testing.T) {
	const reply = manualTestOrdinaryDraft + " yes, all of them are on"
	for _, state := range replyPolicyManualTestStaleStates {
		t.Run("a feature-status question, classification "+state, func(t *testing.T) {
			cfg := replyPolicyFeatureStatusConfig("lark")
			model, given := replyPolicyFeatureStatusClassifier(t)
			h, _ := newReplyPolicyHub(t, *cfg, model)
			it := replyPolicyTestItem("lark:manual-stale:1", "1", manualTestQuestion)
			seedHandledReplyPolicyItem(t, h, it)
			h.Service.inbox.mu.Lock()
			replyPolicyManualTestIncomingState(it, cfg, state)
			h.Service.inbox.mu.Unlock()

			_, err := suggestReplyWithTurn(t, h, "turn-1", reply)
			if !replyPolicyManualRefusal(err) {
				t.Fatalf("the processing conversation's suggestion error = %v, want the manual-category refusal", err)
			}
			if got := given(); len(got) != 2 || got[0] != "other_reply" || got[1] != "feature_status_question" {
				t.Fatalf("classifier answers %v, want the reply filed other_reply and then the incoming message alone filed feature_status_question", got)
			}
			h.Service.inbox.mu.Lock()
			defer h.Service.inbox.mu.Unlock()
			if it.Suggestion != nil {
				t.Fatalf("a draft was published on the reply's classification alone: %+v", it.Suggestion)
			}
			snap := it.ReplyPolicy
			if snap == nil || snap.Error != "" || snap.ContentVersion != replyPolicyContentVersion(it) || snap.IncomingCategory != "feature_status_question" || !snap.ManualOnly {
				t.Fatalf("the incoming classification was not kept on the item: %+v", snap)
			}
			if replyPolicyAllowsQueueLocked(it, compileReplyPolicy(cfg)) {
				t.Fatal("the item is still open to automatic handling")
			}
		})
	}

	// An ordinary incoming message keeps its automatic reply: classified on its own once, then not again.
	for _, state := range append([]string{"current"}, replyPolicyManualTestStaleStates...) {
		t.Run("an ordinary message, classification "+state, func(t *testing.T) {
			cfg := replyPolicyFeatureStatusConfig("lark")
			model, given := replyPolicyFeatureStatusClassifier(t)
			h, _ := newReplyPolicyHub(t, *cfg, model)
			it := replyPolicyTestItem("lark:manual-stale-ordinary:1", "1", manualTestOrdinary)
			seedHandledReplyPolicyItem(t, h, it)
			h.Service.inbox.mu.Lock()
			replyPolicyManualTestIncomingState(it, cfg, state)
			h.Service.inbox.mu.Unlock()

			if _, err := suggestReplyWithTurn(t, h, "turn-1", reply); err != nil {
				t.Fatalf("the automatic reply to an ordinary message error = %v, want accepted", err)
			}
			wantCalls := 2 // the reply, then the incoming message alone
			if state == "current" {
				wantCalls = 1 // the incoming message already has its own classification
			}
			if got := given(); len(got) != wantCalls {
				t.Fatalf("classifier answers %v, want %d", got, wantCalls)
			}
			h.Service.inbox.mu.Lock()
			defer h.Service.inbox.mu.Unlock()
			if it.Suggestion == nil || it.Suggestion.Text != reply {
				t.Fatalf("the automatic reply was not published: %+v", it.Suggestion)
			}
			if snap := it.ReplyPolicy; snap == nil || snap.IncomingCategory != "other_reply" || snap.ManualOnly {
				t.Fatalf("the published draft's snapshot lost the incoming classification: %+v", snap)
			}
		})
	}

	t.Run("the incoming classification fails", func(t *testing.T) {
		cfg := replyPolicyFeatureStatusConfig("lark")
		model, _ := replyPolicyClassifierModel(t, func(_ int, _, user string, _ *http.Request) (int, string) {
			if strings.Contains(user, manualTestOrdinaryDraft) {
				return http.StatusOK, `{"category":"other_reply","reason":"synthetic"}`
			}
			return http.StatusInternalServerError, `{"error":"synthetic failure classifying the incoming message alone"}`
		})
		h, _ := newReplyPolicyHub(t, *cfg, model)
		it := replyPolicyTestItem("lark:manual-stale-failure:1", "1", manualTestQuestion)
		seedHandledReplyPolicyItem(t, h, it)

		_, err := suggestReplyWithTurn(t, h, "turn-1", reply)
		if !replyPolicyDenied(err) || replyPolicyManualRefusal(err) {
			t.Fatalf("suggestion error = %v, want the policy's fail-closed refusal", err)
		}
		h.Service.inbox.mu.Lock()
		defer h.Service.inbox.mu.Unlock()
		if it.Suggestion != nil || it.ReplyPolicy != nil {
			t.Fatalf("a failed incoming classification published or stored something: suggestion=%+v snapshot=%+v", it.Suggestion, it.ReplyPolicy)
		}
	})
}

// An instruction the owner gave for an earlier message is still on the item when a new message arrives (it is cleared
// by confirming or rejecting a draft, not by new messages). It does not ask for a reply to the new message.
func TestInboxReplyPolicyManualOldInstructionDoesNotCoverANewerMessage(t *testing.T) {
	cfg := replyPolicyFeatureStatusConfig("lark")
	model, _ := replyPolicyFeatureStatusClassifier(t)
	h, _ := newReplyPolicyHub(t, *cfg, model)
	it := replyPolicyTestItem("lark:manual-old-instruction:1", "1", manualTestQuestion)
	seedHandledReplyPolicyItem(t, h, it)
	h.Service.inbox.mu.Lock()
	replyPolicyManualTestClassify(it, cfg, "feature_status_question", "owner_draft")
	it.ReplyInstruction = replyPolicyManualTestInstruction(it, -time.Minute)
	h.Service.inbox.mu.Unlock()

	_, err := suggestReplyWithTurn(t, h, "turn-1", manualTestOrdinaryDraft+" yes, all of them are on")
	if !replyPolicyManualRefusal(err) {
		t.Fatalf("suggestion under an instruction older than the newest message: error = %v, want the manual-category refusal", err)
	}
	h.Service.inbox.mu.Lock()
	defer h.Service.inbox.mu.Unlock()
	if it.Suggestion != nil {
		t.Fatalf("the old instruction let a draft for the newer message through: %+v", it.Suggestion)
	}
}

// What must stay as it was for a manual-only incoming message whose reply lands in another draftable category: a
// conversation the item was handed to, a rewrite the owner instructed, and the owner's on-demand draft. Each leaves
// the item manual-only, so the accepted draft does not let the queue gate start the twin afterwards.
func TestInboxReplyPolicyManualKeepsHandedInstructedAndOnDemandDrafts(t *testing.T) {
	const reply = manualTestOrdinaryDraft + " yes, all of them are on"
	stillManual := func(t *testing.T, h *inboxHub, it *InboxItem, cfg *assistantwire.InboxReplyPolicyConfig) {
		t.Helper()
		h.Service.inbox.mu.Lock()
		defer h.Service.inbox.mu.Unlock()
		if it.Suggestion == nil || it.Suggestion.Text != reply {
			t.Fatalf("the draft was not published: %+v", it.Suggestion)
		}
		if it.ReplyPolicy == nil || it.ReplyPolicy.Category != "other_reply" || !it.ReplyPolicy.ManualOnly {
			t.Fatalf("the accepted draft's classification lost the manual-only mark: %+v", it.ReplyPolicy)
		}
		if replyPolicyAllowsQueueLocked(it, compileReplyPolicy(cfg)) {
			t.Fatal("the accepted draft let the item into the automatic queue")
		}
	}

	t.Run("handed conversation", func(t *testing.T) {
		cfg := replyPolicyFeatureStatusConfig("lark")
		model, _ := replyPolicyFeatureStatusClassifier(t)
		h, _ := newReplyPolicyHub(t, *cfg, model)
		it := replyPolicyTestItem("lark:manual-handed:1", "1", manualTestQuestion)
		h.Service.inbox.mu.Lock()
		h.Service.inbox.items[it.ID] = it
		replyPolicyManualTestClassify(it, cfg, "feature_status_question", "owner_draft")
		it.Handoffs = []InboxHandoff{{MachineID: "server", SessionID: "main-1", At: time.Now().UTC(), Op: "op-1"}}
		h.Service.inbox.mu.Unlock()

		args, _ := json.Marshal(map[string]any{"item": it.ID, "kind": SuggestReply, "text": reply})
		if _, err := h.Service.toolInboxSuggest(context.Background(), "main-1", args); err != nil {
			t.Fatalf("the handed conversation's write-back error = %v, want accepted", err)
		}
		stillManual(t, h, it, cfg)
	})

	t.Run("owner instruction", func(t *testing.T) {
		cfg := replyPolicyFeatureStatusConfig("lark")
		model, _ := replyPolicyFeatureStatusClassifier(t)
		h, _ := newReplyPolicyHub(t, *cfg, model)
		it := replyPolicyTestItem("lark:manual-instructed:1", "1", manualTestQuestion)
		seedHandledReplyPolicyItem(t, h, it)
		h.Service.inbox.mu.Lock()
		replyPolicyManualTestClassify(it, cfg, "feature_status_question", "owner_draft")
		it.ReplyInstruction = replyPolicyManualTestInstruction(it, time.Minute)
		h.Service.inbox.mu.Unlock()

		if _, err := suggestReplyWithTurn(t, h, "turn-1", reply); err != nil {
			t.Fatalf("the instructed rewrite error = %v, want accepted", err)
		}
		stillManual(t, h, it, cfg)
	})

	t.Run("on-demand draft", func(t *testing.T) {
		cfg := replyPolicyFeatureStatusConfig("lark")
		model, given := replyPolicyFeatureStatusClassifier(t)
		draftModel, _ := replyPolicyClassifierModel(t, func(_ int, _, _ string, _ *http.Request) (int, string) {
			return http.StatusOK, reply
		})
		h, _ := newReplyPolicyHub(t, *cfg, model)
		h.in.models[purposeDraft] = draftModel
		// No snapshot yet: the draft's own first classification files the incoming question, the second files the text.
		it := replyPolicyTestItem("lark:manual-on-demand:1", "1", manualTestQuestion)
		h.putItems(it)

		if got, err := h.Service.draftReply(context.Background(), it.ID, ""); err != nil || got != reply {
			t.Fatalf("on-demand draft = (%q, %v), want the generated draft", got, err)
		}
		if got := given(); len(got) != 2 || got[0] != "feature_status_question" || got[1] != "other_reply" {
			t.Fatalf("classifier answers %v, want the incoming question filed manual-only and the draft filed other_reply", got)
		}
		stillManual(t, h, it, cfg)
	})
}

// A conversation a watch rule woke has no association with an inbox item: only the item's own processing conversation
// and a recorded hand-off do (handedItem, inboxreconcile.ResolveHandedItem). The wake does not grant one, a manual
// category does not either, and with a recorded hand-off the same conversation writes back.
func TestInboxReplyPolicyManualWokenConversationWritesBackOnlyWithAHandoff(t *testing.T) {
	const reply = manualTestOrdinaryDraft + " yes, all of them are on"
	for _, incoming := range []struct{ name, text, category string }{
		{"manual category", manualTestQuestion, "feature_status_question"},
		{"ordinary category", manualTestOrdinary, "other_reply"},
	} {
		t.Run(incoming.name, func(t *testing.T) {
			cfg := replyPolicyFeatureStatusConfig("lark")
			model, given := replyPolicyFeatureStatusClassifier(t)
			h, _ := newReplyPolicyHub(t, *cfg, model)
			it := replyPolicyTestItem("lark:manual-woken:1", "1", incoming.text)
			h.Service.inbox.mu.Lock()
			h.Service.inbox.items[it.ID] = it
			replyPolicyManualTestClassify(it, cfg, incoming.category, "owner_draft")
			h.Service.inbox.mu.Unlock()
			now := time.Now()
			h.Service.noteExternalWatchWake("server", "woken-1", "synthetic-watch", now, now)
			args, _ := json.Marshal(map[string]any{"item": it.ID, "kind": SuggestReply, "text": reply})

			_, err := h.Service.toolInboxSuggest(context.Background(), "woken-1", args)
			var refusal errSuggestion
			if !errors.As(err, &refusal) || !strings.Contains(refusal.msg, "was not handed to this conversation") {
				t.Fatalf("unassociated woken conversation's write-back error = %v, want the not-handed refusal", err)
			}
			h.Service.inbox.mu.Lock()
			published, category := it.Suggestion, it.ReplyPolicy.Category
			h.Service.inbox.mu.Unlock()
			if published != nil || category != incoming.category || len(given()) != 0 {
				t.Fatalf("the refused write-back changed the item or reached the classifier: suggestion=%+v category=%q classifier=%v", published, category, given())
			}

			h.Service.inbox.mu.Lock()
			it.Handoffs = []InboxHandoff{{MachineID: "server", SessionID: "woken-1", At: time.Now().UTC(), Op: "op-1"}}
			h.Service.inbox.mu.Unlock()
			if _, err := h.Service.toolInboxSuggest(context.Background(), "woken-1", args); err != nil {
				t.Fatalf("the same conversation with a recorded hand-off: error = %v, want accepted", err)
			}
			h.Service.inbox.mu.Lock()
			defer h.Service.inbox.mu.Unlock()
			if it.Suggestion == nil || it.Suggestion.Text != reply {
				t.Fatalf("the handed conversation's suggestion was not published: %+v", it.Suggestion)
			}
		})
	}
}

// The entries below run on items shaped like the Feishu plugin's (source larkx) under the two-category policy.

func TestInboxReplyPolicyManualLarkxHandlingPass(t *testing.T) {
	cfg := replyPolicyFeatureStatusConfig("larkx")
	model, given := replyPolicyFeatureStatusClassifier(t)
	h, _ := newReplyPolicyHub(t, *cfg, model)
	question := replyPolicyLarkxItem("larkx:oc_example_a:om_1", "mention", manualTestQuestion)
	h.putItems(question)

	h.Service.handPass(context.Background())
	h.Service.inbox.mu.Lock()
	agent, handling, snap := question.Agent, question.Handling, question.ReplyPolicy
	h.Service.inbox.mu.Unlock()
	if h.f.made != 0 || agent != nil || handling != nil {
		t.Fatalf("the feature-status question was queued or started: starts=%d agent=%+v handling=%+v", h.f.made, agent, handling)
	}
	if snap == nil || snap.Category != "feature_status_question" || snap.Route != assistantwire.ReplyRouteOwnerDraft || !snap.ManualOnly ||
		snap.IncomingCategory != "feature_status_question" || snap.Error != "" {
		t.Fatalf("the question's classification = %+v, want feature_status_question kept draftable and manual-only", snap)
	}
	if got := given(); len(got) != 1 {
		t.Fatalf("the pass classified the question %d times, want once", len(got))
	}

	ordinary := replyPolicyLarkxItem("larkx:oc_example_b:om_2", "dm", manualTestOrdinary)
	h.putItems(ordinary)
	h.Service.handPass(context.Background())
	h.Service.inbox.mu.Lock()
	ordinarySnap, questionAgent := ordinary.ReplyPolicy, question.Agent
	h.Service.inbox.mu.Unlock()
	if h.f.made != 1 || questionAgent != nil {
		t.Fatalf("after an ordinary message arrived: starts=%d (want 1, the ordinary one) question agent=%+v", h.f.made, questionAgent)
	}
	if ordinarySnap == nil || ordinarySnap.Category != "other_reply" || ordinarySnap.IncomingCategory != "other_reply" || ordinarySnap.ManualOnly {
		t.Fatalf("the ordinary message's classification = %+v, want other_reply without the manual-only mark", ordinarySnap)
	}
}

func TestInboxReplyPolicyManualLarkxRetry(t *testing.T) {
	cfg := replyPolicyFeatureStatusConfig("larkx")
	h, _ := newReplyPolicyHub(t, *cfg, nil)
	it := replyPolicyLarkxItem("larkx:oc_example_a:om_1", "mention", manualTestQuestion)
	now := time.Now().UTC()
	h.Service.inbox.mu.Lock()
	h.Service.inbox.items[it.ID] = it
	replyPolicyManualTestClassify(it, cfg, "feature_status_question", "owner_draft")
	it.Agent = &InboxAgent{State: AgentFailed, Of: it.Last}
	h.Service.inbox.setHandling(it, HandlingFailed, "failed", now)
	h.Service.inbox.mu.Unlock()

	_, status, code, err := h.Service.retryInboxHandling(context.Background(), it.ID)
	if err == nil || status != http.StatusConflict || code != assistantwire.CodeInboxReplyPolicyBlocked {
		t.Fatalf("retry of a manual-only item: status=%d code=%q err=%v, want 409 reply_policy_blocked", status, code, err)
	}
	if h.f.made != 0 {
		t.Fatalf("the refused retry started %d conversations", h.f.made)
	}
}

func TestInboxReplyPolicyManualLarkxLaterMessagesToTheProcessingConversation(t *testing.T) {
	for _, tc := range []struct {
		name, text, category string
		instructed           time.Duration // when the owner's instruction came, from the newest message's arrival; 0: none
		want                 bool
	}{
		{"manual-only work stays out", manualTestQuestion, "feature_status_question", 0, false},
		{"an instructed rewrite goes in", manualTestQuestion, "feature_status_question", time.Minute, true},
		{"an instruction older than the newest message does not let it in", manualTestQuestion, "feature_status_question", -time.Minute, false},
		{"ordinary work goes in", manualTestOrdinary, "other_reply", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := replyPolicyFeatureStatusConfig("larkx")
			h, _ := newReplyPolicyHub(t, *cfg, nil)
			it := replyPolicyLarkxItem("larkx:oc_example_a:om_1", "mention", tc.text)
			seedHandledReplyPolicyItem(t, h, it)
			h.Service.inbox.mu.Lock()
			replyPolicyManualTestClassify(it, cfg, tc.category, "owner_draft")
			if tc.instructed != 0 {
				it.ReplyInstruction = replyPolicyManualTestInstruction(it, tc.instructed)
			}
			it.Agent.Pending = nil
			it.Agent.queueNote(inboxNote{Name: prompts.NoteNewMessages, Context: it.Context})
			it.Agent.Wake = true
			h.Service.inbox.mu.Unlock()

			before := len(h.f.sentToAgents())
			h.Service.deliverNotes(t.Context(), it)
			if sent := len(h.f.sentToAgents()) - before; (sent > 0) != tc.want {
				t.Fatalf("%d messages reached the processing conversation, want delivery=%t", sent, tc.want)
			}
		})
	}
}

func TestInboxReplyPolicyManualLarkxStillAlertsTheOwner(t *testing.T) {
	s, f := newAlertService(t, "on", "")
	cfg := replyPolicyFeatureStatusConfig("larkx")
	f.inbox.mu.Lock()
	f.inbox.cfg.ReplyPolicy = cfg
	f.inbox.mu.Unlock()
	it := replyPolicyLarkxItem("larkx:oc_example_a:om_1", "mention", manualTestQuestion)
	replyPolicyManualTestClassify(it, cfg, "feature_status_question", "owner_draft")
	alertPut(s, it)

	mark := waitAlertMarker(t, s, it.ID, "100")
	if mark.Outcome != inboxcontext.NeedsYouAlertSent || mark.Reason != inboxcontext.NeedsYouAlertMention {
		t.Fatalf("the alert for a manual-only mention = %+v, want sent as a mention", mark)
	}
	if pushes := alertPushes(f); len(pushes) != 1 {
		t.Fatalf("%d pushes for the manual-only mention, want 1", len(pushes))
	}
}

// ---- Automatic handling waits for the incoming message classified on its own ----

// replyPolicyManualTestCombinedSnapshot is the classification an instructed on-demand draft of an ordinary message
// leaves on the item: of the message together with the draft, current, draftable, and silent about the message alone.
func replyPolicyManualTestCombinedSnapshot(it *InboxItem, cfg *assistantwire.InboxReplyPolicyConfig) *InboxReplyPolicySnapshot {
	return &InboxReplyPolicySnapshot{
		Category: "other_reply", Route: assistantwire.ReplyRouteOwnerDraft,
		ContentVersion: replyPolicyContentVersion(it), PolicyRevision: compileReplyPolicy(cfg).revision,
	}
}

// replyPolicyManualTestKeptDraft checks that the owner's pending draft and what its confirmation is checked against
// are as they were before automatic handling looked at the item.
func replyPolicyManualTestKeptDraft(t *testing.T, it *InboxItem, text string, bound *InboxReplyPolicySnapshot) {
	t.Helper()
	g := currentSuggestion(it)
	if g == nil || g.Text != text {
		t.Fatalf("the owner's draft was replaced or dropped: %+v", g)
	}
	if !sameReplyPolicyBinding(bound, it.ReplyPolicy) || !sameReplyPolicyBinding(g.ReplyPolicy, it.ReplyPolicy) {
		t.Fatalf("the draft's binding changed: item %+v, draft %+v, before %+v", it.ReplyPolicy, g.ReplyPolicy, bound)
	}
}

// The owner drafts on demand with an instruction first; a handling pass comes afterwards. The instructed draft's
// classification is of the message together with the draft, so the pass may not start the twin on it: the message is
// classified on its own once, a feature-status question is not started, an ordinary message is, and the owner's draft
// keeps the classification its confirmation is bound to.
func TestInboxReplyPolicyManualInstructedDraftThenHandlingPass(t *testing.T) {
	const reply = manualTestOrdinaryDraft + " noted, will do"
	for _, tc := range []struct {
		name, text, incoming string
		starts, afterDraft   int // conversations started by the pass; classifier answers after the draft alone
	}{
		// The draft's first classification already sees the question, so the accepted draft carries the manual mark.
		{"a feature-status question is not started", manualTestQuestion, "", 0, 2},
		{"an ordinary message is classified alone once, then started", manualTestOrdinary, "other_reply", 1, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := replyPolicyFeatureStatusConfig("larkx")
			model, given := replyPolicyFeatureStatusClassifier(t)
			draftModel, _ := replyPolicyClassifierModel(t, func(_ int, _, _ string, _ *http.Request) (int, string) {
				return http.StatusOK, reply
			})
			h, _ := newReplyPolicyHub(t, *cfg, model)
			h.in.models[purposeDraft] = draftModel
			it := replyPolicyLarkxItem("larkx:oc_example_a:om_1", "dm", tc.text)
			h.putItems(it)

			if got, err := h.Service.draftReply(context.Background(), it.ID, "Synthetic instruction: keep it short"); err != nil || got != reply {
				t.Fatalf("instructed on-demand draft = (%q, %v), want the generated draft", got, err)
			}
			// What the manual draft leaves, before any pass. It records the draft on the item's agent record
			// (state drafted, no conversation): that record is the owner's draft, not queued automatic work.
			manual := tc.starts == 0
			var bound *InboxReplyPolicySnapshot
			func() {
				h.Service.inbox.mu.Lock()
				defer h.Service.inbox.mu.Unlock()
				bound = cloneReplyPolicySnapshot(it.ReplyPolicy)
				a := it.Agent
				if a == nil || a.State != AgentDrafted || a.Draft != reply || a.DraftedAt == nil ||
					a.SessionID != "" || a.MachineID != "" || a.StartedAt != nil || a.Of != "" || a.Wake || len(a.Pending) != 0 {
					t.Fatalf("after the manual draft the agent record = %+v, want the draft recorded without a conversation", a)
				}
				if it.Handling == nil || it.Handling.State != HandlingDone || it.Handling.SessionID != "" {
					t.Fatalf("after the manual draft the handling = %+v, want done without a conversation", it.Handling)
				}
				if g := currentSuggestion(it); g == nil || g.Kind != SuggestReply || g.Handback || g.Text != reply {
					t.Fatalf("after the manual draft the suggestion = %+v, want the generated reply", g)
				}
				replyPolicyManualTestKeptDraft(t, it, reply, bound)
			}()
			if got := given(); len(got) != tc.afterDraft {
				t.Fatalf("the draft was classified %d times, want %d", len(got), tc.afterDraft)
			}
			// The instruction makes the draft's first classification one of the message with the instruction, so the
			// snapshot names no incoming category. A question is still marked manual-only by that classification.
			if bound == nil || bound.Category != "other_reply" || bound.IncomingCategory != "" || bound.ManualOnly != manual {
				t.Fatalf("the instructed draft's classification = %+v, want other_reply without an incoming category, manual-only %t", bound, manual)
			}

			// A manual-only mark already says what the queue gate needs: no further classification. Without it the
			// message is classified alone once, by the first pass that sees it, and never again.
			extra := 1
			if manual {
				extra = 0
			}
			afterPass := func(pass int) {
				t.Helper()
				h.Service.handPass(context.Background())
				h.Service.inbox.mu.Lock()
				defer h.Service.inbox.mu.Unlock()
				if got := len(given()) - tc.afterDraft; got != extra {
					t.Fatalf("pass %d: the message was classified %d more times in all, want %d", pass, got, extra)
				}
				if it.ReplyPolicy == nil || it.ReplyPolicy.IncomingCategory != tc.incoming || it.ReplyPolicy.ManualOnly != manual {
					t.Fatalf("pass %d: the classification = %+v, want incoming %q, manual-only %t", pass, it.ReplyPolicy, tc.incoming, manual)
				}
				replyPolicyManualTestKeptDraft(t, it, reply, bound)
				if !manual {
					// The control: an ordinary message is not held back by the earlier manual draft.
					if h.f.made > tc.starts || pass == 2 && h.f.made != tc.starts {
						t.Fatalf("pass %d: %d conversations started, want %d by the second pass", pass, h.f.made, tc.starts)
					}
					return
				}
				if h.f.made != 0 {
					t.Fatalf("pass %d: %d conversations were started for the question", pass, h.f.made)
				}
				// Not queued, no automatic conversation, no start time: the agent record is still only the manual draft.
				a := it.Agent
				if a == nil || a.State != AgentDrafted || a.Draft != reply {
					t.Fatalf("pass %d: the agent record = %+v, want the manual draft still recorded", pass, a)
				}
				if a.State == AgentQueued || a.State == AgentRunning || a.SessionID != "" || a.MachineID != "" || a.StartedAt != nil ||
					a.Of != "" || a.ProcessingTurn != "" || a.Wake || a.WakeSlot || len(a.Pending) != 0 || a.Attempts != 0 {
					t.Fatalf("pass %d: the question was queued or given a conversation: %+v", pass, a)
				}
				if it.Handling == nil || it.Handling.State != HandlingDone || it.Handling.SessionID != "" || it.handlingActive() {
					t.Fatalf("pass %d: the handling = %+v, want still done without a conversation", pass, it.Handling)
				}
			}
			afterPass(1)
			afterPass(2) // a second pass neither classifies the same content again nor starts anything more
		})
	}
}

// The same state on an item that already has a processing conversation with notes waiting: nothing is sent on the
// draft's classification; the queue gate then classifies the message alone, once; after that an ordinary message's
// notes go in and a feature-status question's do not. The pending draft and its binding stay.
func TestInboxReplyPolicyManualCombinedSnapshotDoesNotDeliverNotes(t *testing.T) {
	const reply = manualTestOrdinaryDraft + " noted, will do"
	for _, tc := range []struct {
		name, text, incoming string
		want                 bool
	}{
		{"a feature-status question stays out", manualTestQuestion, "feature_status_question", false},
		{"an ordinary message goes in once classified alone", manualTestOrdinary, "other_reply", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := replyPolicyFeatureStatusConfig("larkx")
			model, given := replyPolicyFeatureStatusClassifier(t)
			h, _ := newReplyPolicyHub(t, *cfg, model)
			it := replyPolicyLarkxItem("larkx:oc_example_a:om_1", "mention", tc.text)
			seedHandledReplyPolicyItem(t, h, it)
			h.Service.inbox.mu.Lock()
			bound := replyPolicyManualTestCombinedSnapshot(it, cfg)
			it.ReplyPolicy = cloneReplyPolicySnapshot(bound)
			it.Suggestion = &InboxSuggestion{Version: 1, Kind: SuggestReply, Text: reply, At: time.Now().UTC(), ReplyPolicy: cloneReplyPolicySnapshot(bound)}
			it.SuggestSeq = 1
			it.Agent.Pending = nil
			it.Agent.queueNote(inboxNote{Name: prompts.NoteNewMessages, Context: it.Context})
			it.Agent.Wake = true
			h.Service.inbox.mu.Unlock()

			before := len(h.f.sentToAgents())
			h.Service.deliverNotes(t.Context(), it)
			if sent := len(h.f.sentToAgents()) - before; sent != 0 {
				t.Fatalf("%d messages reached the processing conversation on the draft's classification alone", sent)
			}
			policy := compileReplyPolicy(cfg)
			h.Service.gateReplyPolicyQueue(t.Context(), policy, time.Time{})
			h.Service.gateReplyPolicyQueue(t.Context(), policy, time.Time{})
			if got := given(); len(got) != 1 || got[0] != tc.incoming {
				t.Fatalf("the queue gate's classifications = %v, want one, %q", got, tc.incoming)
			}
			h.Service.deliverNotes(t.Context(), it)
			if sent := len(h.f.sentToAgents()) - before; (sent > 0) != tc.want {
				t.Fatalf("%d messages reached the processing conversation, want delivery=%t", sent, tc.want)
			}
			h.Service.inbox.mu.Lock()
			defer h.Service.inbox.mu.Unlock()
			if it.ReplyPolicy.IncomingCategory != tc.incoming || it.ReplyPolicy.ManualOnly == tc.want {
				t.Fatalf("the classification = %+v, want incoming %q, manual-only %t", it.ReplyPolicy, tc.incoming, !tc.want)
			}
			replyPolicyManualTestKeptDraft(t, it, reply, bound)
		})
	}
}

// The owner's retry of a failed handling is automatic handling. On a snapshot that only classifies the message with a
// draft it classifies the message alone first: a feature-status question is refused, an ordinary message is not held
// back, and the retry's own chain entry is not an owner instruction for a reply.
func TestInboxReplyPolicyManualRetryClassifiesTheIncomingMessageFirst(t *testing.T) {
	for _, tc := range []struct {
		name, text, incoming string
		blocked              bool
	}{
		{"a feature-status question is refused", manualTestQuestion, "feature_status_question", true},
		{"an ordinary message is retried", manualTestOrdinary, "other_reply", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := replyPolicyFeatureStatusConfig("larkx")
			model, given := replyPolicyFeatureStatusClassifier(t)
			h, _ := newReplyPolicyHub(t, *cfg, model)
			it := replyPolicyLarkxItem("larkx:oc_example_a:om_1", "mention", tc.text)
			now := time.Now().UTC()
			h.Service.inbox.mu.Lock()
			h.Service.inbox.items[it.ID] = it
			it.ReplyPolicy = replyPolicyManualTestCombinedSnapshot(it, cfg)
			it.ArrivedOf, it.ArrivedAt = it.Last, now.Add(-time.Hour)
			it.Agent = &InboxAgent{State: AgentFailed, Of: it.Last}
			h.Service.inbox.setHandling(it, HandlingFailed, "failed", now)
			h.Service.inbox.mu.Unlock()

			_, status, code, err := h.Service.retryInboxHandling(context.Background(), it.ID)
			if blocked := err != nil && status == http.StatusConflict && code == assistantwire.CodeInboxReplyPolicyBlocked; blocked != tc.blocked {
				t.Fatalf("retry: status=%d code=%q err=%v, want reply_policy_blocked=%t", status, code, err, tc.blocked)
			}
			if !tc.blocked && err != nil {
				t.Fatalf("retry of an ordinary message error = %v", err)
			}
			if got := given(); len(got) != 1 || got[0] != tc.incoming {
				t.Fatalf("the retry's classifications = %v, want one, %q", got, tc.incoming)
			}
			h.Service.inbox.mu.Lock()
			defer h.Service.inbox.mu.Unlock()
			if it.ReplyPolicy.Category != "other_reply" || it.ReplyPolicy.IncomingCategory != tc.incoming || it.ReplyPolicy.ManualOnly != tc.blocked {
				t.Fatalf("the classification = %+v, want other_reply kept, incoming %q, manual-only %t", it.ReplyPolicy, tc.incoming, tc.blocked)
			}
			if tc.blocked {
				return
			}
			entry := chainReplyInstruction(it.Chain)
			if entry == nil || entry.Via != ViaUser {
				t.Fatalf("the retry left no chain entry of its own: %+v", entry)
			}
			policy := compileReplyPolicy(cfg)
			if got, _ := policy.currentReplyInstruction(it, "Synthetic reply"); got != nil || replyInstructionCurrent(it, entry) {
				t.Fatalf("the retry's chain entry counts as an owner instruction for a reply: %+v", entry)
			}
		})
	}
}

// A classification of the incoming message that is already on a current snapshot is not replaced by a later one, a
// manual-only mark is never removed, and a failed one changes nothing.
func TestInboxReplyPolicyManualStoreIncomingKeepsTheCurrentSnapshot(t *testing.T) {
	cfg := replyPolicyFeatureStatusConfig("lark")
	policy := compileReplyPolicy(cfg)
	h, _ := newReplyPolicyHub(t, *cfg, nil)
	b := &h.Service.inbox
	it := replyPolicyTestItem("lark:manual-store:1", "1", manualTestOrdinary)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.items[it.ID] = it
	cv := replyPolicyContentVersion(it)
	incoming := func(category, failure string) *InboxReplyPolicySnapshot {
		snap := &InboxReplyPolicySnapshot{Category: category, Route: assistantwire.ReplyRouteOwnerDraft, ContentVersion: cv, PolicyRevision: policy.revision, Error: failure}
		policy.markIncoming(snap)
		return snap
	}
	it.ReplyPolicy = replyPolicyManualTestCombinedSnapshot(it, cfg)
	bound := cloneReplyPolicySnapshot(it.ReplyPolicy)

	if w := b.storeIncomingReplyPolicyLocked(it, policy, incoming("feature_status_question", "synthetic classifier failure"), cv); w != nil {
		t.Fatal("a failed classification of the incoming message changed a current snapshot")
	}
	if b.storeIncomingReplyPolicyLocked(it, policy, incoming("other_reply", ""), cv) == nil || it.ReplyPolicy.IncomingCategory != "other_reply" ||
		!replyPolicyAllowsQueueLocked(it, policy) {
		t.Fatalf("an ordinary incoming classification was not kept: %+v", it.ReplyPolicy)
	}
	if b.storeIncomingReplyPolicyLocked(it, policy, incoming("other_reply", ""), cv) != nil {
		t.Fatal("the same classification was written again")
	}
	if b.storeIncomingReplyPolicyLocked(it, policy, incoming("feature_status_question", ""), cv) == nil || !it.ReplyPolicy.ManualOnly ||
		replyPolicyAllowsQueueLocked(it, policy) {
		t.Fatalf("a later manual-only classification did not close the item: %+v", it.ReplyPolicy)
	}
	if b.storeIncomingReplyPolicyLocked(it, policy, incoming("other_reply", ""), cv) != nil || !it.ReplyPolicy.ManualOnly {
		t.Fatalf("a later ordinary classification reopened a manual-only item: %+v", it.ReplyPolicy)
	}
	if !sameReplyPolicyBinding(bound, it.ReplyPolicy) {
		t.Fatalf("storing the incoming classification changed the draft's binding: %+v, before %+v", it.ReplyPolicy, bound)
	}

	// A snapshot of other content is replaced, as the queue gate always did.
	it.ReplyPolicy.ContentVersion = "another-content-version"
	if b.storeIncomingReplyPolicyLocked(it, policy, incoming("other_reply", ""), cv) == nil || it.ReplyPolicy.ContentVersion != cv ||
		it.ReplyPolicy.ManualOnly || it.ReplyPolicy.IncomingCategory != "other_reply" {
		t.Fatalf("a stale snapshot was not replaced: %+v", it.ReplyPolicy)
	}
}

// ---- An old or changed instruction is not the new draft's instruction ----

// An instruction given before the newest message arrived stays on the item. Under manual categories it neither
// enters the classifier input for the new message's draft nor names that draft.
func TestInboxReplyPolicyManualOldInstructionIsLeftOutOfANewDraft(t *testing.T) {
	const oldWords = "Synthetic old instruction " + manualTestStatusDraft
	cfg := replyPolicyFeatureStatusConfig("lark")
	var mu sync.Mutex
	var inputs []string
	model, given := replyPolicyFeatureStatusClassifierWith(t, func(_ int, user string) {
		mu.Lock()
		inputs = append(inputs, user)
		mu.Unlock()
	})
	h, _ := newReplyPolicyHub(t, *cfg, model)
	it := replyPolicyTestItem("lark:manual-old-words:1", "1", manualTestOrdinary)
	seedHandledReplyPolicyItem(t, h, it)
	h.Service.inbox.mu.Lock()
	replyPolicyManualTestClassify(it, cfg, "other_reply", "owner_draft")
	it.ReplyInstruction = replyPolicyManualTestInstruction(it, -time.Minute)
	it.ReplyInstruction.Detail = oldWords
	h.Service.inbox.mu.Unlock()

	const reply = "Synthetic reply: Thursday it is"
	if _, err := suggestReplyWithTurn(t, h, "turn-1", reply); err != nil {
		t.Fatalf("the ordinary write-back error = %v, want accepted", err)
	}
	mu.Lock()
	for _, in := range inputs {
		if strings.Contains(in, oldWords) {
			t.Fatalf("the old instruction reached the classifier: %q", in)
		}
	}
	mu.Unlock()
	if got := given(); len(got) != 1 || got[0] != "other_reply" {
		t.Fatalf("classifier answers %v, want the reply filed other_reply once", got)
	}
	h.Service.inbox.mu.Lock()
	defer h.Service.inbox.mu.Unlock()
	if g := currentSuggestion(it); g == nil || g.Text != reply || g.ReplyInstruction != "" {
		t.Fatalf("the draft = %+v, want published without the old instruction's id", g)
	}
}

// The owner withdraws or replaces the instruction while the classifier runs. The classification was made under the
// instruction as it was; the write-back is refused and nothing is published under it.
func TestInboxReplyPolicyManualInstructionChangedWhileClassifying(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(it *InboxItem)
	}{
		{"withdrawn", func(it *InboxItem) { it.ReplyInstruction = nil }},
		{"replaced", func(it *InboxItem) {
			it.ReplyInstruction = &InboxChainEntry{ID: "c2", Kind: ChainInstructed, At: it.ArrivedAt.Add(2 * time.Minute), Detail: "Synthetic instruction: decline instead"}
		}},
		{"overtaken by a newer arrival stamp", func(it *InboxItem) { it.ArrivedAt = it.ReplyInstruction.At.Add(time.Minute) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := replyPolicyFeatureStatusConfig("lark")
			var h *inboxHub
			it := replyPolicyTestItem("lark:manual-instruction-window:1", "1", manualTestQuestion)
			var once sync.Once
			model, _ := replyPolicyFeatureStatusClassifierWith(t, func(int, string) {
				once.Do(func() {
					h.Service.inbox.mu.Lock()
					tc.change(it)
					h.Service.inbox.mu.Unlock()
				})
			})
			h, _ = newReplyPolicyHub(t, *cfg, model)
			seedHandledReplyPolicyItem(t, h, it)
			h.Service.inbox.mu.Lock()
			replyPolicyManualTestClassify(it, cfg, "feature_status_question", "owner_draft")
			it.ReplyInstruction = replyPolicyManualTestInstruction(it, time.Minute)
			h.Service.inbox.mu.Unlock()

			if _, err := suggestReplyWithTurn(t, h, "turn-1", manualTestOrdinaryDraft+" yes, all of them are on"); err == nil {
				t.Fatal("the write-back was accepted under an instruction the item no longer holds")
			}
			h.Service.inbox.mu.Lock()
			defer h.Service.inbox.mu.Unlock()
			if g := currentSuggestion(it); g != nil {
				t.Fatalf("a draft was published under the changed instruction: %+v", g)
			}
		})
	}
}

// While an unasked write-back is being classified, the queue gate stores that the same content is manual-only. The
// classification of the incoming message that the write-back made itself comes back ordinary afterwards; it does not
// let the draft through, and the stored verdict stays.
func TestInboxReplyPolicyManualStoredVerdictWinsOverALaterOrdinaryOne(t *testing.T) {
	cfg := replyPolicyFeatureStatusConfig("lark")
	var h *inboxHub
	it := replyPolicyTestItem("lark:manual-stored-verdict:1", "1", manualTestOrdinary)
	var once sync.Once
	model, given := replyPolicyFeatureStatusClassifierWith(t, func(int, string) {
		once.Do(func() {
			h.Service.inbox.mu.Lock()
			replyPolicyManualTestClassify(it, cfg, "feature_status_question", "owner_draft")
			h.Service.inbox.mu.Unlock()
		})
	})
	h, _ = newReplyPolicyHub(t, *cfg, model)
	seedHandledReplyPolicyItem(t, h, it) // no classification of the incoming message yet

	_, err := suggestReplyWithTurn(t, h, "turn-1", manualTestOrdinaryDraft+" Thursday it is")
	if !replyPolicyManualRefusal(err) {
		t.Fatalf("write-back error = %v, want the manual-category refusal", err)
	}
	if got := given(); len(got) != 2 || got[0] != "other_reply" || got[1] != "other_reply" {
		t.Fatalf("classifier answers %v, want the reply and the incoming message both filed other_reply", got)
	}
	h.Service.inbox.mu.Lock()
	defer h.Service.inbox.mu.Unlock()
	if g := currentSuggestion(it); g != nil {
		t.Fatalf("the later ordinary classification let a draft through: %+v", g)
	}
	if snap := it.ReplyPolicy; snap == nil || !snap.ManualOnly || snap.IncomingCategory != "feature_status_question" {
		t.Fatalf("the stored verdict = %+v, want it kept manual-only", snap)
	}
}

// The last check before the draft is written, after the later unlocked validations: the instruction the draft was
// classified under must still be the item's, and an unasked draft stops on a manual-only verdict stored meanwhile.
func TestInboxReplyPolicyManualPublishCheck(t *testing.T) {
	cfg := replyPolicyFeatureStatusConfig("lark")
	policy := compileReplyPolicy(cfg)
	it := replyPolicyTestItem("lark:manual-publish:1", "1", manualTestQuestion)
	snap := replyPolicyManualTestCombinedSnapshot(it, cfg)
	it.ReplyPolicy = cloneReplyPolicySnapshot(snap)
	it.ReplyInstruction = replyPolicyManualTestInstruction(it, time.Minute)
	given := *it.ReplyInstruction
	c1 := &given

	if err := policy.manualPublishRefusalLocked(it, true, c1, "Synthetic reply", snap); err != nil {
		t.Fatalf("a draft under the item's current instruction was refused: %v", err)
	}
	if err := policy.manualPublishRefusalLocked(it, true, nil, "Synthetic reply", snap); err == nil {
		t.Fatal("a draft classified without the instruction the item now holds was let through")
	}
	it.ReplyInstruction = &InboxChainEntry{ID: "c2", Kind: ChainInstructed, At: it.ArrivedAt.Add(2 * time.Minute), Detail: "Synthetic instruction: decline instead"}
	if err := policy.manualPublishRefusalLocked(it, true, c1, "Synthetic reply", snap); err == nil {
		t.Fatal("a draft under a replaced instruction was let through")
	}
	it.ReplyInstruction = nil
	if err := policy.manualPublishRefusalLocked(it, true, c1, "Synthetic reply", snap); err == nil {
		t.Fatal("a draft under a withdrawn instruction was let through")
	}
	if err := policy.manualPublishRefusalLocked(it, true, nil, "Synthetic reply", snap); err != nil {
		t.Fatalf("an unasked draft without a manual-only verdict was refused: %v", err)
	}
	replyPolicyManualTestClassify(it, cfg, "feature_status_question", "owner_draft")
	if err := policy.manualPublishRefusalLocked(it, true, nil, "Synthetic reply", snap); !replyPolicyManualRefusal(err) {
		t.Fatalf("an unasked draft on a manual-only item: error = %v, want the manual-category refusal", err)
	}
	if err := policy.manualPublishRefusalLocked(it, false, nil, "Synthetic reply", snap); err != nil {
		t.Fatalf("a handed conversation's draft was refused: %v", err)
	}
	// A policy without manual categories is not asked any of this.
	plain := compileReplyPolicy(replyPolicyTestConfig())
	it.ReplyInstruction = replyPolicyManualTestInstruction(it, -time.Minute)
	if err := plain.manualPublishRefusalLocked(it, true, nil, "Synthetic reply", snap); err != nil {
		t.Fatalf("a policy without manual categories refused: %v", err)
	}
	if got, _ := plain.currentReplyInstruction(it, "Synthetic reply"); got == nil || got.ID != "c1" {
		t.Fatalf("a policy without manual categories dropped the instruction: %+v", got)
	}
}

// ---- The two other readers of the item's instruction: reply grounding and the Agent-proposal exception ----

// manualTestTicket is an identifier the grounding check looks for; in these fixtures it appears only in what the
// owner said, never in the message.
const manualTestTicket = "INC-4821"

// replyPolicyManualTestRetryEntry is the chain entry a retry of a failed handling leaves, with its failure reason.
func replyPolicyManualTestRetryEntry(it *InboxItem, reason string) InboxChainEntry {
	return InboxChainEntry{ID: "c9", Kind: ChainInstructed, Via: ViaUser, At: it.ArrivedAt.Add(time.Minute), Text: "Synthetic retry", Detail: reason}
}

// What the grounding check may take identifiers from. Under manual categories: the rewrite instruction given after
// the newest message arrived and the instruction of the hand-off to the suggesting conversation, not an instruction
// for an earlier message and not a retry's failure reason. Other policies and items the policy does not cover keep
// inboxItemOwnerInstruction unchanged.
func TestInboxReplyPolicyManualGroundingInstruction(t *testing.T) {
	cfg := replyPolicyFeatureStatusConfig("lark")
	policy := compileReplyPolicy(cfg)
	plain := compileReplyPolicy(replyPolicyTestConfig())
	elsewhere := compileReplyPolicy(replyPolicyFeatureStatusConfig("mail"))
	const words = "Synthetic instruction: mention " + manualTestTicket
	newItem := func() *InboxItem {
		it := replyPolicyTestItem("lark:manual-grounding:1", "1", manualTestOrdinary)
		replyPolicyManualTestInstruction(it, 0) // stamps the arrival
		return it
	}
	has := func(got string) bool { return strings.Contains(got, manualTestTicket) }

	old := newItem()
	old.ReplyInstruction = replyPolicyManualTestInstruction(old, -time.Minute)
	old.ReplyInstruction.Detail = words
	if got := inboxItemGroundingInstruction(old, nil, policy, "Synthetic reply"); has(got) {
		t.Fatalf("an instruction for an earlier message vouches for the ticket: %q", got)
	}
	for name, other := range map[string]replyPolicySpec{"no manual categories": plain, "another source": elsewhere, "no policy": {}} {
		if got, want := inboxItemGroundingInstruction(old, nil, other, "Synthetic reply"), inboxItemOwnerInstruction(old, nil); got != want || !has(got) {
			t.Fatalf("%s: grounding instruction = %q, want it unchanged (%q)", name, got, want)
		}
	}

	retried := newItem()
	retried.Chain = []InboxChainEntry{replyPolicyManualTestRetryEntry(retried, "Synthetic failure while reading "+manualTestTicket)}
	if got := inboxItemGroundingInstruction(retried, nil, policy, "Synthetic reply"); has(got) {
		t.Fatalf("a retry's failure reason vouches for the ticket: %q", got)
	}
	if got := inboxItemGroundingInstruction(retried, nil, plain, "Synthetic reply"); !has(got) {
		t.Fatalf("without manual categories the retry reason was dropped: %q", got)
	}

	current := newItem()
	current.ReplyInstruction = replyPolicyManualTestInstruction(current, time.Minute)
	current.ReplyInstruction.Detail = words
	if got := inboxItemGroundingInstruction(current, nil, policy, "Synthetic reply"); got != words {
		t.Fatalf("the current rewrite instruction = %q, want %q", got, words)
	}

	handed := newItem()
	from := &SessionRef{MachineID: "server", SessionID: "draft-1"}
	handed.Chain = []InboxChainEntry{
		{ID: "c1", Kind: ChainHandling, Via: ViaUser, At: handed.ArrivedAt.Add(time.Minute), Detail: words,
			Link: &InboxChainLink{Type: LinkSession, MachineID: from.MachineID, SessionID: from.SessionID}},
		replyPolicyManualTestRetryEntry(handed, "Synthetic failure while reading INC-9999"),
	}
	if got := inboxItemGroundingInstruction(handed, from, policy, "Synthetic reply"); got != words {
		t.Fatalf("the matching hand-off's instruction = %q, want %q alone", got, words)
	}
	if got := inboxItemGroundingInstruction(handed, &SessionRef{MachineID: "server", SessionID: "another"}, policy, "Synthetic reply"); got != "" {
		t.Fatalf("a conversation without that hand-off got %q", got)
	}
	if got := inboxItemGroundingInstruction(handed, nil, policy, "Synthetic reply"); got != "" {
		t.Fatalf("the item's own processing conversation got the hand-off's instruction: %q", got)
	}
}

// The same through the write-back entry, on an item whose content is only partly readable: a draft carrying a ticket
// number that appears only in an old instruction, or only in a retry's reason, is not published as a reply (it is
// turned into a hand-back, as any ungrounded draft is). With the rewrite instruction given for this message it is.
func TestInboxReplyPolicyManualOldInstructionDoesNotGroundANewDraft(t *testing.T) {
	const reply = "Synthetic reply: " + manualTestTicket + " is being looked at"
	const words = "Synthetic instruction: say that " + manualTestTicket + " is being looked at"
	for _, tc := range []struct {
		name      string
		seed      func(it *InboxItem)
		published bool
	}{
		{"an instruction for an earlier message", func(it *InboxItem) {
			it.ReplyInstruction = replyPolicyManualTestInstruction(it, -time.Minute)
			it.ReplyInstruction.Detail = words
		}, false},
		{"a retry's failure reason", func(it *InboxItem) {
			replyPolicyManualTestInstruction(it, 0)
			it.Chain = append(it.Chain, replyPolicyManualTestRetryEntry(it, "Synthetic failure while reading "+manualTestTicket))
		}, false},
		{"the rewrite instruction for this message", func(it *InboxItem) {
			it.ReplyInstruction = replyPolicyManualTestInstruction(it, time.Minute)
			it.ReplyInstruction.Detail = words
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := replyPolicyFeatureStatusConfig("lark")
			model, _ := replyPolicyFeatureStatusClassifier(t)
			h, _ := newReplyPolicyHub(t, *cfg, model)
			it := replyPolicyTestItem("lark:manual-grounding-entry:1", "1", manualTestOrdinary)
			it.Connector = &InboxConnector{ContentCoverage: connectorwire.ContentCoveragePartial}
			seedHandledReplyPolicyItem(t, h, it)
			h.Service.inbox.mu.Lock()
			replyPolicyManualTestClassify(it, cfg, "other_reply", "owner_draft")
			tc.seed(it)
			h.Service.inbox.mu.Unlock()

			if _, err := suggestReplyWithTurn(t, h, "turn-1", reply); err != nil {
				t.Fatalf("write-back error = %v, want it taken (as a reply or as a hand-back)", err)
			}
			h.Service.inbox.mu.Lock()
			defer h.Service.inbox.mu.Unlock()
			g := currentSuggestion(it)
			if g == nil {
				t.Fatal("nothing was recorded for the write-back")
			}
			if tc.published {
				if g.Handback || g.Text != reply || g.ReplyInstruction != "c1" {
					t.Fatalf("under the rewrite instruction for this message: handback=%t text=%q instruction=%q, want the reply as written, not handed back", g.Handback, g.Text, g.ReplyInstruction)
				}
				return
			}
			// Handed back for certain: the flag is set, and nothing that reaches the owner carries the ticket number,
			// so a draft that merely differs from the original by a word does not pass here.
			if !g.Handback {
				t.Fatalf("the draft was not handed back: text=%q note=%q", g.Text, g.Note)
			}
			if strings.TrimSpace(g.Text) == "" || g.Text == reply || strings.Contains(g.Text, manualTestTicket) || strings.Contains(g.Note, manualTestTicket) {
				t.Fatalf("the hand-back still carries the draft or its ticket number: text=%q note=%q", g.Text, g.Note)
			}
			for _, link := range g.Links {
				if strings.Contains(link.Title, manualTestTicket) || strings.Contains(link.URL, manualTestTicket) {
					t.Fatalf("a hand-back link carries the ticket number: %+v", link)
				}
			}
			if len(g.Mentions) != 0 || g.ReplyInstruction != "" {
				t.Fatalf("the hand-back kept the draft's mentions or names an instruction: mentions=%v instruction=%q", g.Mentions, g.ReplyInstruction)
			}
		})
	}
}

// The exception that lets the twin propose a new Agent task for an item tiered direct-reply. Under manual categories
// an instruction for an earlier message and a retry's entry do not give it; the rewrite instruction for this message
// does. Other policies and items the policy does not cover keep the exception for any unconsumed instruction.
func TestInboxReplyPolicyManualAgentProposalNeedsACurrentInstruction(t *testing.T) {
	tierRefusal := func(err error) bool {
		return err != nil && strings.Contains(err.Error(), "direct-reply")
	}
	for _, tc := range []struct {
		name    string
		cfg     *assistantwire.InboxReplyPolicyConfig
		seed    func(it *InboxItem)
		refused bool
	}{
		{"an instruction for an earlier message", replyPolicyFeatureStatusConfig("lark"), func(it *InboxItem) {
			it.ReplyInstruction = replyPolicyManualTestInstruction(it, -time.Minute)
		}, true},
		{"a retry's entry", replyPolicyFeatureStatusConfig("lark"), func(it *InboxItem) {
			replyPolicyManualTestInstruction(it, 0)
			it.Chain = append(it.Chain, replyPolicyManualTestRetryEntry(it, "Synthetic failure"))
		}, true},
		{"the rewrite instruction for this message", replyPolicyFeatureStatusConfig("lark"), func(it *InboxItem) {
			it.ReplyInstruction = replyPolicyManualTestInstruction(it, time.Minute)
		}, false},
		{"an old instruction without manual categories", replyPolicyTestConfig(), func(it *InboxItem) {
			it.ReplyInstruction = replyPolicyManualTestInstruction(it, -time.Minute)
		}, false},
		{"an old instruction on a source the policy does not cover", replyPolicyFeatureStatusConfig("mail"), func(it *InboxItem) {
			it.ReplyInstruction = replyPolicyManualTestInstruction(it, -time.Minute)
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := compileReplyPolicy(tc.cfg)
			model, _ := replyPolicyFeatureStatusClassifier(t)
			h, _ := newReplyPolicyHub(t, *tc.cfg, model)
			it := replyPolicyTestItem("lark:manual-agent-tier:1", "1", manualTestOrdinary)
			it.ResponseTier = assistantwire.ResponseTierDirectReply
			seedHandledReplyPolicyItem(t, h, it)
			h.Service.inbox.mu.Lock()
			tc.seed(it)
			instructed := replyPolicyOwnerInstructedLocked(it, policy)
			h.Service.inbox.mu.Unlock()
			if instructed == tc.refused {
				t.Fatalf("owner-instructed = %t, want %t", instructed, !tc.refused)
			}

			// Through the write-back entry. A proposal that gets past the tier check may still be refused further on for
			// reasons these fixtures do not set up; only the tier refusal is asserted.
			args, _ := json.Marshal(map[string]any{"kind": SuggestAgent, "text": "Synthetic task: inspect the code and report back", "processing_turn": "turn-1"})
			_, err := h.Service.toolInboxSuggest(context.Background(), "s1", args)
			if got := tierRefusal(err); got != tc.refused {
				t.Fatalf("Agent proposal error = %v, want the direct-reply refusal=%t", err, tc.refused)
			}
		})
	}
}
