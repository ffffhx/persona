//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// ownerModel triages every item as Needs you and answers the settle prompt with its current answer, keeping what that
// prompt was given.
type ownerModel struct {
	mu     sync.Mutex
	answer string
	inputs []string
	during func() // runs once while the settle prompt is being answered
}

func (m *ownerModel) set(answer string) {
	m.mu.Lock()
	m.answer = answer
	m.mu.Unlock()
}

func (m *ownerModel) asked() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.inputs...)
}

func newOwnerModel(t *testing.T, answer string) (*ownerModel, *ai.Client) {
	t.Helper()
	m := &ownerModel{answer: answer}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			System   string `json:"system"`
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		text := `{"handle":false,"reason":"示例"}`
		switch {
		case strings.Contains(in.System, "还要不要用户管"):
			m.mu.Lock()
			text = m.answer
			if len(in.Messages) > 0 {
				m.inputs = append(m.inputs, in.Messages[len(in.Messages)-1].Content)
			}
			during := m.during
			m.during = nil
			m.mu.Unlock()
			if during != nil {
				during()
			}
		case strings.Contains(in.System, "替用户分拣"):
			text = `{"tier":"action","summary":"Alice 问初稿","reason":"私聊"}`
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}})
	}))
	t.Cleanup(srv.Close)
	return m, modelAt(t, srv.URL)
}

// ownerThread is the conversation the tests' connector (source "example") reports, as larkx reports a direct chat.
const ownerThread = "chat:f1"

// evidenceAsk is the connector's thing for an incoming message at position last.
func evidenceAsk(at time.Time, last, text string) connector.InboxThing {
	t := genericThing(ownerThread, last, text)
	t.Kind, t.At = "dm", at
	return t
}

// openOwnerItem is the open item of ownerThread, nil when there is none.
func openOwnerItem(h *inboxHub) *InboxItem {
	h.Service.inbox.mu.Lock()
	defer h.Service.inbox.mu.Unlock()
	for _, it := range h.Service.inbox.items {
		if it.Source == "example" && it.Connector != nil && it.Connector.Thread == ownerThread && it.open() {
			return it
		}
	}
	return nil
}

// ownerHub has one open Needs you direct chat from a connector that reports owner evidence, at position 1.
func ownerHub(t *testing.T, answer string) (*inboxHub, *inboxConnector, *ownerModel, *InboxItem, time.Time) {
	t.Helper()
	m, model := newOwnerModel(t, answer)
	lark := &inboxConnector{}
	h, _ := admitHub(t, model, lark)
	at := time.Now().Add(-time.Minute)
	lark.things = []connector.InboxThing{evidenceAsk(at, "1", "初稿什么时候好？")}
	collectAndAdmit(h)
	waitTriage(h)
	it := openOwnerItem(h)
	if it == nil {
		t.Fatal("no item")
	}
	h.Service.inbox.mu.Lock()
	tier := it.Tier
	h.Service.inbox.mu.Unlock()
	if tier != TierAction {
		t.Fatalf("tier %q", tier)
	}
	return h, lark, m, it, at
}

// holdHandPass keeps the AI twin's hand pass from running for the rest of the test. The twin is off in ownerHub, and
// every collect starts a hand pass on a goroutine that would release the active handling state a case sets by hand
// (releaseInboxAgents), so the settle pass would then judge the evidence the case expects to be held back.
func holdHandPass(t *testing.T, h *inboxHub) {
	t.Helper()
	h.Service.inbox.handing.Lock() // waits for a pass already running
	t.Cleanup(h.Service.inbox.handing.Unlock)
}

// replied is the connector's report that the owner wrote the newest message: like larkx, with no last.
func replied(at time.Time, text, position string) connector.InboxThing {
	t := connector.InboxThing{Thread: ownerThread, Kind: "dm", Done: connector.DoneReplied, Why: "示例：你后来回复了"}
	t.OwnerResponse = &connectorwire.OwnerResponse{Kind: connectorwire.OwnerResponseReply, Text: text, Position: position}
	return t
}

func reacted(at time.Time, reaction string) connector.InboxThing {
	t := evidenceAsk(at, "1", "初稿什么时候好？")
	t.OwnerResponse = &connectorwire.OwnerResponse{Kind: connectorwire.OwnerResponseReaction, Reaction: reaction, On: "m1",
		Position: "reaction:m1:" + reaction}
	return t
}

// A reply that takes on more work keeps the item open and offers a to-do; nothing is created by itself.
func TestOwnerReplyPromisingWorkKeepsTheItemOpen(t *testing.T) {
	h, lark, m, it, at := ownerHub(t, `{"state":"committed","reason":"答应明天","todo":"明天把初稿发给 Alice"}`)
	lark.things = []connector.InboxThing{replied(at, "明天发你", "2")}
	collectAndAdmit(h)
	h.Service.inbox.mu.Lock()
	open, kept := it.open(), it.OwnerResponse != nil
	h.Service.inbox.mu.Unlock()
	if !open || !kept {
		t.Fatalf("a reported reply filed the item before it was judged: open %v, evidence %v", open, kept)
	}
	h.settleAndWait()
	h.Service.inbox.mu.Lock()
	g, open := currentSuggestion(it), it.open()
	h.Service.inbox.mu.Unlock()
	if !open || g == nil || g.Kind != SuggestTodo || g.Text != "明天把初稿发给 Alice" {
		t.Fatalf("open %v, suggestion %+v", open, g)
	}
	if e := lastChain(h, it); e.Kind != ChainHandling || e.Text != "助手建议加一个待办" {
		t.Fatalf("chain %+v", e)
	}
	if in := m.asked(); len(in) != 1 || !strings.Contains(in[0], "我：明天发你") {
		t.Fatalf("settle input %q", in)
	}
	h.Service.inbox.mu.Lock()
	agent := it.Agent
	h.Service.inbox.mu.Unlock()
	if agent != nil && agent.TodoID != "" {
		t.Fatalf("a to-do was created without the owner: %+v", agent)
	}

	// The connector reports the same reply on every collect: the offered to-do keeps the item open.
	collectAndAdmit(h)
	h.Service.inbox.mu.Lock()
	h.Service.inbox.settleAsked = map[string]time.Time{}
	h.Service.inbox.mu.Unlock()
	h.settleAndWait()
	h.Service.inbox.mu.Lock()
	g, open = currentSuggestion(it), it.open()
	h.Service.inbox.mu.Unlock()
	if !open || g == nil || g.Kind != SuggestTodo || len(m.asked()) != 1 {
		t.Fatalf("the same reply again filed or re-asked a committed item: open %v, suggestion %+v, asks %d", open, g,
			len(m.asked()))
	}
}

// The connector reports a held reply again on every collect: only new evidence changes the item, so an unchanged one
// is not written or announced again.
func TestOwnerReplyReportedAgainChangesNothing(t *testing.T) {
	h, lark, _, it, at := ownerHub(t, `{"state":"open","reason":"示例"}`)
	again := replied(at, "明天发你", "2")
	lark.things = []connector.InboxThing{again}
	collectAndAdmit(h)
	h.Service.inbox.mu.Lock()
	defer h.Service.inbox.mu.Unlock()
	if it.OwnerResponse == nil {
		t.Fatal("the reply was not held")
	}
	if changed := h.Service.inbox.applyConnector("example", "", []connector.InboxThing{again}, time.Now()); len(changed) != 0 {
		t.Fatalf("the same reply changed %d items", len(changed))
	}
	if !it.open() {
		t.Fatal("the same reply filed the item")
	}
}

// An item that moved while the model judged its owner's response is judged again on the next pass, not settleEvery
// later.
func TestOwnerResponseMovedWhileJudgedIsAskedAgainNextPass(t *testing.T) {
	h, lark, m, it, at := ownerHub(t, `{"state":"committed","reason":"答应明天","todo":"明天把初稿发给 Alice"}`)
	lark.things = []connector.InboxThing{replied(at, "明天发你", "2")}
	collectAndAdmit(h)
	m.mu.Lock()
	m.during = func() {
		h.Service.inbox.mu.Lock()
		it.OwnerResponse = &connectorwire.OwnerResponse{Kind: connectorwire.OwnerResponseReply, Text: "明天发你，最晚后天",
			Position: "3"}
		h.Service.inbox.mu.Unlock()
	}
	m.mu.Unlock()
	h.settleAndWait()
	h.Service.inbox.mu.Lock()
	g := currentSuggestion(it)
	h.Service.inbox.mu.Unlock()
	if g != nil || len(m.asked()) != 1 {
		t.Fatalf("an answer for evidence that moved was used: suggestion %+v, asks %d", g, len(m.asked()))
	}
	h.settleAndWait()
	h.Service.inbox.mu.Lock()
	g, open := currentSuggestion(it), it.open()
	h.Service.inbox.mu.Unlock()
	if in := m.asked(); len(in) != 2 || !strings.Contains(in[1], "最晚后天") || !open || g == nil || g.Kind != SuggestTodo {
		t.Fatalf("not judged again on the next pass: asks %q, open %v, suggestion %+v", in, open, g)
	}
}

// A reply that resolves the request files it as replied; reopened by hand, the same reply never files it again or
// asks again, and a newer reply is judged.
func TestOwnerReplyThatResolvesFilesAndStaysReopened(t *testing.T) {
	h, lark, m, it, at := ownerHub(t, `{"state":"replied","reason":"已答复"}`)
	lark.things = []connector.InboxThing{replied(at, "下午三点给你", "2")}
	collectAndAdmit(h)
	h.settleAndWait()
	h.Service.inbox.mu.Lock()
	open, by, of := it.open(), it.DoneBy, it.SettledOf
	h.Service.inbox.mu.Unlock()
	if open || by != "replied" || of != "2" {
		t.Fatalf("open %v, by %q, settled_of %q", open, by, of)
	}
	if e := lastChain(h, it); e.Kind != ChainSelfReplied || e.Detail != "已答复" {
		t.Fatalf("chain %+v", e)
	}

	if code, _ := inboxCall(t, h.routes(), "POST", "/api/v1/inbox/"+it.ID+"/done", `{"done":false}`); code != 200 {
		t.Fatal(code)
	}
	collectAndAdmit(h) // the connector reports the same reply again
	h.Service.inbox.mu.Lock()
	h.Service.inbox.settleAsked = map[string]time.Time{}
	h.Service.inbox.mu.Unlock()
	h.settleAndWait()
	h.Service.inbox.mu.Lock()
	open = it.open()
	h.Service.inbox.mu.Unlock()
	if !open || len(m.asked()) != 1 {
		t.Fatalf("moved back, then filed or asked again on the same reply: open %v, asks %d", open, len(m.asked()))
	}

	lark.things = []connector.InboxThing{replied(at, "已经发你了", "3")}
	collectAndAdmit(h)
	h.Service.inbox.mu.Lock()
	h.Service.inbox.settleAsked = map[string]time.Time{}
	h.Service.inbox.mu.Unlock()
	h.settleAndWait()
	h.Service.inbox.mu.Lock()
	open, of = it.open(), it.SettledOf
	h.Service.inbox.mu.Unlock()
	if open || of != "3" {
		t.Fatalf("a newer reply: open %v, settled_of %q", open, of)
	}
}

// The owner's reaction to a request that only asks for acknowledgment files it and says so.
func TestOwnerReactionAcknowledgesTheRequest(t *testing.T) {
	h, lark, m, it, at := ownerHub(t, `{"state":"replied","reason":"已确认"}`)
	lark.things = []connector.InboxThing{reacted(at, "OK")}
	collectAndAdmit(h)
	h.settleAndWait()
	h.Service.inbox.mu.Lock()
	open, by, of := it.open(), it.DoneBy, it.SettledOf
	h.Service.inbox.mu.Unlock()
	if open || by != "replied" || of != "reaction:m1:OK" {
		t.Fatalf("open %v, by %q, settled_of %q", open, by, of)
	}
	if e := lastChain(h, it); e.Kind != ChainSelfReplied || e.Text != "你在Example里点了表情确认" || e.Detail != "已确认" {
		t.Fatalf("chain %+v", e)
	}
	if in := m.asked(); len(in) != 1 || !strings.Contains(in[0], "我：（给 m1 点了表情「OK」）") {
		t.Fatalf("settle input %q", in)
	}

	// A newer request after the acknowledged one surfaces as its own item.
	lark.things = []connector.InboxThing{evidenceAsk(time.Now(), "2", "还有一件事")}
	collectAndAdmit(h)
	if next := openOwnerItem(h); next == nil || next == it {
		t.Fatalf("a newer request did not surface: %+v", next)
	}
}

// A reaction to a request that needs more than an acknowledgment leaves it open and is not asked about again; a
// reaction taken off clears the evidence.
func TestOwnerReactionToARealRequestStaysOpen(t *testing.T) {
	h, lark, m, it, at := ownerHub(t, `{"state":"open","reason":"还要初稿"}`)
	lark.things = []connector.InboxThing{reacted(at, "THUMBSUP")}
	collectAndAdmit(h)
	h.settleAndWait()
	h.Service.inbox.mu.Lock()
	h.Service.inbox.settleAsked = map[string]time.Time{}
	h.Service.inbox.mu.Unlock()
	h.settleAndWait()
	h.Service.inbox.mu.Lock()
	open, g := it.open(), currentSuggestion(it)
	h.Service.inbox.mu.Unlock()
	if !open || g != nil || len(m.asked()) != 1 {
		t.Fatalf("open %v, suggestion %+v, asks %d", open, g, len(m.asked()))
	}
	lark.things = []connector.InboxThing{evidenceAsk(at, "1", "初稿什么时候好？")}
	collectAndAdmit(h)
	h.Service.inbox.mu.Lock()
	kept := it.OwnerResponse
	h.Service.inbox.mu.Unlock()
	if kept != nil {
		t.Fatalf("a reaction taken off is still evidence: %+v", kept)
	}
}

// A connector that reports no evidence, and an item that is not Needs you, keep the old filing on "replied".
func TestOwnerReplyWithoutEvidenceFilesAsBefore(t *testing.T) {
	h, lark, m, it, at := ownerHub(t, `{"state":"open"}`)
	done := replied(at, "", "")
	done.OwnerResponse = nil
	lark.things = []connector.InboxThing{done}
	collectAndAdmit(h)
	h.Service.inbox.mu.Lock()
	open, by := it.open(), it.DoneBy
	h.Service.inbox.mu.Unlock()
	if open || by != "replied" || len(m.asked()) != 0 {
		t.Fatalf("open %v, by %q, asks %d", open, by, len(m.asked()))
	}

	h2, lark2, m2, it2, at2 := ownerHub(t, `{"state":"open"}`)
	h2.Service.inbox.mu.Lock()
	it2.Tier = TierFYI
	h2.Service.inbox.mu.Unlock()
	lark2.things = []connector.InboxThing{replied(at2, "好的", "2")}
	collectAndAdmit(h2)
	h2.Service.inbox.mu.Lock()
	open = it2.open()
	h2.Service.inbox.mu.Unlock()
	if open || len(m2.asked()) != 0 {
		t.Fatalf("an FYI item waited for judgment: open %v, asks %d", open, len(m2.asked()))
	}
}

// What the settle model reads of a reaction, in each language (testdata/prompts/inbox_settled.reaction.*.golden).
func TestGoldenInboxSettledReaction(t *testing.T) {
	for _, lang := range []string{"", "English", "日本語"} {
		name := "inbox_settled.reaction.user"
		switch lang {
		case "English":
			name += ".en"
		case "日本語":
			name += ".ja"
		}
		golden(t, name, prompts.RenderInboxSettledInput(prompts.InboxSettledInput{Language: lang, Title: "示例：请确认", Summary: "丙请你确认收到",
			Context: "[11-10 09:05] 丙：收到请回复 (id=m1051)",
			Later: []prompts.InboxSettledLine{{At: "11-10 09:20", Mine: true, Reaction: "OK", ReplyTo: "m1051"},
				{Mine: true, Text: "明天发你"}}}))
	}
}

// An open Needs you item with a waiting reply draft (unread or already read) defers a reported owner reply for
// semantic judgment: replied clears the draft, closes handling and delivers NoteClosed via tellSoon, records
// self_replied and files done_by=replied; over files done_by=manager; open files it as replied all the same and does not
// re-ask for the same position; reopening with a fresh draft does not re-file on SettledOf. The draft itself is
// withdrawn as soon as the reply is kept (TestOwnerReplyWithdrawsTheWaitingDraft).
func TestOwnerReplyWithReplyDraftJudgesAndClearsDraft(t *testing.T) {
	for _, read := range []bool{false, true} {
		name := "replied clears draft and reopen stays open"
		if read {
			name = "read item replied clears draft and delivers NoteClosed"
		}
		t.Run(name, func(t *testing.T) {
			h, lark, m, it, at := ownerHub(t, `{"state":"replied","reason":"已答复"}`)
			h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = true })
			h.f.setSessions("server", proto.Session{SessionID: "s1", Status: proto.StatusIdle})
			h.Service.inbox.mu.Lock()
			it.Read = read
			attachReplyDraft(it, "twin")
			h.Service.inbox.mu.Unlock()

			lark.things = []connector.InboxThing{replied(at, "下午三点给你", "2")}
			collectAndAdmit(h)
			h.Service.inbox.mu.Lock()
			stillOpen, kept := it.open(), it.OwnerResponse != nil
			h.Service.inbox.mu.Unlock()
			if !stillOpen || !kept {
				t.Fatalf("item with reply draft skipped semantic deferral: open=%v kept=%v", stillOpen, kept)
			}

			h.settleAndWait()
			h.Service.deliverNotes(context.Background(), it)

			h.Service.inbox.mu.Lock()
			open, doneBy, settledOf := it.open(), it.DoneBy, it.SettledOf
			sug, draft, instr := currentSuggestion(it), it.Agent.Draft, it.ReplyInstruction
			listed := it.listed()
			h.Service.inbox.mu.Unlock()
			if open || doneBy != "replied" || settledOf != "2" || listed.DoneBy != "source_replied" {
				t.Fatalf("open=%v doneBy=%q listedDoneBy=%q settledOf=%q", open, doneBy, listed.DoneBy, settledOf)
			}
			if sug != nil || listed.Suggestion != nil || draft != "" || instr != nil {
				t.Fatalf("stale draft remained: sug=%+v listed=%+v draft=%q instr=%+v", sug, listed.Suggestion, draft, instr)
			}
			wantPrompt := "s1: " + inboxProcessingPrompt("", renderNote(inboxNote{Name: prompts.NoteClosed, Text: "self_replied"}, h.Service.owner(context.Background())))
			if sent := h.f.sentToAgents(); len(sent) != 1 || sent[0] != wantPrompt {
				t.Fatalf("tellSoon NoteClosed deliveries=%q, want [%q]", sent, wantPrompt)
			}
			if e := lastChain(h, it); e.Kind != ChainSelfReplied || e.Detail != "已答复" {
				t.Fatalf("chain %+v", e)
			}

			// Reopen by hand and attach a fresh reply draft: repeating position "2" must not re-file or re-judge it.
			if code, _ := inboxCall(t, h.routes(), "POST", "/api/v1/inbox/"+it.ID+"/done", `{"done":false}`); code != 200 {
				t.Fatal(code)
			}
			h.Service.inbox.mu.Lock()
			it.SuggestSeq++
			it.Suggestion = &InboxSuggestion{Version: it.SuggestSeq, Kind: SuggestReply, Text: "示例：重开后的回复草稿"}
			h.Service.inbox.mu.Unlock()

			collectAndAdmit(h)
			h.Service.inbox.mu.Lock()
			h.Service.inbox.settleAsked = map[string]time.Time{}
			h.Service.inbox.mu.Unlock()
			h.settleAndWait()
			h.Service.inbox.mu.Lock()
			open, sug = it.open(), currentSuggestion(it)
			h.Service.inbox.mu.Unlock()
			if !open || sug == nil || sug.Text != "示例：重开后的回复草稿" || len(m.asked()) != 1 {
				t.Fatalf("reopened item re-filed/re-judged: open=%v sug=%+v asks=%d", open, sug, len(m.asked()))
			}
		})
	}

	t.Run("over clears draft and files as manager", func(t *testing.T) {
		h, lark, _, it, at := ownerHub(t, `{"state":"over","reason":"已取消"}`)
		h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = true })
		h.f.setSessions("server", proto.Session{SessionID: "s1", Status: proto.StatusIdle})
		h.Service.inbox.mu.Lock()
		attachReplyDraft(it, "twin")
		h.Service.inbox.mu.Unlock()

		lark.things = []connector.InboxThing{replied(at, "不用了", "2")}
		collectAndAdmit(h)
		h.settleAndWait()
		h.Service.deliverNotes(context.Background(), it)
		h.Service.inbox.mu.Lock()
		open, doneBy, sug, draft := it.open(), it.DoneBy, currentSuggestion(it), it.Agent.Draft
		h.Service.inbox.mu.Unlock()
		if open || doneBy != doneByManager || sug != nil || draft != "" {
			t.Fatalf("open=%v doneBy=%q sug=%+v draft=%q", open, doneBy, sug, draft)
		}
		wantPrompt := "s1: " + inboxProcessingPrompt("", renderNote(inboxNote{Name: prompts.NoteClosed, Text: "read"}, h.Service.owner(context.Background())))
		if sent := h.f.sentToAgents(); len(sent) != 1 || sent[0] != wantPrompt {
			t.Fatalf("tellSoon NoteClosed deliveries=%q, want [%q]", sent, wantPrompt)
		}
		if e := lastChain(h, it); e.Kind != ChainDone || e.By != doneByManager {
			t.Fatalf("chain %+v", e)
		}
	})

	// The model answers "open" when the other side still waits and when it cannot tell. The owner's own words in the
	// item's thread file it all the same: it used to stay in "Needs you" with its draft, to be filed by hand.
	t.Run("open verdict files on the reply without repeat calls", func(t *testing.T) {
		h, lark, m, it, at := ownerHub(t, `{"state":"open","reason":"还在确认"}`)
		h.Service.inbox.mu.Lock()
		attachReplyDraft(it, "twin")
		h.Service.inbox.mu.Unlock()

		lark.things = []connector.InboxThing{replied(at, "我看一下", "2")}
		collectAndAdmit(h)
		h.settleAndWait()
		if filed := chainOfKind(h, it, ChainSelfReplied); len(filed) != 1 || filed[0].Text != "你在Example里回复了" || filed[0].Detail != "" {
			t.Fatalf("want one filing entry, without a reason the model did not give for it: %+v", filed)
		}
		collectAndAdmit(h)
		h.Service.inbox.mu.Lock()
		h.Service.inbox.settleAsked = map[string]time.Time{}
		h.Service.inbox.mu.Unlock()
		h.settleAndWait()

		h.Service.inbox.mu.Lock()
		open, by, of, sug := it.open(), it.DoneBy, it.SettledOf, currentSuggestion(it)
		h.Service.inbox.mu.Unlock()
		if open || by != "replied" || of != "2" || sug != nil || len(m.asked()) != 1 {
			t.Fatalf("open=%v by=%q settled_of=%q sug=%+v asks=%d", open, by, of, sug, len(m.asked()))
		}
	})
}

// A committed reply on an item with a waiting reply draft (twin, legacy, or failed-attempt) replaces that draft with a
// follow-up SuggestTodo and stays idempotent across repeat collects, settle passes, and manual dismissal.
func TestOwnerReplyWithReplyDraftCommittedReplacesWithTodoIdempotently(t *testing.T) {
	for _, draftMode := range []string{"twin", "legacy", "failed_attempt"} {
		t.Run(draftMode, func(t *testing.T) {
			h, lark, m, it, at := ownerHub(t, `{"state":"committed","reason":"答应明天","todo":"明天把初稿发给 Alice"}`)
			h.Service.inbox.mu.Lock()
			attachReplyDraft(it, draftMode)
			prevVer := currentSuggestion(it).Version
			h.Service.inbox.mu.Unlock()

			lark.things = []connector.InboxThing{replied(at, "明天发你", "2")}
			collectAndAdmit(h)
			h.settleAndWait()

			h.Service.inbox.mu.Lock()
			open, g := it.open(), currentSuggestion(it)
			draft := ""
			if it.Agent != nil {
				draft = it.Agent.Draft
			}
			instr := it.ReplyInstruction
			h.Service.inbox.mu.Unlock()
			if !open || g == nil || g.Kind != SuggestTodo || g.Text != "明天把初稿发给 Alice" || g.Version <= prevVer {
				t.Fatalf("open=%v sug=%+v prevVer=%d", open, g, prevVer)
			}
			if draft != "" || instr != nil {
				t.Fatalf("stale draft remnants: draft=%q instr=%+v", draft, instr)
			}

			// Repeat collect + settle pass while SuggestTodo is waiting: no re-ask, SuggestTodo untouched.
			collectAndAdmit(h)
			h.Service.inbox.mu.Lock()
			h.Service.inbox.settleAsked = map[string]time.Time{}
			h.Service.inbox.mu.Unlock()
			h.settleAndWait()
			h.Service.inbox.mu.Lock()
			g2, open2 := currentSuggestion(it), it.open()
			h.Service.inbox.mu.Unlock()
			if !open2 || g2 == nil || g2.Kind != SuggestTodo || g2.Version != g.Version || len(m.asked()) != 1 {
				t.Fatalf("repeat changed committed todo: open=%v sug=%+v asks=%d", open2, g2, len(m.asked()))
			}

			// Dismiss the SuggestTodo manually; repeating the same reply position must not re-ask or re-offer.
			h.Service.inbox.mu.Lock()
			it.Suggestion = nil
			h.Service.inbox.settleAsked = map[string]time.Time{}
			h.Service.inbox.mu.Unlock()
			collectAndAdmit(h)
			h.settleAndWait()
			h.Service.inbox.mu.Lock()
			g3, open3 := currentSuggestion(it), it.open()
			h.Service.inbox.mu.Unlock()
			if !open3 || g3 != nil || len(m.asked()) != 1 {
				t.Fatalf("dismissed committed todo re-triggered: open=%v sug=%+v asks=%d", open3, g3, len(m.asked()))
			}

			// A newer reply at position "3" IS judged and can settle the item.
			m.set(`{"state":"replied","reason":"已发"}`)
			lark.things = []connector.InboxThing{replied(at, "已经发你了", "3")}
			collectAndAdmit(h)
			h.settleAndWait()
			h.Service.inbox.mu.Lock()
			open4, of4 := it.open(), it.SettledOf
			h.Service.inbox.mu.Unlock()
			if open4 || of4 != "3" || len(m.asked()) != 2 {
				t.Fatalf("newer reply not judged: open=%v settled_of=%q asks=%d", open4, of4, len(m.asked()))
			}
		})
	}
}

// An owner reaction on an item with a waiting reply draft (unread or already read) is judged instead of silently dropped.
func TestOwnerReactionWithReplyDraftIsJudged(t *testing.T) {
	for _, read := range []bool{false, true} {
		name := "acknowledgment clears draft and files"
		if read {
			name = "read item acknowledgment clears draft and delivers NoteClosed"
		}
		t.Run(name, func(t *testing.T) {
			h, lark, m, it, at := ownerHub(t, `{"state":"replied","reason":"已确认"}`)
			h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = true })
			h.f.setSessions("server", proto.Session{SessionID: "s1", Status: proto.StatusIdle})
			h.Service.inbox.mu.Lock()
			it.Read = read
			attachReplyDraft(it, "twin")
			h.Service.inbox.mu.Unlock()

			lark.things = []connector.InboxThing{reacted(at, "OK")}
			collectAndAdmit(h)
			h.settleAndWait()
			h.Service.deliverNotes(context.Background(), it)

			h.Service.inbox.mu.Lock()
			open, by, of := it.open(), it.DoneBy, it.SettledOf
			sug, draft := currentSuggestion(it), it.Agent.Draft
			h.Service.inbox.mu.Unlock()
			if open || by != "replied" || of != "reaction:m1:OK" || sug != nil || draft != "" {
				t.Fatalf("open=%v by=%q of=%q sug=%+v draft=%q", open, by, of, sug, draft)
			}
			wantPrompt := "s1: " + inboxProcessingPrompt("", renderNote(inboxNote{Name: prompts.NoteClosed, Text: "self_replied"}, h.Service.owner(context.Background())))
			if sent := h.f.sentToAgents(); len(sent) != 1 || sent[0] != wantPrompt {
				t.Fatalf("tellSoon NoteClosed deliveries=%q, want [%q]", sent, wantPrompt)
			}
			if e := lastChain(h, it); e.Kind != ChainSelfReplied || e.Text != "你在Example里点了表情确认" {
				t.Fatalf("chain %+v", e)
			}
			if len(m.asked()) != 1 {
				t.Fatalf("asks=%d, want 1", len(m.asked()))
			}
		})
	}

	t.Run("open verdict keeps reply draft", func(t *testing.T) {
		h, lark, m, it, at := ownerHub(t, `{"state":"open","reason":"还需要发初稿"}`)
		h.Service.inbox.mu.Lock()
		attachReplyDraft(it, "twin")
		h.Service.inbox.mu.Unlock()

		lark.things = []connector.InboxThing{reacted(at, "THUMBSUP")}
		collectAndAdmit(h)
		h.settleAndWait()
		h.Service.inbox.mu.Lock()
		h.Service.inbox.settleAsked = map[string]time.Time{}
		h.Service.inbox.mu.Unlock()
		h.settleAndWait()

		h.Service.inbox.mu.Lock()
		open, sug := it.open(), currentSuggestion(it)
		h.Service.inbox.mu.Unlock()
		if !open || sug == nil || sug.Kind != SuggestReply || sug.Version != 2 || len(m.asked()) != 1 {
			t.Fatalf("open=%v sug=%+v asks=%d", open, sug, len(m.asked()))
		}
	})
}

// Existing SuggestTodo and in-flight/uncertain reply attempts are never overwritten or cleared by owner responses;
// non-reply suggestions (SuggestAgent, SuggestHandoff, SuggestConclusion, Handback) are never judged as reply drafts.
func TestOwnerResponseProtectsSuggestTodoAndNonReplySuggestions(t *testing.T) {
	t.Run("existing SuggestTodo survives DoneReplied and reaction", func(t *testing.T) {
		h, lark, m, it, at := ownerHub(t, `{"state":"committed","reason":"答应","todo":"新待办"}`)
		h.Service.inbox.mu.Lock()
		it.SuggestSeq = 1
		it.Suggestion = &InboxSuggestion{Version: 1, Kind: SuggestTodo, Text: "示例：已有跟进待办"}
		h.Service.inbox.mu.Unlock()

		lark.things = []connector.InboxThing{replied(at, "明天发你", "2")}
		collectAndAdmit(h)
		h.settleAndWait()

		h.Service.inbox.mu.Lock()
		open, sug := it.open(), currentSuggestion(it)
		h.Service.inbox.mu.Unlock()
		if !open || sug == nil || sug.Kind != SuggestTodo || sug.Text != "示例：已有跟进待办" || sug.Version != 1 {
			t.Fatalf("existing SuggestTodo mutated/cleared on reply: open=%v sug=%+v", open, sug)
		}
		if len(m.asked()) != 0 {
			t.Fatalf("asks=%d, want 0", len(m.asked()))
		}

		lark.things = []connector.InboxThing{reacted(at, "OK")}
		collectAndAdmit(h)
		h.settleAndWait()
		h.Service.inbox.mu.Lock()
		open, sug = it.open(), currentSuggestion(it)
		h.Service.inbox.mu.Unlock()
		if !open || sug == nil || sug.Kind != SuggestTodo || sug.Text != "示例：已有跟进待办" || len(m.asked()) != 0 {
			t.Fatalf("existing SuggestTodo mutated/cleared on reaction: open=%v sug=%+v asks=%d", open, sug, len(m.asked()))
		}
	})

	for _, status := range []string{suggestionSending, suggestionUnknown} {
		t.Run("active reply attempt "+status+" not filed or judged", func(t *testing.T) {
			h, lark, m, it, at := ownerHub(t, `{"state":"replied","reason":"已回复"}`)
			h.Service.inbox.mu.Lock()
			attachReplyDraft(it, "twin")
			it.SuggestionAttempts = []*InboxSuggestionAttempt{{Version: 2, Status: status, active: status == suggestionSending, Text: "示例：发送中"}}
			h.Service.inbox.mu.Unlock()

			lark.things = []connector.InboxThing{replied(at, "示例：发送中", "2")}
			collectAndAdmit(h)
			h.settleAndWait()

			h.Service.inbox.mu.Lock()
			open, sug := it.open(), currentSuggestion(it)
			h.Service.inbox.mu.Unlock()
			if !open || sug == nil || sug.Kind != SuggestReply || sug.Version != 2 || len(m.asked()) != 0 {
				t.Fatalf("attempt %s disturbed: open=%v sug=%+v asks=%d", status, open, sug, len(m.asked()))
			}
		})
	}

	for _, tc := range []struct {
		name string
		sug  *InboxSuggestion
	}{
		{"SuggestAgent", &InboxSuggestion{Version: 1, Kind: SuggestAgent, Text: "示例：启动助手"}},
		{"SuggestHandoff", &InboxSuggestion{Version: 1, Kind: SuggestHandoff, Text: "示例：转交", MachineID: "m1", SessionID: "s2"}},
		{"SuggestConclusion", &InboxSuggestion{Version: 1, Kind: SuggestConclusion, Text: "示例：无需处理"}},
		{"SuggestReply handback", &InboxSuggestion{Version: 1, Kind: SuggestReply, Handback: true, Text: "示例：请确认方向"}},
	} {
		t.Run("DoneReplied and reaction protect "+tc.name, func(t *testing.T) {
			h, lark, m, it, at := ownerHub(t, `{"state":"replied","reason":"已确认"}`)
			h.Service.inbox.mu.Lock()
			it.SuggestSeq = tc.sug.Version
			it.Suggestion = tc.sug
			h.Service.inbox.mu.Unlock()

			lark.things = []connector.InboxThing{replied(at, "示例：回复", "2")}
			collectAndAdmit(h)
			h.settleAndWait()
			h.Service.inbox.mu.Lock()
			open, sug, ev := it.open(), currentSuggestion(it), it.OwnerResponse
			h.Service.inbox.mu.Unlock()
			if !open || sug == nil || sug.Kind != tc.sug.Kind || sug.Handback != tc.sug.Handback || ev != nil || len(m.asked()) != 0 {
				t.Fatalf("%s disturbed by DoneReplied: open=%v sug=%+v ev=%+v asks=%d", tc.name, open, sug, ev, len(m.asked()))
			}

			lark.things = []connector.InboxThing{reacted(at, "OK")}
			collectAndAdmit(h)
			h.settleAndWait()

			h.Service.inbox.mu.Lock()
			open, sug = it.open(), currentSuggestion(it)
			h.Service.inbox.mu.Unlock()
			if !open || sug == nil || sug.Kind != tc.sug.Kind || sug.Handback != tc.sug.Handback || len(m.asked()) != 0 {
				t.Fatalf("%s disturbed by reaction: open=%v sug=%+v asks=%d", tc.name, open, sug, len(m.asked()))
			}
		})
	}
}

// Rejecting SuggestTodo or rejecting/instructing SuggestReply via the real HTTP /suggestion endpoint moves handling to
// HandlingLooking; subsequent polls repeating the same DoneReplied position must NOT fall through to settleThing and
// forcibly file the item or kill the active processing conversation.
func TestOwnerReplyRealSuggestionRejectAndInstructNotFiledByRepeat(t *testing.T) {
	t.Run("reject SuggestTodo via HTTP keeps item open in HandlingLooking", func(t *testing.T) {
		h, lark, m, it, at := ownerHub(t, `{"state":"committed","reason":"答应明天","todo":"明天把初稿发给 Alice"}`)
		h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = true })
		h.Service.inbox.mu.Lock()
		attachReplyDraft(it, "twin")
		h.Service.inbox.mu.Unlock()

		lark.things = []connector.InboxThing{replied(at, "明天发你", "2")}
		collectAndAdmit(h)
		h.settleAndWait()

		code, out := suggestionCall(t, h, it.ID, `{"version":3,"action":"reject"}`)
		if code != http.StatusOK {
			t.Fatalf("reject SuggestTodo failed: code=%d out=%+v", code, out)
		}
		h.Service.inbox.mu.Lock()
		stateBefore := it.Handling.State
		h.Service.inbox.mu.Unlock()
		if stateBefore != HandlingLooking {
			t.Fatalf("expected HandlingLooking after reject, got %q", stateBefore)
		}

		// Repeating the same DoneReplied report while the rejection turn is running must NOT file the item.
		collectAndAdmit(h)
		h.Service.inbox.mu.Lock()
		h.Service.inbox.settleAsked = map[string]time.Time{}
		h.Service.inbox.mu.Unlock()
		h.settleAndWait()

		h.Service.inbox.mu.Lock()
		open, stateAfter := it.open(), it.Handling.State
		h.Service.inbox.mu.Unlock()
		if !open || stateAfter != HandlingLooking || len(m.asked()) != 1 {
			t.Fatalf("repeat DoneReplied filed rejected SuggestTodo: open=%v state=%q asks=%d", open, stateAfter, len(m.asked()))
		}

		// A brand-new reply position while HandlingLooking is still active must also NOT file via settleThing:
		// it queues the new evidence until handling converges, then settleInbox judges it immediately.
		m.set(`{"state":"replied","reason":"已发"}`)
		lark.things = []connector.InboxThing{replied(at, "已经发你了", "3")}
		collectAndAdmit(h)
		h.settleAndWait()
		h.Service.inbox.mu.Lock()
		openNew, stateNew, evNew := it.open(), it.Handling.State, it.OwnerResponse
		h.Service.inbox.mu.Unlock()
		if !openNew || stateNew != HandlingLooking || evNew == nil || evNew.Position != "3" || len(m.asked()) != 1 {
			t.Fatalf("new DoneReplied during HandlingLooking broke turn: open=%v state=%q ev=%+v asks=%d", openNew, stateNew, evNew, len(m.asked()))
		}

		h.Service.inbox.mu.Lock()
		it.Handling.State = HandlingDone
		it.Agent.State = AgentDrafted
		it.Agent.Wake, it.Agent.WakeSlot, it.Agent.DeferredAt = false, false, nil
		it.SuggestSeq++
		it.Suggestion = &InboxSuggestion{Version: it.SuggestSeq, Kind: SuggestReply, Text: "示例：重写后新草稿"}
		h.Service.inbox.mu.Unlock()
		h.settleAndWait()
		h.Service.inbox.mu.Lock()
		openDone, byDone, ofDone, sugDone := it.open(), it.DoneBy, it.SettledOf, currentSuggestion(it)
		h.Service.inbox.mu.Unlock()
		if openDone || byDone != "replied" || ofDone != "3" || sugDone != nil || len(m.asked()) != 2 {
			t.Fatalf("new DoneReplied not judged after convergence: open=%v by=%q of=%q sug=%+v asks=%d", openDone, byDone, ofDone, sugDone, len(m.asked()))
		}
	})

	for _, tc := range []struct {
		name           string
		body           string
		wantReplyInstr bool
	}{
		{"reject SuggestReply via HTTP", `{"version":2,"action":"reject"}`, false},
		{"instruct SuggestReply via HTTP", `{"version":2,"action":"instruct","text":"示例：简短一点"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A reply the model gave no usable verdict on stays on the item, unjudged; the draft handed in after it
			// (the one a conversation may write again once its first was refused) is the owner's to reject or instruct.
			h, lark, m, it, at := ownerHub(t, `{"state":"later"}`)
			h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = true })

			lark.things = []connector.InboxThing{replied(at, "收到我先看下", "2")}
			collectAndAdmit(h)
			h.settleAndWait()
			h.Service.inbox.mu.Lock()
			attachReplyDraft(it, "twin")
			h.Service.inbox.mu.Unlock()

			code, out := suggestionCall(t, h, it.ID, tc.body)
			if code != http.StatusOK {
				t.Fatalf("suggestion %s failed: code=%d out=%+v", tc.name, code, out)
			}

			// Repeat collect while the rejection / rewrite turn runs: must NOT fall through to settleThing.
			collectAndAdmit(h)
			h.Service.inbox.mu.Lock()
			h.Service.inbox.settleAsked = map[string]time.Time{}
			h.Service.inbox.mu.Unlock()
			h.settleAndWait()

			h.Service.inbox.mu.Lock()
			open, state, instr := it.open(), it.Handling.State, it.ReplyInstruction
			h.Service.inbox.mu.Unlock()
			if !open || state != HandlingLooking || (instr != nil) != tc.wantReplyInstr || len(m.asked()) != 1 {
				t.Fatalf("repeat DoneReplied broke %s: open=%v state=%q instr=%+v asks=%d", tc.name, open, state, instr, len(m.asked()))
			}

			// A brand-new reply position arriving during the active rejection/rewrite turn must keep HandlingLooking
			// alive, record position "3", and judge once handling converges back to HandlingDone.
			m.set(`{"state":"replied","reason":"已发"}`)
			lark.things = []connector.InboxThing{replied(at, "已经发你了", "3")}
			collectAndAdmit(h)
			h.settleAndWait()
			h.Service.inbox.mu.Lock()
			openNew, stateNew, evNew := it.open(), it.Handling.State, it.OwnerResponse
			h.Service.inbox.mu.Unlock()
			if !openNew || stateNew != HandlingLooking || evNew == nil || evNew.Position != "3" || len(m.asked()) != 1 {
				t.Fatalf("new DoneReplied during %s broke turn: open=%v state=%q ev=%+v asks=%d", tc.name, openNew, stateNew, evNew, len(m.asked()))
			}

			h.Service.inbox.mu.Lock()
			it.Handling.State = HandlingDone
			it.Agent.State = AgentDrafted
			it.Agent.Wake, it.Agent.WakeSlot, it.Agent.DeferredAt = false, false, nil
			it.SuggestSeq++
			it.Suggestion = &InboxSuggestion{Version: it.SuggestSeq, Kind: SuggestReply, Text: "示例：重写后新草稿"}
			h.Service.inbox.mu.Unlock()
			h.settleAndWait()
			h.Service.inbox.mu.Lock()
			openDone, byDone, ofDone, sugDone := it.open(), it.DoneBy, it.SettledOf, currentSuggestion(it)
			h.Service.inbox.mu.Unlock()
			if openDone || byDone != "replied" || ofDone != "3" || sugDone != nil || len(m.asked()) != 2 {
				t.Fatalf("new DoneReplied after %s not judged on convergence: open=%v by=%q of=%q sug=%+v asks=%d", tc.name, openDone, byDone, ofDone, sugDone, len(m.asked()))
			}
		})
	}
}

// Across every active conversationHandles state, an incoming DoneReplied with a new OwnerResponse position never falls
// through to settleThing or invokes the model while active; savingRetry avoids mutating open at all, while all other
// active states keep the evidence so settleInbox judges it as soon as handling converges.
func TestOwnerReplyConversationHandlesDefersAndJudgesAfterConvergence(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		name        string
		savingRetry bool
		setup       func(*InboxItem)
		converge    func(*InboxItem)
	}{
		{
			name:     "HandlingLooking",
			setup:    func(it *InboxItem) { attachReplyDraft(it, "twin"); it.Handling.State = HandlingLooking },
			converge: func(it *InboxItem) { it.Handling.State = HandlingDone },
		},
		{
			name:     "HandlingAgent",
			setup:    func(it *InboxItem) { attachReplyDraft(it, "twin"); it.Handling.State = HandlingAgent },
			converge: func(it *InboxItem) { it.Handling.State = HandlingDone },
		},
		{
			name:     "HandlingWaiting",
			setup:    func(it *InboxItem) { attachReplyDraft(it, "twin"); it.Handling.State = HandlingWaiting },
			converge: func(it *InboxItem) { it.Handling.State = HandlingDone },
		},
		{
			name:     "AgentQueued_no_Handling",
			setup:    func(it *InboxItem) { it.Handling = nil; it.Agent = &InboxAgent{State: AgentQueued} },
			converge: func(it *InboxItem) { it.Agent.State = AgentSkipped },
		},
		{
			name:     "AgentRunning_no_Handling",
			setup:    func(it *InboxItem) { it.Handling = nil; it.Agent = &InboxAgent{State: AgentRunning} },
			converge: func(it *InboxItem) { it.Agent.State = AgentSkipped },
		},
		{
			name:     "Wake",
			setup:    func(it *InboxItem) { attachReplyDraft(it, "twin"); it.Agent.Wake = true },
			converge: func(it *InboxItem) { it.Agent.Wake = false },
		},
		{
			name:     "DeferredAt",
			setup:    func(it *InboxItem) { attachReplyDraft(it, "twin"); it.Agent.DeferredAt = &now },
			converge: func(it *InboxItem) { it.Agent.DeferredAt = nil },
		},
		{
			name:     "WakeSlot",
			setup:    func(it *InboxItem) { attachReplyDraft(it, "twin"); it.Agent.WakeSlot = true },
			converge: func(it *InboxItem) { it.Agent.WakeSlot = false },
		},
		{
			name:        "savingRetry",
			savingRetry: true,
			setup:       func(it *InboxItem) { attachReplyDraft(it, "twin"); it.Agent.savingRetry = true },
			converge:    func(it *InboxItem) { it.Agent.savingRetry = false },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, lark, m, it, at := ownerHub(t, `{"state":"replied","reason":"已答复"}`)
			holdHandPass(t, h)
			h.Service.inbox.mu.Lock()
			tc.setup(it)
			h.Service.inbox.mu.Unlock()

			lark.things = []connector.InboxThing{replied(at, "下午三点给你", "2")}
			collectAndAdmit(h)
			h.settleAndWait()

			h.Service.inbox.mu.Lock()
			openActive, evActive := it.open(), it.OwnerResponse
			h.Service.inbox.mu.Unlock()
			if !openActive || len(m.asked()) != 0 {
				t.Fatalf("active %s penetrated settleThing or called model: open=%v asks=%d", tc.name, openActive, len(m.asked()))
			}
			if tc.savingRetry {
				if evActive != nil {
					t.Fatalf("savingRetry mutated OwnerResponse: %+v", evActive)
				}
			} else if evActive == nil || evActive.Position != "2" {
				t.Fatalf("active %s did not keep OwnerResponse: %+v", tc.name, evActive)
			}

			// Once handling converges, settleInbox judges the reply (after next collect for savingRetry).
			h.Service.inbox.mu.Lock()
			tc.converge(it)
			h.Service.inbox.mu.Unlock()
			if tc.savingRetry {
				collectAndAdmit(h)
			}
			h.settleAndWait()

			h.Service.inbox.mu.Lock()
			openDone, byDone, ofDone, sugDone := it.open(), it.DoneBy, it.SettledOf, currentSuggestion(it)
			h.Service.inbox.mu.Unlock()
			if openDone || byDone != "replied" || ofDone != "2" || sugDone != nil || len(m.asked()) != 1 {
				t.Fatalf("post-convergence %s failed to settle: open=%v by=%q of=%q sug=%+v asks=%d", tc.name, openDone, byDone, ofDone, sugDone, len(m.asked()))
			}
		})
	}
}

// Fail-closed on-demand publication tombstones (pending or failed) are never superseded or filed by owner responses;
// superseding a published on-demand draft records its text in RejectedReplyDrafts so reply policy never treats that
// text as an owner-authored direct send on /reply.
func TestOwnerResponseOnDemandDraftRejectedHistoryAndTombstones(t *testing.T) {
	for _, tc := range []struct {
		name    string
		pending bool
		failed  bool
	}{
		{"ReplyPublicationPending", true, false},
		{"ReplyPublicationFailed", false, true},
	} {
		t.Run(tc.name+" protected against reply and reaction", func(t *testing.T) {
			h, lark, m, it, at := ownerHub(t, `{"state":"replied","reason":"已回复"}`)
			h.Service.inbox.mu.Lock()
			it.SuggestSeq = 1
			it.Suggestion = &InboxSuggestion{
				Version: 1, Kind: SuggestReply, Text: "示例：未完成发布草稿", OnDemand: true,
				ReplyPublicationPending: tc.pending, ReplyPublicationFailed: tc.failed,
			}
			h.Service.inbox.mu.Unlock()

			lark.things = []connector.InboxThing{replied(at, "示例：回复", "2")}
			collectAndAdmit(h)
			h.settleAndWait()
			h.Service.inbox.mu.Lock()
			open, sug, ev := it.open(), currentSuggestion(it), it.OwnerResponse
			h.Service.inbox.mu.Unlock()
			if !open || sug == nil || sug.ReplyPublicationPending != tc.pending || sug.ReplyPublicationFailed != tc.failed || ev != nil || len(m.asked()) != 0 {
				t.Fatalf("tombstone %s breached by DoneReplied: open=%v sug=%+v ev=%+v asks=%d", tc.name, open, sug, ev, len(m.asked()))
			}

			lark.things = []connector.InboxThing{reacted(at, "OK")}
			collectAndAdmit(h)
			h.settleAndWait()
			h.Service.inbox.mu.Lock()
			open, sug = it.open(), currentSuggestion(it)
			h.Service.inbox.mu.Unlock()
			if !open || sug == nil || sug.ReplyPublicationPending != tc.pending || sug.ReplyPublicationFailed != tc.failed || len(m.asked()) != 0 {
				t.Fatalf("tombstone %s breached by reaction: open=%v sug=%+v asks=%d", tc.name, open, sug, len(m.asked()))
			}
		})
	}

	t.Run("superseded OnDemand draft is recorded and blocked on /reply policy", func(t *testing.T) {
		const generated = "Synthetic on-demand draft superseded by owner commitment"
		m, model := newOwnerModel(t, `{"state":"committed","reason":"答应明天","todo":"示例：明天发初稿"}`)
		lark := &extensionLark{}
		h, _ := admitHub(t, model, lark)
		at := time.Now().Add(-time.Minute)
		lark.things = []connector.InboxThing{larkDM("F1", "1", "1", 1, at, "初稿什么时候好？")}
		collectAndAdmit(h)
		waitTriage(h)
		it := larkItem(h, "F1")
		if it == nil {
			t.Fatal("missing migrated lark item")
		}
		h.setConfig(func(c *assistantwire.InboxConfig) { c.ReplyPolicy = legacyReplyPolicyTestConfig() })
		h.Service.inbox.mu.Lock()
		it.SuggestSeq = 1
		it.Suggestion = &InboxSuggestion{Version: 1, Kind: SuggestReply, Text: generated, OnDemand: true, At: at}
		h.Service.inbox.mu.Unlock()

		done := larkDM("F1", "1", "1", 1, at, "初稿什么时候好？")
		done.Done = connector.DoneReplied
		done.OwnerResponse = &connectorwire.OwnerResponse{Kind: connectorwire.OwnerResponseReply, Position: "2", Text: "明天发你", At: time.Now()}
		lark.things = []connector.InboxThing{done}
		collectAndAdmit(h)
		h.settleAndWait()

		h.Service.inbox.mu.Lock()
		g := currentSuggestion(it)
		rejectedLast, rejectedAll := it.RejectedReplyDraft, slices.Clone(it.RejectedReplyDrafts)
		// Clear the SuggestTodo and mark owner_only policy to verify direct /reply cannot bypass with the superseded model text.
		it.Suggestion = nil
		it.ReplyCategory, it.ReplyMode = "approval_permission", "owner_only"
		it.ReplyClassifiedOf, it.ReplyPolicyRev = replyPolicyContentVersion(it), "test-v1"
		it.ReplyReviewed = false
		h.Service.inbox.mu.Unlock()

		if g == nil || g.Kind != SuggestTodo || len(m.asked()) != 1 {
			t.Fatalf("expected committed SuggestTodo, got sug=%+v asks=%d", g, len(m.asked()))
		}
		if rejectedLast != generated || !slices.Contains(rejectedAll, generated) {
			t.Fatalf("superseded on-demand draft not remembered: last=%q all=%q", rejectedLast, rejectedAll)
		}

		code, out := inboxCall(t, h.routes(), http.MethodPost, "/api/v1/inbox/"+it.ID+"/reply", fmt.Sprintf(`{"text":%q}`, generated))
		if code == http.StatusOK || len(lark.got) != 0 {
			t.Fatalf("superseded on-demand text bypassed reply policy on /reply: code=%d out=%+v sends=%+v", code, out, lark.got)
		}
		const ownerText = "Distinct owner-authored reply after superseded draft"
		code, out = inboxCall(t, h.routes(), http.MethodPost, "/api/v1/inbox/"+it.ID+"/reply", fmt.Sprintf(`{"text":%q}`, ownerText))
		if code != http.StatusOK || len(lark.got) != 1 || lark.got[0].Text != ownerText {
			t.Fatalf("distinct owner text blocked: code=%d out=%+v sends=%+v", code, out, lark.got)
		}
	})
}

// If a fresh /draft replaces the suggestion version while judgeOwnerResponse waits on the model, the stale verdict is
// discarded, the newer draft stays intact, and settleAgain schedules re-evaluation on the next pass.
func TestOwnerResponseConcurrentDraftDuringJudgeDiscardsStaleVerdict(t *testing.T) {
	h, lark, m, it, at := ownerHub(t, `{"state":"replied","reason":"已答复"}`)
	h.Service.inbox.mu.Lock()
	attachReplyDraft(it, "twin")
	h.Service.inbox.mu.Unlock()

	lark.things = []connector.InboxThing{replied(at, "下午三点给你", "2")}
	collectAndAdmit(h)

	m.mu.Lock()
	m.during = func() {
		h.Service.inbox.mu.Lock()
		it.SuggestSeq = 3
		it.Suggestion = &InboxSuggestion{Version: 3, Kind: SuggestReply, Text: "示例：并发新草稿", At: time.Now().UTC()}
		h.Service.inbox.mu.Unlock()
	}
	m.mu.Unlock()

	h.settleAndWait()
	h.Service.inbox.mu.Lock()
	open1, sug1 := it.open(), currentSuggestion(it)
	_, stillAsked := h.Service.inbox.settleAsked[it.ID]
	h.Service.inbox.mu.Unlock()
	if !open1 || sug1 == nil || sug1.Version != 3 || sug1.Text != "示例：并发新草稿" || stillAsked {
		t.Fatalf("concurrent draft overwritten: open=%v sug=%+v stillAsked=%v", open1, sug1, stillAsked)
	}

	// Next pass runs immediately because settleAgain cleared settleAsked, and settles v3 cleanly.
	h.settleAndWait()
	h.Service.inbox.mu.Lock()
	open2, sug2 := it.open(), currentSuggestion(it)
	h.Service.inbox.mu.Unlock()
	if open2 || sug2 != nil || len(m.asked()) != 2 {
		t.Fatalf("next pass did not settle after race: open=%v sug=%+v asks=%d", open2, sug2, len(m.asked()))
	}
}

// Migrated sources (Extra != nil / applyMigrated) defer DoneReplied+OwnerResponse to judgeOwnerResponse, protect
// existing SuggestTodo from forcible settleThing filing, accept OwnerResponseReaction via takeOwnerResponse, and clean
// up replaceable SuggestReply drafts even on plain DoneReplied without OwnerResponse.
func TestMigratedLarkOwnerResponseAndSettleThingDraftCleanup(t *testing.T) {
	t.Run("migrated DoneReplied with OwnerResponse judges reply draft and protects SuggestTodo", func(t *testing.T) {
		m, model := newOwnerModel(t, `{"state":"committed","reason":"答应明天","todo":"示例：明天把初稿发给 Alice"}`)
		lark := &extensionLark{}
		h, _ := admitHub(t, model, lark)
		at := time.Now().Add(-time.Minute)
		lark.things = []connector.InboxThing{larkDM("M1", "1", "1", 1, at, "初稿什么时候好？")}
		collectAndAdmit(h)
		waitTriage(h)
		it := larkItem(h, "M1")
		if it == nil {
			t.Fatal("missing migrated item")
		}
		h.Service.inbox.mu.Lock()
		attachReplyDraft(it, "twin")
		h.Service.inbox.mu.Unlock()

		done := larkDM("M1", "1", "1", 1, at, "初稿什么时候好？")
		done.Done = connector.DoneReplied
		done.OwnerResponse = &connectorwire.OwnerResponse{Kind: connectorwire.OwnerResponseReply, Position: "2", Text: "明天发你", At: time.Now()}
		lark.things = []connector.InboxThing{done}
		collectAndAdmit(h)

		h.Service.inbox.mu.Lock()
		openAfterCollect, ev := it.open(), it.OwnerResponse
		h.Service.inbox.mu.Unlock()
		if !openAfterCollect || ev == nil || ev.Position != "2" {
			t.Fatalf("applyMigrated bypassed deferOwnerReply: open=%v ev=%+v", openAfterCollect, ev)
		}

		h.settleAndWait()
		h.Service.inbox.mu.Lock()
		openAfterJudge, g := it.open(), currentSuggestion(it)
		h.Service.inbox.mu.Unlock()
		if !openAfterJudge || g == nil || g.Kind != SuggestTodo || g.Version != 3 || len(m.asked()) != 1 {
			t.Fatalf("expected committed SuggestTodo v3, got open=%v sug=%+v asks=%d", openAfterJudge, g, len(m.asked()))
		}

		// Repeat migrated DoneReplied report with the same or even a newer position while SuggestTodo waits: must NOT file.
		collectAndAdmit(h)
		done2 := larkDM("M1", "1", "1", 1, at, "初稿什么时候好？")
		done2.Done = connector.DoneReplied
		done2.OwnerResponse = &connectorwire.OwnerResponse{Kind: connectorwire.OwnerResponseReply, Position: "3", Text: "明天上午", At: time.Now()}
		lark.things = []connector.InboxThing{done2}
		collectAndAdmit(h)
		h.settleAndWait()

		h.Service.inbox.mu.Lock()
		openStill, gStill := it.open(), currentSuggestion(it)
		h.Service.inbox.mu.Unlock()
		if !openStill || gStill == nil || gStill.Kind != SuggestTodo || gStill.Version != 3 || len(m.asked()) != 1 {
			t.Fatalf("applyMigrated filed past waiting SuggestTodo: open=%v sug=%+v asks=%d", openStill, gStill, len(m.asked()))
		}
	})

	t.Run("migrated item accepts OwnerResponseReaction via takeOwnerResponse", func(t *testing.T) {
		m, model := newOwnerModel(t, `{"state":"replied","reason":"已确认"}`)
		lark := &extensionLark{}
		h, _ := admitHub(t, model, lark)
		h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = true })
		h.f.setSessions("server", proto.Session{SessionID: "s1", Status: proto.StatusIdle})
		at := time.Now().Add(-time.Minute)
		lark.things = []connector.InboxThing{larkDM("M2", "1", "1", 1, at, "收到请确认")}
		collectAndAdmit(h)
		waitTriage(h)
		it := larkItem(h, "M2")
		if it == nil {
			t.Fatal("missing migrated item")
		}
		h.Service.inbox.mu.Lock()
		attachReplyDraft(it, "twin")
		h.Service.inbox.mu.Unlock()

		reactThing := larkDM("M2", "1", "1", 1, at, "收到请确认")
		reactThing.OwnerResponse = &connectorwire.OwnerResponse{Kind: connectorwire.OwnerResponseReaction, Position: "reaction:m1:OK", Reaction: "OK", At: time.Now()}
		lark.things = []connector.InboxThing{reactThing}
		collectAndAdmit(h)
		h.settleAndWait()
		h.Service.deliverNotes(context.Background(), it)

		h.Service.inbox.mu.Lock()
		open, by, of, sug, draft := it.open(), it.DoneBy, it.SettledOf, currentSuggestion(it), it.Agent.Draft
		h.Service.inbox.mu.Unlock()
		wantPrompt := "s1: " + inboxProcessingPrompt("", renderNote(inboxNote{Name: prompts.NoteClosed, Text: "self_replied"}, h.Service.owner(context.Background())))
		if sent := h.f.sentToAgents(); len(sent) != 1 || sent[0] != wantPrompt {
			t.Fatalf("migrated reaction NoteClosed deliveries=%q, want [%q]", sent, wantPrompt)
		}
		if open || by != "replied" || of != "reaction:m1:OK" || sug != nil || draft != "" || len(m.asked()) != 1 {
			t.Fatalf("migrated reaction failed: open=%v by=%q of=%q sug=%+v draft=%q asks=%d", open, by, of, sug, draft, len(m.asked()))
		}
	})

	t.Run("plain DoneReplied without OwnerResponse clears replaceable drafts via settleThing", func(t *testing.T) {
		for _, mode := range []string{"twin", "on_demand"} {
			t.Run(mode, func(t *testing.T) {
				_, model := newOwnerModel(t, `{"state":"open"}`)
				lark := &extensionLark{}
				h, _ := admitHub(t, model, lark)
				at := time.Now().Add(-time.Minute)
				lark.things = []connector.InboxThing{larkDM("M3", "1", "1", 1, at, "在吗")}
				collectAndAdmit(h)
				waitTriage(h)
				it := larkItem(h, "M3")
				h.Service.inbox.mu.Lock()
				attachReplyDraft(it, mode)
				h.Service.inbox.mu.Unlock()

				done := larkDM("M3", "1", "1", 1, at, "在吗")
				done.Done = connector.DoneReplied
				lark.things = []connector.InboxThing{done}
				collectAndAdmit(h)

				h.Service.inbox.mu.Lock()
				open, by, sug, instr := it.open(), it.DoneBy, currentSuggestion(it), it.ReplyInstruction
				draft := ""
				if it.Agent != nil {
					draft = it.Agent.Draft
				}
				rejected := it.RejectedReplyDraft
				h.Service.inbox.mu.Unlock()
				if open || by != "replied" || sug != nil || draft != "" || instr != nil {
					t.Fatalf("settleThing left ghost draft (%s): open=%v by=%q sug=%+v draft=%q instr=%+v", mode, open, by, sug, draft, instr)
				}
				if mode == "on_demand" && rejected != "示例：按需生成草稿" {
					t.Fatalf("settleThing did not remember superseded on-demand draft: %q", rejected)
				}
			})
		}
	})
}

// Negative guards on owner-response paths when a reply draft is present: ownSend, VisibilityExcluded,
// externallyRouted, inboxVisibilityModelAllowed=false, and active conversationHandles states.
func TestOwnerResponseNegativeGuardsWithReplyDraft(t *testing.T) {
	for _, tc := range []struct {
		name         string
		handling     string
		last         string
		pos          string
		wantOpen     bool
		wantDoneBy   string
		wantSugAlive bool
	}{
		{"ownSend t.Last empty stays open", HandlingDone, "", "101", true, "", true},
		{"ownSend t.Last matches open.Last stays open", HandlingDone, "100", "101", true, "", true},
		{"ownSend t.Last matches r.Position stays open", HandlingDone, "101", "101", true, "", true},
		{"newer inbound t.Last with external reply not swallowed (HandlingDone)", HandlingDone, "102", "103", false, "replied", false},
		{"newer inbound t.Last with external reply not swallowed (HandlingWaiting)", HandlingWaiting, "102", "103", false, "replied", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, lark, m, it, at := ownerHub(t, `{"state":"replied","reason":"已答复"}`)
			h.Service.inbox.mu.Lock()
			it.Last = "100"
			attachReplyDraft(it, "twin")
			it.Handling.State = tc.handling
			it.Agent.SentOf = "100"
			h.Service.inbox.mu.Unlock()

			rep := replied(at, "示例：回复文本", tc.pos)
			rep.Last = tc.last
			lark.things = []connector.InboxThing{rep}
			collectAndAdmit(h)
			h.settleAndWait()

			h.Service.inbox.mu.Lock()
			open, doneBy, sug, ev := it.open(), it.DoneBy, currentSuggestion(it), it.OwnerResponse
			h.Service.inbox.mu.Unlock()
			if open != tc.wantOpen || doneBy != tc.wantDoneBy || (sug != nil) != tc.wantSugAlive || ev != nil || len(m.asked()) != 0 {
				t.Fatalf("%s: open=%v doneBy=%q sug=%+v ev=%+v asks=%d", tc.name, open, doneBy, sug, ev, len(m.asked()))
			}
		})
	}

	t.Run("VisibilityExcluded blocks reaction judgment", func(t *testing.T) {
		h, lark, m, it, at := ownerHub(t, `{"state":"replied","reason":"已确认"}`)
		h.Service.inbox.mu.Lock()
		attachReplyDraft(it, "twin")
		it.VisibilityExcluded = true
		h.Service.inbox.mu.Unlock()

		lark.things = []connector.InboxThing{reacted(at, "OK")}
		collectAndAdmit(h)
		h.settleAndWait()

		h.Service.inbox.mu.Lock()
		open, sug := it.open(), currentSuggestion(it)
		h.Service.inbox.mu.Unlock()
		if !open || sug == nil || sug.Kind != SuggestReply || len(m.asked()) != 0 {
			t.Fatalf("VisibilityExcluded breached: open=%v sug=%+v asks=%d", open, sug, len(m.asked()))
		}
	})

	t.Run("externallyRouted blocks reaction judgment", func(t *testing.T) {
		h, lark, m, it, at := ownerHub(t, `{"state":"replied","reason":"已确认"}`)
		h.Service.inbox.mu.Lock()
		attachReplyDraft(it, "twin")
		it.ExternalRouteOf = it.Last
		h.Service.inbox.mu.Unlock()

		lark.things = []connector.InboxThing{reacted(at, "OK")}
		collectAndAdmit(h)
		h.settleAndWait()

		h.Service.inbox.mu.Lock()
		open, sug := it.open(), currentSuggestion(it)
		h.Service.inbox.mu.Unlock()
		if !open || sug == nil || sug.Kind != SuggestReply || len(m.asked()) != 0 {
			t.Fatalf("externallyRouted breached: open=%v sug=%+v asks=%d", open, sug, len(m.asked()))
		}
	})

	t.Run("dynamic visibility config fails closed before model", func(t *testing.T) {
		h, lark, m, it, at := ownerHub(t, `{"state":"replied","reason":"已答复"}`)
		h.Service.inbox.mu.Lock()
		attachReplyDraft(it, "twin")
		h.Service.inbox.mu.Unlock()

		lark.things = []connector.InboxThing{replied(at, "私密回复", "2")}
		collectAndAdmit(h)
		h.setConfig(func(cfg *assistantwire.InboxConfig) {
			cfg.Visibility = &assistantwire.InboxVisibilityConfig{Sources: []string{"example"}, DirectChats: true}
		})
		h.settleAndWait()

		h.Service.inbox.mu.Lock()
		open, excluded, sug := it.open(), it.VisibilityExcluded, currentSuggestion(it)
		h.Service.inbox.mu.Unlock()
		if !open || !excluded || sug == nil || sug.Kind != SuggestReply || len(m.asked()) != 0 {
			t.Fatalf("visibility fail-closed breached: open=%v excluded=%v sug=%+v asks=%d", open, excluded, sug, len(m.asked()))
		}
	})

	t.Run("visibility config error fails closed and retries next pass", func(t *testing.T) {
		h, lark, m, it, at := ownerHub(t, `{"state":"replied","reason":"已答复"}`)
		h.Service.inbox.mu.Lock()
		attachReplyDraft(it, "twin")
		h.Service.inbox.mu.Unlock()

		lark.things = []connector.InboxThing{replied(at, "下午三点给你", "2")}
		collectAndAdmit(h)

		h.in.mu.Lock()
		h.in.configErr = errors.New("config unavailable")
		h.in.mu.Unlock()
		h.settleAndWait()

		h.Service.inbox.mu.Lock()
		open, sug := it.open(), currentSuggestion(it)
		h.Service.inbox.mu.Unlock()
		if !open || sug == nil || sug.Kind != SuggestReply || len(m.asked()) != 0 {
			t.Fatalf("configErr did not fail closed: open=%v sug=%+v asks=%d", open, sug, len(m.asked()))
		}

		h.in.mu.Lock()
		h.in.configErr = nil
		h.in.mu.Unlock()
		h.settleAndWait()

		h.Service.inbox.mu.Lock()
		open, doneBy, sug := it.open(), it.DoneBy, currentSuggestion(it)
		h.Service.inbox.mu.Unlock()
		if open || doneBy != "replied" || sug != nil || len(m.asked()) != 1 {
			t.Fatalf("retry after config recovery failed: open=%v doneBy=%q sug=%+v asks=%d", open, doneBy, sug, len(m.asked()))
		}
	})

	t.Run("save failure rolls back reply draft replacement and retries next pass", func(t *testing.T) {
		h, lark, m, it, at := ownerHub(t, `{"state":"committed","reason":"答应明天","todo":"明天把初稿发给 Alice"}`)
		h.Service.inbox.mu.Lock()
		attachReplyDraft(it, "twin")
		h.Service.inbox.mu.Unlock()

		lark.things = []connector.InboxThing{replied(at, "明天发你", "2")}
		collectAndAdmit(h)

		inboxWriteFails(h.st, true)
		h.settleAndWait()

		h.Service.inbox.mu.Lock()
		open, sug := it.open(), currentSuggestion(it)
		h.Service.inbox.mu.Unlock()
		if !open || sug == nil || sug.Kind != SuggestReply || sug.Version != 2 {
			t.Fatalf("failed save did not roll back draft: open=%v sug=%+v", open, sug)
		}

		inboxWriteFails(h.st, false)
		h.settleAndWait()

		h.Service.inbox.mu.Lock()
		open, sug = it.open(), currentSuggestion(it)
		h.Service.inbox.mu.Unlock()
		if !open || sug == nil || sug.Kind != SuggestTodo || sug.Version != 3 || len(m.asked()) != 2 {
			t.Fatalf("retry after save recovery failed: open=%v sug=%+v asks=%d", open, sug, len(m.asked()))
		}
	})

	now := time.Now().UTC()
	for _, tc := range []struct {
		name  string
		setup func(*InboxItem)
	}{
		{"HandlingLooking", func(it *InboxItem) { attachReplyDraft(it, "twin"); it.Handling.State = HandlingLooking }},
		{"HandlingAgent", func(it *InboxItem) { attachReplyDraft(it, "twin"); it.Handling.State = HandlingAgent }},
		{"HandlingWaiting", func(it *InboxItem) { attachReplyDraft(it, "twin"); it.Handling.State = HandlingWaiting }},
		{"Wake", func(it *InboxItem) { attachReplyDraft(it, "twin"); it.Agent.Wake = true }},
		{"DeferredAt", func(it *InboxItem) { attachReplyDraft(it, "twin"); it.Agent.DeferredAt = &now }},
		{"WakeSlot", func(it *InboxItem) { attachReplyDraft(it, "twin"); it.Agent.WakeSlot = true }},
		{"savingRetry", func(it *InboxItem) { attachReplyDraft(it, "twin"); it.Agent.savingRetry = true }},
	} {
		t.Run("active conversationHandles "+tc.name+" blocks reaction judgment", func(t *testing.T) {
			h, lark, m, it, at := ownerHub(t, `{"state":"replied","reason":"已确认"}`)
			holdHandPass(t, h)
			h.Service.inbox.mu.Lock()
			tc.setup(it)
			h.Service.inbox.mu.Unlock()

			lark.things = []connector.InboxThing{reacted(at, "OK")}
			collectAndAdmit(h)
			h.settleAndWait()

			h.Service.inbox.mu.Lock()
			open, sug := it.open(), currentSuggestion(it)
			h.Service.inbox.mu.Unlock()
			if !open || sug == nil || sug.Kind != SuggestReply || len(m.asked()) != 0 {
				t.Fatalf("conversationHandles %s breached: open=%v sug=%+v asks=%d", tc.name, open, sug, len(m.asked()))
			}
		})
	}
}

// chainOfKind are the item's chain entries of one kind, oldest first.
func chainOfKind(h *inboxHub, it *InboxItem, kind string) []InboxChainEntry {
	h.Service.inbox.mu.Lock()
	defer h.Service.inbox.mu.Unlock()
	var out []InboxChainEntry
	for _, e := range it.Chain {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

// chainSays says whether the item's chain holds an entry of kind with exactly this text, and returns it.
func chainSays(h *inboxHub, it *InboxItem, kind, text string) (InboxChainEntry, bool) {
	for _, e := range chainOfKind(h, it, kind) {
		if e.Text == text {
			return e, true
		}
	}
	return InboxChainEntry{}, false
}

// The case this was built for, in its order: someone asks the owner something, the processing conversation starts on
// it, the owner answers in the same thread, and the conversation then hands in the reply draft it wrote before that
// answer. The draft is refused with the owner's words, so nothing waits for a confirmation nobody wants; once the
// turn is over the reply is judged, and the item is filed or, when the owner took something on, offered as a to-do.
func TestOwnerReplyWhileConversationDraftsRefusesTheDraftAndSettles(t *testing.T) {
	for _, tc := range []struct {
		name, answer, reply string
		wantOpen            bool
	}{
		{"the model reads the reply as still open: filed as replied", `{"state":"open","reason":"还在确认"}`, "我看一下", false},
		{"the owner took something on: a to-do is offered", `{"state":"committed","reason":"答应明天","todo":"明天把初稿发给 Alice"}`, "明天发你", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, lark, m, it, at := ownerHub(t, tc.answer)
			holdHandPass(t, h)
			h.Service.inbox.mu.Lock()
			it.Agent = &InboxAgent{State: AgentRunning, MachineID: "server", SessionID: "s1", Of: it.Last}
			it.Handling = &InboxHandling{Owner: HandlingOwner, State: HandlingLooking, MachineID: "server", SessionID: "s1"}
			h.Service.inbox.mu.Unlock()

			// The owner replies while the conversation works: kept on the item, judged by nobody yet.
			lark.things = []connector.InboxThing{replied(at, tc.reply, "2")}
			collectAndAdmit(h)
			h.settleAndWait()
			h.Service.inbox.mu.Lock()
			open, answered := it.open(), ownerAnswered(it)
			h.Service.inbox.mu.Unlock()
			if !open || !answered || len(m.asked()) != 0 {
				t.Fatalf("the reply was not kept for the turn's end: open=%v answered=%v asks=%d", open, answered, len(m.asked()))
			}

			// The conversation hands in the draft it wrote before that reply.
			_, _, err := h.Service.suggest(context.Background(), "s1", suggestIn{Kind: SuggestReply, Text: "示例：周五前给你"})
			var refused errSuggestion
			if !errors.As(err, &refused) || !strings.Contains(err.Error(), tc.reply) {
				t.Fatalf("the draft was not refused with the owner's words: %v", err)
			}
			h.Service.inbox.mu.Lock()
			sug, state := currentSuggestion(it), it.Handling.State
			h.Service.inbox.mu.Unlock()
			if sug != nil || state != HandlingLooking {
				t.Fatalf("a refused draft changed the item: sug=%+v handling=%q", sug, state)
			}

			// The turn ends: the reply is judged.
			h.Service.inbox.mu.Lock()
			it.Handling.State, it.Agent.State = HandlingDone, AgentSkipped
			h.Service.inbox.mu.Unlock()
			h.settleAndWait()
			h.Service.inbox.mu.Lock()
			open, by, of, sug := it.open(), it.DoneBy, it.SettledOf, currentSuggestion(it)
			urgent := it.Urgent
			h.Service.inbox.mu.Unlock()
			if len(m.asked()) != 1 || urgent {
				t.Fatalf("asks=%d urgent=%v, want the reply judged once and nothing urgent", len(m.asked()), urgent)
			}
			if tc.wantOpen {
				if !open || sug == nil || sug.Kind != SuggestTodo || sug.Text != "明天把初稿发给 Alice" {
					t.Fatalf("want the item open with the to-do offered: open=%v sug=%+v", open, sug)
				}
				return
			}
			if open || by != "replied" || of != "2" || sug != nil {
				t.Fatalf("want the item filed as replied: open=%v by=%q settled_of=%q sug=%+v", open, by, of, sug)
			}
		})
	}
}

// A refusal for the owner's reply is said once to a conversation: the draft it hands in next, written knowing the
// reply, stands. A conclusion is never refused, and a reply the owner has not made refuses nothing.
func TestOwnerReplyRefusesAConversationsDraftOnce(t *testing.T) {
	h, _, it := handledHub(t)
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"第一版回复"}`); err != nil {
		t.Fatalf("a draft was refused though the owner has not replied: %v", err)
	}
	h.Service.inbox.mu.Lock()
	it.Suggestion = nil
	h.Service.inbox.setHandling(it, HandlingLooking, "", time.Now())
	it.OwnerResponse = &connectorwire.OwnerResponse{Kind: connectorwire.OwnerResponseReaction, Reaction: "OK", Position: "reaction:m1:OK"}
	reaction := h.Service.inbox.refuseAnsweredDraft(it, "s1")
	it.OwnerResponse = &connectorwire.OwnerResponse{Kind: connectorwire.OwnerResponseReply, Text: "周五给你报价", Position: "101"}
	h.Service.inbox.mu.Unlock()
	if reaction != nil {
		t.Fatalf("a reaction is not an answer, and refused a draft: %v", reaction)
	}

	_, err := suggestTool(t, h, `{"kind":"reply","text":"第二版回复"}`)
	var refused errSuggestion
	if !errors.As(err, &refused) || !strings.Contains(err.Error(), "周五给你报价") || !strings.Contains(err.Error(), "conclusion") {
		t.Fatalf("want a refusal with the owner's words that names the way out, got %v", err)
	}
	h.Service.inbox.mu.Lock()
	sug := currentSuggestion(it)
	h.Service.inbox.mu.Unlock()
	if sug != nil {
		t.Fatalf("a refused draft was kept: %+v", sug)
	}

	if _, err := suggestTool(t, h, `{"kind":"reply","text":"知道你回过之后重拟的回复"}`); err != nil {
		t.Fatalf("the draft written after the refusal was refused again: %v", err)
	}
	h.Service.inbox.mu.Lock()
	sug = currentSuggestion(it)
	h.Service.inbox.mu.Unlock()
	if sug == nil || sug.Kind != SuggestReply {
		t.Fatalf("the draft written after the refusal did not stand: %+v", sug)
	}

	// Another reply of the owner's is news again; a conclusion is never refused for it.
	h.Service.inbox.mu.Lock()
	it.Suggestion = nil
	h.Service.inbox.setHandling(it, HandlingLooking, "", time.Now())
	it.OwnerResponse = &connectorwire.OwnerResponse{Kind: connectorwire.OwnerResponseReply, Text: "已经发你了", Position: "102"}
	h.Service.inbox.mu.Unlock()
	if _, err := suggestTool(t, h, `{"kind":"conclusion","outcome":"fyi","text":"已经自己回复过了"}`); err != nil {
		t.Fatalf("a conclusion was refused: %v", err)
	}
	h.Service.inbox.mu.Lock()
	again := h.Service.inbox.refuseAnsweredDraft(it, "s1")
	h.Service.inbox.mu.Unlock()
	if !errors.As(again, &refused) || !strings.Contains(again.Error(), "已经发你了") {
		t.Fatalf("a newer reply was not told: %v", again)
	}
}

// A reply draft that was waiting when the owner's own reply arrives is withdrawn at once, not when the reply is
// judged: the chain says so and keeps the draft's words, the next suggestion never reuses its version, and a
// conversation still working on the item keeps its turn. A draft with a hand-back behind it is not a plain draft: the
// reply is not even kept on such an item.
func TestOwnerReplyWithdrawsTheWaitingDraft(t *testing.T) {
	for _, tc := range []struct {
		mode, text string
		active     bool
	}{
		{"twin", "示例：待确认回复草稿", false},
		{"legacy", "示例：旧版回复草稿", false},
		{"on_demand", "示例：按需生成草稿", false},
		{"twin", "示例：待确认回复草稿", true},
	} {
		name := tc.mode
		if tc.active {
			name += " while the conversation works"
		}
		t.Run(name, func(t *testing.T) {
			// No usable verdict: what is seen below is the withdrawal alone, not a filing.
			h, lark, _, it, at := ownerHub(t, `{"state":"later"}`)
			holdHandPass(t, h)
			h.Service.inbox.mu.Lock()
			attachReplyDraft(it, tc.mode)
			if tc.active {
				it.Handling.State = HandlingLooking
			}
			prev := currentSuggestion(it).Version
			h.Service.inbox.mu.Unlock()

			lark.things = []connector.InboxThing{replied(at, "我来处理", "2")}
			collectAndAdmit(h)
			h.Service.inbox.mu.Lock()
			open, sug, answered, seq, rejected := it.open(), currentSuggestion(it), ownerAnswered(it), it.SuggestSeq, it.RejectedReplyDraft
			handling := ""
			if it.Handling != nil {
				handling = it.Handling.State
			}
			h.Service.inbox.mu.Unlock()
			if !open || !answered || sug != nil {
				t.Fatalf("want the item open, answered and without a draft: open=%v answered=%v sug=%+v", open, answered, sug)
			}
			if seq < prev {
				t.Fatalf("the next suggestion would reuse the withdrawn draft's version: seq=%d draft=%d", seq, prev)
			}
			if e, ok := chainSays(h, it, ChainHandling, "你已在Example里回复，撤回了之前拟的回复"); !ok || e.Detail != tc.text {
				t.Fatalf("the chain does not say the draft was withdrawn, with its words: %+v", chainOfKind(h, it, ChainHandling))
			}
			if tc.mode == "on_demand" && rejected != tc.text {
				t.Fatalf("a withdrawn on-demand draft was not remembered: %q", rejected)
			}
			if tc.active && handling != HandlingLooking {
				t.Fatalf("the withdrawal took the conversation's turn: handling=%q", handling)
			}

			// The same reply reported again withdraws nothing more.
			collectAndAdmit(h)
			if n := len(chainOfKind(h, it, ChainHandling)); n != 1 {
				t.Fatalf("the same reply wrote %d withdrawal entries", n)
			}
		})
	}

	t.Run("a hand-back is left alone", func(t *testing.T) {
		h, lark, _, it, at := ownerHub(t, `{"state":"later"}`)
		h.Service.inbox.mu.Lock()
		it.SuggestSeq = 1
		it.Suggestion = &InboxSuggestion{Version: 1, Kind: SuggestReply, Text: "示例：要你拿主意", Handback: true, At: time.Now().UTC()}
		h.Service.inbox.mu.Unlock()
		lark.things = []connector.InboxThing{replied(at, "我来处理", "2")}
		collectAndAdmit(h)
		h.Service.inbox.mu.Lock()
		sug, ev := currentSuggestion(it), it.OwnerResponse
		h.Service.inbox.mu.Unlock()
		if sug == nil || !sug.Handback || ev != nil {
			t.Fatalf("a hand-back was treated as a plain draft: sug=%+v evidence=%+v", sug, ev)
		}
	})
}

// The other side writing again takes the owner's reply off the item: its newest message is unanswered once more, so
// drafts, the overdue check and the alert treat it as any other.
func TestOwnerReplyIsDroppedByANewerMessage(t *testing.T) {
	h, lark, _, it, at := ownerHub(t, `{"state":"later"}`)
	lark.things = []connector.InboxThing{replied(at, "我看一下", "2")}
	collectAndAdmit(h)
	h.Service.inbox.mu.Lock()
	answered := ownerAnswered(it)
	h.Service.inbox.mu.Unlock()
	if !answered {
		t.Fatal("the reply was not kept")
	}
	lark.things = []connector.InboxThing{evidenceAsk(time.Now(), "3", "那周五前能给吗？")}
	collectAndAdmit(h)
	h.Service.inbox.mu.Lock()
	answered, last, refusal := ownerAnswered(it), it.Last, h.Service.inbox.refuseAnsweredDraft(it, "s1")
	h.Service.inbox.mu.Unlock()
	if answered || last != "3" || refusal != nil {
		t.Fatalf("a newer message left the item answered: answered=%v last=%q refusal=%v", answered, last, refusal)
	}
}

// Every verdict of the model's on the owner's response can be read on the item's chain afterwards. Replied and over
// say it in the entry that files the item; committed and open get an entry of their own with the model's reason. An
// answer that is no verdict leaves the chain alone and is asked again.
func TestOwnerResponseVerdictsAreOnTheChain(t *testing.T) {
	t.Run("a reply read as open", func(t *testing.T) {
		h, lark, _, it, at := ownerHub(t, `{"state":"open","reason":"还在确认"}`)
		lark.things = []connector.InboxThing{replied(at, "我看一下", "2")}
		collectAndAdmit(h)
		h.settleAndWait()
		e, ok := chainSays(h, it, ChainCheck, "看了你的回复：对方可能还在等你")
		if !ok || e.Detail != "还在确认" || e.Via != ViaAssistant {
			t.Fatalf("the open verdict is not on the chain with its reason: %+v", chainOfKind(h, it, ChainCheck))
		}
		h.Service.inbox.mu.Lock()
		open := it.open()
		h.Service.inbox.mu.Unlock()
		if open {
			t.Fatal("a reply read as open left the item in Needs you")
		}
	})

	t.Run("a reaction read as open", func(t *testing.T) {
		h, lark, m, it, at := ownerHub(t, `{"state":"open","reason":"还要初稿"}`)
		lark.things = []connector.InboxThing{reacted(at, "THUMBSUP")}
		collectAndAdmit(h)
		h.settleAndWait()
		h.Service.inbox.mu.Lock()
		h.Service.inbox.settleAsked = map[string]time.Time{}
		h.Service.inbox.mu.Unlock()
		h.settleAndWait()
		e, ok := chainSays(h, it, ChainCheck, "看了你点的表情：不算答复")
		if !ok || e.Detail != "还要初稿" {
			t.Fatalf("the open verdict on a reaction is not on the chain: %+v", chainOfKind(h, it, ChainCheck))
		}
		h.Service.inbox.mu.Lock()
		open := it.open()
		h.Service.inbox.mu.Unlock()
		if !open || len(chainOfKind(h, it, ChainCheck)) != 1 || len(m.asked()) != 1 {
			t.Fatalf("a reaction read as open: open=%v, %d entries, %d asks; want open, one entry, one ask", open,
				len(chainOfKind(h, it, ChainCheck)), len(m.asked()))
		}
	})

	t.Run("a reply that takes something on", func(t *testing.T) {
		h, lark, _, it, at := ownerHub(t, `{"state":"committed","reason":"答应明天","todo":"明天把初稿发给 Alice"}`)
		lark.things = []connector.InboxThing{replied(at, "明天发你", "2")}
		collectAndAdmit(h)
		h.settleAndWait()
		if e, ok := chainSays(h, it, ChainCheck, "看了你的回应：你答应了接下来要做的事"); !ok || e.Detail != "答应明天" {
			t.Fatalf("the committed verdict is not on the chain with its reason: %+v", chainOfKind(h, it, ChainCheck))
		}
		if e := lastChain(h, it); e.Kind != ChainHandling || e.Text != "助手建议加一个待办" {
			t.Fatalf("the to-do offer does not follow the verdict: %+v", e)
		}
	})

	t.Run("replied and over say it where they file", func(t *testing.T) {
		for answer, kind := range map[string]string{
			`{"state":"replied","reason":"已答复"}`: ChainSelfReplied,
			`{"state":"over","reason":"已取消"}`:    ChainDone,
		} {
			h, lark, _, it, at := ownerHub(t, answer)
			lark.things = []connector.InboxThing{replied(at, "下午三点给你", "2")}
			collectAndAdmit(h)
			h.settleAndWait()
			filed := chainOfKind(h, it, kind)
			if len(filed) != 1 || filed[0].Detail == "" || len(chainOfKind(h, it, ChainCheck)) != 0 {
				t.Fatalf("%s: want the reason on the filing entry alone: %+v, checks %+v", answer, filed, chainOfKind(h, it, ChainCheck))
			}
		}
	})

	t.Run("an answer that is no verdict", func(t *testing.T) {
		h, lark, m, it, at := ownerHub(t, `{"state":"later"}`)
		lark.things = []connector.InboxThing{replied(at, "我看一下", "2")}
		collectAndAdmit(h)
		h.settleAndWait()
		h.Service.inbox.mu.Lock()
		h.Service.inbox.settleAsked = map[string]time.Time{}
		open := it.open()
		h.Service.inbox.mu.Unlock()
		h.settleAndWait()
		if !open || len(chainOfKind(h, it, ChainCheck)) != 0 || len(m.asked()) != 2 {
			t.Fatalf("open=%v, %d entries, %d asks; want open, nothing written, asked again", open,
				len(chainOfKind(h, it, ChainCheck)), len(m.asked()))
		}
	})
}

// After a restart the settle pass has forgotten which replies it judged, so an item that still holds one is judged
// once more. That files it once: the passes after it ask nothing and change nothing.
func TestOwnerReplyJudgedAgainAfterRestartFilesOnce(t *testing.T) {
	h, lark, m, it, at := ownerHub(t, `{"state":"later"}`)
	lark.things = []connector.InboxThing{replied(at, "我看一下", "2")}
	collectAndAdmit(h)
	h.settleAndWait()
	// As a restart leaves it: the reply on the item, a draft from before the fix beside it, nothing remembered.
	h.Service.inbox.mu.Lock()
	attachReplyDraft(it, "twin")
	h.Service.inbox.settleAsked, h.Service.inbox.settleSeen = map[string]time.Time{}, map[string]string{}
	h.Service.inbox.mu.Unlock()
	m.set(`{"state":"open","reason":"还在确认"}`)

	h.settleAndWait()
	h.Service.inbox.mu.Lock()
	open, by, sug, doneAt := it.open(), it.DoneBy, currentSuggestion(it), it.DoneAt
	h.Service.inbox.mu.Unlock()
	if open || by != "replied" || sug != nil || len(m.asked()) != 2 {
		t.Fatalf("the item was not filed on the reply it held: open=%v by=%q sug=%+v asks=%d", open, by, sug, len(m.asked()))
	}

	for range 2 {
		collectAndAdmit(h) // the connector reports the same reply on every collect
		h.Service.inbox.mu.Lock()
		h.Service.inbox.settleAsked = map[string]time.Time{}
		h.Service.inbox.mu.Unlock()
		h.settleAndWait()
	}
	h.Service.inbox.mu.Lock()
	stillDone, sameFiling := !it.open(), it.DoneAt != nil && doneAt != nil && it.DoneAt.Equal(*doneAt)
	h.Service.inbox.mu.Unlock()
	if !stillDone || !sameFiling || len(m.asked()) != 2 || len(chainOfKind(h, it, ChainSelfReplied)) != 1 {
		t.Fatalf("the filed item was judged or filed again: done=%v same filing=%v asks=%d filings=%d", stillDone, sameFiling,
			len(m.asked()), len(chainOfKind(h, it, ChainSelfReplied)))
	}
}
