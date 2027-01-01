//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

func TestExternalWatchDirectPushMatchesDeterministicallyWithZeroModelCalls(t *testing.T) {
	f := newExternalRoutingFixture(t)
	ctx := t.Context()
	setSettings(t, f.Service, func(cfg *Settings) { cfg.Main = "main" })

	f.Service.inbox.externalTriage = func(context.Context, externalTriageInput) ([]externalVerdict, error) {
		t.Fatal("watch routing must never call the external triage model")
		return nil, nil
	}

	// Create 4 direct-push watches covering mail, lark, github, and subscription.
	rules := []struct {
		id    w.ExternalWatchID
		input w.ExternalWatchInput
	}{
		{
			id: "watch_mail_alice",
			input: w.ExternalWatchInput{
				Title:       "Alice email",
				ExternalRef: w.ExternalRef{Provider: "mail", Channel: "work"},
				PreFilter:   w.ExternalPreFilter{Senders: []string{"alice@example.com"}},
				OnMatch:     w.ExternalWatchActionNotify,
				MachineID:   "server",
				SessionID:   "main",
			},
		},
		{
			id: "watch_lark_billing",
			input: w.ExternalWatchInput{
				Title:       "Ops billing",
				ExternalRef: w.ExternalRef{Provider: "lark", Container: w.ExternalRefNode{Kind: "chat", ID: "oc_ops"}},
				PreFilter:   w.ExternalPreFilter{Keywords: []string{"billing"}, Mentions: []string{"me"}},
				OnMatch:     w.ExternalWatchActionNotify,
				MachineID:   "server",
				SessionID:   "main",
			},
		},
		{
			id: "watch_gh_invoice",
			input: w.ExternalWatchInput{
				Title:       "Repo invoice",
				ExternalRef: w.ExternalRef{Provider: "github", Container: w.ExternalRefNode{Kind: "repository", ID: "example/repo"}},
				PreFilter:   w.ExternalPreFilter{Keywords: []string{"invoice"}},
				OnMatch:     w.ExternalWatchActionNotify,
				MachineID:   "server",
				SessionID:   "main",
			},
		},
		{
			id: "watch_sub_outage",
			input: w.ExternalWatchInput{
				Title:       "Status outage",
				ExternalRef: w.ExternalRef{Provider: "subscription", Container: w.ExternalRefNode{Kind: "source", ID: "sub_status"}},
				PreFilter:   w.ExternalPreFilter{Keywords: []string{"outage"}},
				OnMatch:     w.ExternalWatchActionNotify,
				MachineID:   "server",
				SessionID:   "main",
			},
		},
	}
	for _, r := range rules {
		got := addExternalWatch(t, f, r.id, r.input)
		if got.OneShot || got.Status != w.ExternalWatchActive {
			t.Fatalf("unexpected created watch: %+v", got)
		}
	}

	// Non-matching events across all four providers: zero pushes, zero wakes, zero model calls.
	now := f.collect(t,
		w.InboxSource{ID: "lark", Migrated: true, Things: []connector.InboxThing{{
			Thread: "chat:oc_ops", Last: "lark_miss_1", Title: "Ops chat", Preview: "billing mentioned without at-me",
			Sender: "Bob", At: time.Now(),
			Extra: &connector.ThingExtra{Lark: json.RawMessage(`{"feed_id":"oc_ops","account_id":1,"at_me":false}`)},
		}}},
		w.InboxSource{ID: "github", Things: []connector.InboxThing{{
			Thread: "example/repo#10", Last: "gh_miss_1", URL: "https://github.com/example/repo/pull/10",
			Title: "Refactor tests", Preview: "No match here", Sender: "Carol", At: time.Now(),
		}}},
		w.InboxSource{ID: "sub_status", Things: []connector.InboxThing{{
			Thread: "sub:sub_status:entry/1", Last: "sub_miss_1", Title: "Weekly digest",
			Preview: "All systems healthy", Sender: "Status", At: time.Now(),
		}}},
	)
	if err := f.Service.InboxCollected(ctx, w.InboxRound{Mail: &w.InboxMailRead{Accounts: []w.InboxMailAccount{{
		ID: "work", Email: "owner@example.com",
		Messages: []w.InboxMailSummary{{
			UID: 101, Mailbox: "INBOX", MessageID: "<bob1@example.com>",
			Subject: "Lunch?", Snippet: "Want to grab lunch?", Date: time.Now().UTC().Format(time.RFC3339),
			From: w.MailAddress{Name: "Bob", Email: "bob@example.com"},
		}},
	}}}}); err != nil {
		t.Fatal(err)
	}
	f.sweep(t, now)

	f.hub.mu.Lock()
	pushesAfterMiss := len(f.hub.pushes)
	sendsAfterMiss := len(f.hub.sends)
	startsAfterMiss := len(f.hub.starts)
	modelReqsAfterMiss := f.hub.modelRequests
	f.hub.mu.Unlock()
	if pushesAfterMiss != 0 || sendsAfterMiss != 0 || startsAfterMiss != 0 || modelReqsAfterMiss != 0 {
		t.Fatalf("non-matching events triggered work: pushes=%d sends=%d starts=%d modelReqs=%d",
			pushesAfterMiss, sendsAfterMiss, startsAfterMiss, modelReqsAfterMiss)
	}

	// Watch-only mail source must not hijack ExternalRouteOf on unrelated items.
	f.Service.inbox.Hold()
	for _, it := range f.Service.inbox.look().Items() {
		if it.Mail != nil && it.Mail.MessageID == "<bob1@example.com>" && it.ExternalRouteOf != "" {
			f.Service.inbox.Release()
			t.Fatalf("watch-only rule hijacked ExternalRouteOf on unrelated mail item: %q", it.ExternalRouteOf)
		}
	}
	f.Service.inbox.Release()

	// Matching events across all four providers: 4 direct pushes, zero model calls, zero wakes.
	if err := f.Service.InboxCollected(ctx, w.InboxRound{Mail: &w.InboxMailRead{Accounts: []w.InboxMailAccount{{
		ID: "work", Email: "owner@example.com",
		Messages: []w.InboxMailSummary{{
			UID: 102, Mailbox: "INBOX", MessageID: "<alice1@example.com>",
			Subject: "Q4 contract", Snippet: "Please see the signed contract.", Date: time.Now().UTC().Format(time.RFC3339),
			From: w.MailAddress{Name: "Alice", Email: "alice@example.com"},
		}},
	}}}}); err != nil {
		t.Fatal(err)
	}
	now = f.collect(t,
		w.InboxSource{ID: "lark", Migrated: true, Things: []connector.InboxThing{{
			Thread: "chat:oc_ops", Last: "lark_hit_1", Title: "Ops chat", Preview: "Please check billing today",
			Sender: "Dave", At: time.Now(),
			Extra: &connector.ThingExtra{Lark: json.RawMessage(`{"feed_id":"oc_ops","account_id":1,"at_me":true,"reply_to":"om_hit_1"}`)},
		}}},
		w.InboxSource{ID: "github", Things: []connector.InboxThing{{
			Thread: "example/repo#42", Last: "gh_hit_1", URL: "https://github.com/example/repo/pull/42",
			Title: "Fix invoice parser", Preview: "Updated invoice export", Sender: "Eve", At: time.Now(),
		}}},
		w.InboxSource{ID: "sub_status", Things: []connector.InboxThing{{
			Thread: "sub:sub_status:entry/2", Last: "sub_hit_1", URL: "https://status.example.com/incidents/2",
			Title: "API outage alert", Preview: "Elevated errors detected", Sender: "StatusBot", At: time.Now(),
		}}},
	)
	f.sweep(t, now)

	f.hub.mu.Lock()
	pushes := slices.Clone(f.hub.pushes)
	sends := len(f.hub.sends)
	starts := len(f.hub.starts)
	modelReqs := f.hub.modelRequests
	f.hub.mu.Unlock()
	if sends != 0 || starts != 0 || modelReqs != 0 {
		t.Fatalf("direct-push watch called model or woke a chat: sends=%d starts=%d modelReqs=%d", sends, starts, modelReqs)
	}
	if len(pushes) != 4 {
		t.Fatalf("got %d pushes, want 4: %+v", len(pushes), pushes)
	}
	allPushText := func(p Notification) string { return p.Subtitle + "\n" + p.Title + "\n" + p.Body }
	wantChecks := [][]string{
		{"Alice", "Q4 contract"},
		{"Dave", "Ops chat"},
		{"Eve", "Fix invoice parser", "https://github.com/example/repo/pull/42"},
		{"StatusBot", "API outage alert", "https://status.example.com/incidents/2"},
	}
	for _, wantParts := range wantChecks {
		if !slices.ContainsFunc(pushes, func(p Notification) bool {
			text := allPushText(p)
			for _, part := range wantParts {
				if !strings.Contains(text, part) {
					return false
				}
			}
			return true
		}) {
			t.Fatalf("missing direct watch push containing %v in %+v", wantParts, pushes)
		}
	}

	// Verify direct watch pushes are recorded as owner-subscribed alerts (cardCatSubscribed, category 7)
	// and logged in assistant.notifications.
	if c := cardsToday(t, f.Service)[cardExternalWatch]; c.Category != cardCatSubscribed || c.N != 4 {
		t.Fatalf("card ledger for %s = %+v, want category=%d n=4", cardExternalWatch, c, cardCatSubscribed)
	}
	items, _ := f.Service.notifyLog().View()
	var watchNotifs int
	for _, rec := range items {
		if rec.Source == cardExternalWatch {
			watchNotifs++
		}
	}
	if watchNotifs != 4 {
		t.Fatalf("recorded %d watch notifications in assistant.notifications, want 4", watchNotifs)
	}
}

func TestExternalWatchWakeDeliversToOriginatingOrNewConversation(t *testing.T) {
	f := newExternalRoutingFixture(t)
	ctx := t.Context()
	setSettings(t, f.Service, func(cfg *Settings) { cfg.Main = "main"; cfg.MachineID = "server" })
	registerWatchSession(f, "side_trip")
	registerWatchSession(f, "side_new")

	got := addExternalWatch(t, f, "watch_wake_origin", w.ExternalWatchInput{
		Title:       "Summarize Alice mail",
		ExternalRef: w.ExternalRef{Provider: "mail", Channel: "work"},
		PreFilter:   w.ExternalPreFilter{Senders: []string{"alice@example.com"}},
		OnMatch:     w.ExternalWatchActionWake,
		Instruction: "Summarize the email and check dates",
		MachineID:   "server",
		SessionID:   "side_trip",
	})
	if got.SessionID != "side_trip" {
		t.Fatalf("watch did not record originating session: %+v", got)
	}

	gotNew := addExternalWatch(t, f, "watch_wake_new", w.ExternalWatchInput{
		Title:           "Release check",
		ExternalRef:     w.ExternalRef{Provider: "github", Container: w.ExternalRefNode{Kind: "repository", ID: "example/repo"}},
		PreFilter:       w.ExternalPreFilter{Keywords: []string{"release"}},
		OnMatch:         w.ExternalWatchActionWake,
		NewConversation: true,
		Instruction:     "Inspect release notes",
		MachineID:       "server",
		SessionID:       "side_new",
	})
	if !gotNew.NewConversation {
		t.Fatalf("new_conversation watch not saved: %+v", gotNew)
	}

	if err := f.Service.InboxCollected(ctx, w.InboxRound{Mail: &w.InboxMailRead{Accounts: []w.InboxMailAccount{{
		ID: "work", Email: "owner@example.com",
		Messages: []w.InboxMailSummary{{
			UID: 201, Mailbox: "INBOX", MessageID: "<trip1@example.com>",
			Subject: "Flight itinerary", Snippet: "Departing Friday at 10:00", Date: time.Now().UTC().Format(time.RFC3339),
			From: w.MailAddress{Name: "Alice", Email: "alice@example.com"},
		}},
	}}}}); err != nil {
		t.Fatal(err)
	}
	now := f.collect(t, w.InboxSource{ID: "github", Things: []connector.InboxThing{{
		Thread: "example/repo#99", Last: "rel_1", URL: "https://github.com/example/repo/issues/99",
		Title: "Release v2.0 ready", Preview: "Checklist complete", Sender: "Maintainer", At: time.Now(),
	}}})
	f.sweep(t, now)

	f.hub.mu.Lock()
	sends, newWakeSession := slices.Clone(f.hub.sends), fmt.Sprintf("s%d", f.hub.made) // a start send names no session: its id is the node's answer, here the fake's last
	f.hub.mu.Unlock()

	var wokeOrigin, wokeNew bool
	for _, s := range sends {
		sid, _ := s["session_id"].(string)
		text, _ := s["text"].(string)
		if sid == "side_trip" && strings.Contains(text, "Flight itinerary") && strings.Contains(text, "Summarize the email and check dates") {
			wokeOrigin = true
		}
		if sid != "side_trip" && sid != "side_new" && strings.Contains(text, "Release v2.0 ready") && strings.Contains(text, "Inspect release notes") {
			wokeNew = true
		}
	}
	if !wokeOrigin {
		t.Fatalf("expected wake delivery into originating conversation side_trip, got sends: %+v", sends)
	}
	if !wokeNew {
		t.Fatalf("expected wake delivery into a new conversation, got sends: %+v", sends)
	}
	origins, _ := f.Service.conversationOrigins() // the conversation the wake started is the watch's
	if mark, live := f.Service.activeExternalWatchWake("server", newWakeSession, now); !live || mark.watchID != gotNew.ID || mark.machine != "server" || origins[newWakeSession].ref != string(gotNew.ID) {
		t.Fatalf("new conversation %s (origin %+v) wake = %+v/live=%v, want %q/live=true on server", newWakeSession, origins[newWakeSession], mark, live, gotNew.ID)
	}

	// When the originating conversation is gone, wake falls back to starting a new conversation.
	f.hub.mu.Lock()
	delete(f.hub.known, "side_trip")
	beforeFallback := len(f.hub.sends)
	f.hub.mu.Unlock()
	if err := f.Service.InboxCollected(ctx, w.InboxRound{Mail: &w.InboxMailRead{Accounts: []w.InboxMailAccount{{
		ID: "work", Email: "owner@example.com",
		Messages: []w.InboxMailSummary{{
			UID: 202, Mailbox: "INBOX", MessageID: "<trip2@example.com>",
			Subject: "Hotel booking", Snippet: "Confirmed for Friday night", Date: time.Now().UTC().Format(time.RFC3339),
			From: w.MailAddress{Name: "Alice", Email: "alice@example.com"},
		}},
	}}}}); err != nil {
		t.Fatal(err)
	}
	f.sweep(t, time.Now())
	f.hub.mu.Lock()
	fallbackSends := slices.Clone(f.hub.sends[beforeFallback:])
	f.hub.mu.Unlock()
	if !slices.ContainsFunc(fallbackSends, func(s map[string]any) bool {
		sid, _ := s["session_id"].(string)
		text, _ := s["text"].(string)
		return sid == "" && strings.Contains(text, "Hotel booking")
	}) {
		t.Fatalf("expected fallback to start a new conversation when side_trip is gone, got %+v", fallbackSends)
	}
}

func TestExternalWatchTriggersAtMostOncePerEventAndRule(t *testing.T) {
	f := newExternalRoutingFixture(t)
	setSettings(t, f.Service, func(cfg *Settings) { cfg.Main = "main" })

	addExternalWatch(t, f, "watch_once_outage", w.ExternalWatchInput{
		Title:       "Outage watch",
		ExternalRef: w.ExternalRef{Provider: "github", Container: w.ExternalRefNode{Kind: "repository", ID: "example/repo"}},
		PreFilter:   w.ExternalPreFilter{Keywords: []string{"outage"}},
		OnMatch:     w.ExternalWatchActionNotify,
		MachineID:   "server",
		SessionID:   "main",
	})

	thing := connector.InboxThing{
		Thread: "example/repo#55", Last: "comment:55", URL: "https://github.com/example/repo/issues/55",
		Title: "Outage report", Preview: "Regional outage ongoing", Sender: "Oncall", At: time.Now(),
	}
	now := f.collect(t,
		w.InboxSource{ID: "github", Things: []connector.InboxThing{thing}},
		w.InboxSource{ID: "mirror", Via: "github", Things: []connector.InboxThing{thing}},
	)
	f.sweep(t, now)
	f.sweep(t, now.Add(time.Second))

	// Fresh manager restart receiving the same event from a third source must not re-fire.
	next := New(Options{Hub: f.hub, Store: func() Store { return f.store }, Logf: testLogf(t)})
	f.Service = next
	now = f.collect(t, w.InboxSource{ID: "third", Via: "github", Things: []connector.InboxThing{thing}})
	f.sweep(t, now)

	f.hub.mu.Lock()
	nPushes := len(f.hub.pushes)
	f.hub.mu.Unlock()
	if nPushes != 1 {
		t.Fatalf("same event triggered watch %d times, want 1", nPushes)
	}
}

func TestExternalWatchStandingOneShotAndPauseResumeLifecycle(t *testing.T) {
	f := newExternalRoutingFixture(t)
	ctx := t.Context()
	setSettings(t, f.Service, func(cfg *Settings) { cfg.Main = "main" })

	standing := addExternalWatch(t, f, "watch_standing", w.ExternalWatchInput{
		Title:       "Deploy standing",
		ExternalRef: w.ExternalRef{Provider: "github", Container: w.ExternalRefNode{Kind: "repository", ID: "example/repo"}},
		PreFilter:   w.ExternalPreFilter{Keywords: []string{"deploy"}},
		OnMatch:     w.ExternalWatchActionNotify,
		MachineID:   "server",
		SessionID:   "main",
	})
	oneShot := addExternalWatch(t, f, "watch_oneshot", w.ExternalWatchInput{
		Title:       "Hotfix next time",
		ExternalRef: w.ExternalRef{Provider: "github", Container: w.ExternalRefNode{Kind: "repository", ID: "example/repo"}},
		PreFilter:   w.ExternalPreFilter{Keywords: []string{"hotfix"}},
		OnMatch:     w.ExternalWatchActionNotify,
		OneShot:     true,
		MachineID:   "server",
		SessionID:   "main",
	})
	if standing.OneShot || !oneShot.OneShot {
		t.Fatalf("unexpected lifecycle flags: standing=%+v oneShot=%+v", standing, oneShot)
	}

	// Event 1 matches both standing and one-shot.
	now := f.collect(t, w.InboxSource{ID: "github", Things: []connector.InboxThing{{
		Thread: "example/repo#70", Last: "ev1", URL: "https://github.com/example/repo/pull/70",
		Title: "Deploy hotfix 1", Preview: "First deploy hotfix", Sender: "Bot", At: time.Now(),
	}}})
	f.sweep(t, now)

	// Event 2 matches both keywords, but only standing fires.
	now = f.collect(t, w.InboxSource{ID: "github", Things: []connector.InboxThing{{
		Thread: "example/repo#71", Last: "ev2", URL: "https://github.com/example/repo/pull/71",
		Title: "Deploy hotfix 2", Preview: "Second deploy hotfix", Sender: "Bot", At: time.Now(),
	}}})
	f.sweep(t, now)

	f.hub.mu.Lock()
	nPushes := len(f.hub.pushes)
	f.hub.mu.Unlock()
	if nPushes != 3 {
		t.Fatalf("expected 3 pushes (2 standing + 1 one-shot), got %d", nPushes)
	}

	listed, err := f.store.ListExternalWatches(ctx, "", "")
	if err != nil {
		t.Fatal(err)
	}
	var sawCompleted, sawActive bool
	for _, rule := range listed {
		if rule.ID == oneShot.ID && rule.Status == w.ExternalWatchCompleted {
			sawCompleted = true
		}
		if rule.ID == standing.ID && rule.Status == w.ExternalWatchActive {
			sawActive = true
		}
	}
	if !sawCompleted || !sawActive {
		t.Fatalf("unexpected statuses after firing: %+v", listed)
	}

	// Pausing stops matching; resuming re-enables matching.
	if _, err := f.store.SetExternalWatchStatus(ctx, standing.ID, w.ExternalWatchPaused, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	now = f.collect(t, w.InboxSource{ID: "github", Things: []connector.InboxThing{{
		Thread: "example/repo#72", Last: "ev3", URL: "https://github.com/example/repo/pull/72",
		Title: "Deploy while paused", Preview: "Deploy paused", Sender: "Bot", At: time.Now(),
	}}})
	f.sweep(t, now)
	f.hub.mu.Lock()
	afterPause := len(f.hub.pushes)
	f.hub.mu.Unlock()
	if afterPause != 3 {
		t.Fatalf("paused watch still pushed: got %d pushes, want 3", afterPause)
	}

	if _, err := f.store.SetExternalWatchStatus(ctx, standing.ID, w.ExternalWatchActive, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	now = f.collect(t, w.InboxSource{ID: "github", Things: []connector.InboxThing{{
		Thread: "example/repo#73", Last: "ev4", URL: "https://github.com/example/repo/pull/73",
		Title: "Deploy after resume", Preview: "Deploy resumed", Sender: "Bot", At: time.Now(),
	}}})
	f.sweep(t, now)
	f.hub.mu.Lock()
	afterResume := len(f.hub.pushes)
	f.hub.mu.Unlock()
	if afterResume != 4 {
		t.Fatalf("resumed watch did not fire: got %d pushes, want 4", afterResume)
	}
}

func TestExternalWatchCoexistsWithDirectionRoutingWithoutCallingTriage(t *testing.T) {
	f := newExternalRoutingFixture(t)
	setSettings(t, f.Service, func(cfg *Settings) { cfg.Main = "main" })

	scope := externalPushRef()
	f.bind(t, scope, externalTarget{ID: "dir_source", Kind: w.ExternalTargetDirection}, w.ExternalPolicy{
		Mode: new(w.ExternalForwardMode("digest")), DigestIntervalMinutes: new(60), ActionRole: new(w.ExternalActionRole("owner")),
	})

	addExternalWatch(t, f, "watch_coex_critical", w.ExternalWatchInput{
		Title:       "Critical push",
		ExternalRef: scope,
		PreFilter:   w.ExternalPreFilter{Keywords: []string{"critical"}},
		OnMatch:     w.ExternalWatchActionNotify,
		MachineID:   "server",
		SessionID:   "main",
	})

	f.Service.inbox.externalTriage = func(context.Context, externalTriageInput) ([]externalVerdict, error) {
		t.Fatal("watch coexisting with a single direction binding must not invoke triage")
		return nil, nil
	}

	alert := externalPush("alerts", "c1", "Critical database alert")
	alert.Tier = connector.TierAction
	now := f.collect(t, w.InboxSource{ID: "push", Things: []connector.InboxThing{alert}})
	// Watch fires immediately even while direction digest waits 60m.
	f.sweep(t, now)
	f.hub.mu.Lock()
	pushesNow := len(f.hub.pushes)
	f.hub.mu.Unlock()
	if pushesNow != 1 {
		t.Fatalf("expected immediate watch push while direction waits for digest, got %d", pushesNow)
	}
	// Later when digest window arrives, direction delivers and watch does NOT fire a second time.
	f.sweep(t, now.Add(time.Hour))
	f.hub.mu.Lock()
	pushesLater := len(f.hub.pushes)
	f.hub.mu.Unlock()
	if pushesLater != 1 {
		t.Fatalf("watch fired again during direction digest delivery: %d", pushesLater)
	}
	if len(f.feed(t, externalTarget{ID: "dir_source", Kind: w.ExternalTargetDirection})) != 1 {
		t.Fatal("direction binding lost its delivery when coexisting with a watch")
	}
}

// The event of a connector's newest message carries its last_text as Body (none without it, so watch rules match the
// preview), and the item no longer holds the text once that event is built.
func TestInboxConnectorEventCarriesTheNewestMessageFullTextOnce(t *testing.T) {
	long := strings.Repeat("status update, nothing to do yet. ", 8) + "Please review https://git.example.com/group/repo/-/merge_requests/1"
	for _, lastText := range []string{long, ""} {
		h := newInboxHub(t)
		h.Service.inbox.externalCapture = true
		thing := connector.InboxThing{Thread: "oc_example", Kind: KindGroup, Title: "Ops chat", Preview: clipRunesTo(long, 200),
			LastText: lastText, Mentioned: true, Last: "om_1", At: time.Now(), Tags: []connector.Tag{{Key: connector.TagChat, Value: "oc_example"}}}
		h.Service.inbox.Hold()
		h.Service.inbox.applyConnector("larkx", "LarkX", []connector.InboxThing{thing}, time.Now())
		it := h.Service.inbox.look().Items()[connectorInboxItemID("larkx", thing.Thread, thing.Last)]
		h.Service.inbox.Release()
		if it == nil || len(it.CapturedMoves()) != 1 || it.CapturedMoves()[0].Body != lastText || it.CapturedMoves()[0].Summary != thing.Preview || !slices.Equal(it.CapturedMoves()[0].Mentions, []string{w.ExternalMentionMe}) {
			t.Fatalf("item %+v; want one event with body %q, the preview as summary and the owner's mention", it, lastText)
		}
		if it.NewestText() != "" || it.NewestMentionsOwner() {
			t.Fatal("the item still holds the full text or the mention flag after its message's event was built")
		}
	}
}

// Kept full text never goes with another message's event or outlives a thing without last_text, for connector and
// migrated things; it is folded to one line before it is cut, so blank lines do not push its words out.
func TestInboxExternalUpdateSendsFullTextOnlyForItsOwnMessage(t *testing.T) {
	fills := map[string]func(*InboxItem, connector.InboxThing){"connector": fillConnectorItem, "migrated": fillMigrated}
	for name, fill := range fills {
		it, extra := &InboxItem{ID: "larkx:oc_example:om_1", Source: "larkx"}, &connector.ThingExtra{}
		fill(it, connector.InboxThing{Thread: "oc_example", Kind: KindGroup, Last: "om_2", Extra: extra, Mentioned: true,
			LastText: strings.Repeat("\n", inboxLastTextMax) + "Please review it"})
		if ev := inboxExternalUpdate(it); ev.Body != "Please review it" || ev.Kind != KindGroup || !slices.Equal(ev.Mentions, []string{w.ExternalMentionMe}) {
			t.Fatalf("%s: event body %q, kind %q and mentions %q, want the newest message's full text, kind %q and the owner's mention", name, ev.Body, ev.Kind, ev.Mentions, KindGroup)
		}
		it.Last = "om_1"
		if ev := inboxExternalUpdate(it); ev.Body != "" || len(ev.Mentions) != 0 {
			t.Fatalf("%s: an event of the earlier message carried the newer message's text %q or mentions %q", name, ev.Body, ev.Mentions)
		}
		fill(it, connector.InboxThing{Thread: "oc_example", Kind: KindGroup, Last: "om_3", Extra: extra})
		if ev := inboxExternalUpdate(it); it.NewestText() != "" || it.NewestMentionsOwner() || ev.Body != "" || len(ev.Mentions) != 0 {
			t.Fatalf("%s: a thing without last_text or mentioned kept %q and sent %q with mentions %q", name, it.NewestText(), ev.Body, ev.Mentions)
		}
	}
}

// End-to-end verification for Wave-1 Item 2: a LarkX connector InboxThing whose text uses a real display name
// ("@Alex Chen ...", not literal "@me") triggers a mentions=["me"] watch through connectorwire -> inbox_connectors
// -> inbox_external_ingest -> taskapp.ExternalFilterMatches when structured Mentioned is populated, and misses when omitted.
func TestLarkXInboxThingStructuredMentionTriggersWatchWithDisplayName(t *testing.T) {
	decodeThing := func(raw string) connector.InboxThing {
		var thing connector.InboxThing
		if err := json.Unmarshal([]byte(raw), &thing); err != nil {
			t.Fatalf("unmarshal connector InboxThing: %v", err)
		}
		return thing
	}

	filter := &w.ExternalPreFilter{Mentions: []string{"me"}}
	now := time.Now().UTC().Truncate(time.Second)

	// Pre-fix LarkX payload: kind="mention" and display-name text, but structured "mentioned" omitted -> watch misses.
	hMiss := newInboxHub(t)
	hMiss.Service.inbox.externalCapture = true
	withoutMentioned := decodeThing(fmt.Sprintf(`{
		"thread": "oc_wave1",
		"kind": "mention",
		"title": "Release Group",
		"sender": "Bob",
		"preview": "@Alex Chen please review the rollout",
		"last_text": "@Alex Chen please review the rollout",
		"at": %q,
		"last": "101",
		"tags": [{"key": "chat", "value": "oc_wave1", "name": "Release Group"}]
	}`, now.Format(time.RFC3339)))
	hMiss.Service.inbox.Hold()
	hMiss.Service.inbox.applyConnector("larkx", "LarkX", []connector.InboxThing{withoutMentioned}, now)
	itMiss := hMiss.Service.inbox.look().Items()[connectorInboxItemID("larkx", withoutMentioned.Thread, withoutMentioned.Last)]
	hMiss.Service.inbox.Release()
	if itMiss == nil || len(itMiss.CapturedMoves()) != 1 {
		t.Fatalf("expected 1 captured external event without mentioned, got %+v", itMiss)
	}
	if taskapp.ExternalFilterMatches(filter, itMiss.CapturedMoves()[0]) {
		t.Fatalf("mentions=[me] filter unexpectedly matched display-name event without structured mentioned: %+v", itMiss.CapturedMoves()[0])
	}

	// Fixed LarkX payload: verified at_me sets structured "mentioned": true -> watch matches mentions=["me"].
	hHit := newInboxHub(t)
	hHit.Service.inbox.externalCapture = true
	withMentioned := decodeThing(fmt.Sprintf(`{
		"thread": "oc_wave1",
		"kind": "mention",
		"title": "Release Group",
		"sender": "Bob",
		"preview": "@Alex Chen please review the rollout",
		"last_text": "@Alex Chen please review the rollout",
		"mentioned": true,
		"at": %q,
		"last": "102",
		"tags": [{"key": "chat", "value": "oc_wave1", "name": "Release Group"}]
	}`, now.Add(time.Second).Format(time.RFC3339)))
	hHit.Service.inbox.Hold()
	hHit.Service.inbox.applyConnector("larkx", "LarkX", []connector.InboxThing{withMentioned}, now.Add(time.Second))
	itHit := hHit.Service.inbox.look().Items()[connectorInboxItemID("larkx", withMentioned.Thread, withMentioned.Last)]
	hHit.Service.inbox.Release()
	if itHit == nil || len(itHit.CapturedMoves()) != 1 {
		t.Fatalf("expected 1 captured external event with mentioned=true, got %+v", itHit)
	}
	ev := itHit.CapturedMoves()[0]
	if !slices.Contains(ev.Mentions, w.ExternalMentionMe) {
		t.Fatalf("captured event mentions = %v, want %q", ev.Mentions, w.ExternalMentionMe)
	}
	if !taskapp.ExternalFilterMatches(filter, ev) {
		t.Fatalf("mentions=[me] filter failed to match display-name event with structured mentioned=true: %+v", ev)
	}
}

// End-to-end verification for Round-1 P1-06: when LarkX recovers an earlier verified display-name @mention (101)
// behind an ordinary follow-up (102), MentionEvents preserves 101 independently for watch_source(mentions=["me"])
// in both single-collect and already-open-item recovery paths, keeps 102 unmarked, and deduplicates 101 on repeat polls.
func TestLarkXRecoveredMentionEventTriggersWatchAndDeduplicates(t *testing.T) {
	decodeThing := func(raw string) connector.InboxThing {
		var thing connector.InboxThing
		if err := json.Unmarshal([]byte(raw), &thing); err != nil {
			t.Fatalf("unmarshal connector InboxThing: %v", err)
		}
		return thing
	}

	filter := &w.ExternalPreFilter{Mentions: []string{"me"}}
	now := time.Now().UTC().Truncate(time.Second)

	recoveredPayload := fmt.Sprintf(`{
		"thread": "oc_wave1_rec",
		"kind": "mention",
		"title": "Core Group",
		"sender": "Bob",
		"preview": "ordinary follow-up",
		"last_text": "ordinary follow-up",
		"at": %q,
		"last": "102",
		"mention_events": [{
			"id": "101",
			"sender": "Alice",
			"sender_id": "u_a",
			"text": "@Alex Chen urgent blocker",
			"at": %q
		}],
		"tags": [{"key": "chat", "value": "oc_wave1_rec", "name": "Core Group"}]
	}`, now.Format(time.RFC3339), now.Add(-10*time.Second).Format(time.RFC3339))

	// Case A: Single inbox_collect after recovering 101 behind 102.
	hSingle := newInboxHub(t)
	hSingle.Service.inbox.externalCapture = true
	thing := decodeThing(recoveredPayload)
	hSingle.Service.inbox.Hold()
	hSingle.Service.inbox.applyConnector("larkx", "LarkX", []connector.InboxThing{thing}, now)
	itSingle := hSingle.Service.inbox.look().Items()[connectorInboxItemID("larkx", thing.Thread, thing.Last)]
	hSingle.Service.inbox.Release()
	if itSingle == nil {
		t.Fatalf("expected open InboxItem for recovered mention")
	}
	moves := itSingle.CapturedMoves()
	var matched101, matched102 bool
	for _, ev := range moves {
		if ev.Cursor == "101" && taskapp.ExternalFilterMatches(filter, ev) {
			matched101 = true
		}
		if ev.Cursor == "102" && taskapp.ExternalFilterMatches(filter, ev) {
			matched102 = true
		}
	}
	if !matched101 {
		t.Fatalf("expected mentions=[me] watch to match recovered mention event 101, moves=%+v", moves)
	}
	if matched102 {
		t.Fatalf("ordinary follow-up 102 must stay unmarked and must not match mentions=[me], moves=%+v", moves)
	}

	// Case B: Poll 1 collected 102 before 101 was recovered; Poll 2 delivers 101 via mention_events; Poll 3 deduplicates.
	hTwoPoll := newInboxHub(t)
	hTwoPoll.Service.inbox.externalCapture = true
	beforeRecovery := decodeThing(fmt.Sprintf(`{
		"thread": "oc_wave1_rec",
		"kind": "group",
		"title": "Core Group",
		"sender": "Bob",
		"preview": "ordinary follow-up",
		"last_text": "ordinary follow-up",
		"at": %q,
		"last": "102",
		"tags": [{"key": "chat", "value": "oc_wave1_rec", "name": "Core Group"}]
	}`, now.Format(time.RFC3339)))
	itemID := connectorInboxItemID("larkx", beforeRecovery.Thread, beforeRecovery.Last)

	hTwoPoll.Service.inbox.Hold()
	hTwoPoll.Service.inbox.applyConnector("larkx", "LarkX", []connector.InboxThing{beforeRecovery}, now)
	itTwo := hTwoPoll.Service.inbox.look().Items()[itemID]
	poll1Moves := slices.Clone(itTwo.CapturedMoves())
	itTwo.RouteChecked(nil)
	hTwoPoll.Service.inbox.Release()
	for _, ev := range poll1Moves {
		if taskapp.ExternalFilterMatches(filter, ev) {
			t.Fatalf("poll 1 ordinary follow-up unexpectedly matched mentions=[me]: %+v", ev)
		}
	}

	// Poll 2: 101 recovered while open item is already at last="102".
	hTwoPoll.Service.inbox.Hold()
	changed2 := hTwoPoll.Service.inbox.applyConnector("larkx", "LarkX", []connector.InboxThing{thing}, now.Add(time.Second))
	poll2Moves := slices.Clone(hTwoPoll.Service.inbox.look().Items()[itemID].CapturedMoves())
	hTwoPoll.Service.inbox.look().Items()[itemID].RouteChecked(nil)
	hTwoPoll.Service.inbox.Release()
	if len(changed2) == 0 || len(poll2Moves) == 0 {
		t.Fatalf("poll 2 failed to capture recovered mention 101 on already-open item: changed=%d moves=%+v", len(changed2), poll2Moves)
	}
	if !slices.ContainsFunc(poll2Moves, func(ev w.ExternalInboxEvent) bool {
		return ev.Cursor == "101" && taskapp.ExternalFilterMatches(filter, ev)
	}) {
		t.Fatalf("poll 2 captured moves did not match mentions=[me] for 101: %+v", poll2Moves)
	}

	// Poll 3: repeating the exact same payload must deduplicate 101 and produce zero new captured moves.
	hTwoPoll.Service.inbox.Hold()
	changed3 := hTwoPoll.Service.inbox.applyConnector("larkx", "LarkX", []connector.InboxThing{thing}, now.Add(2*time.Second))
	poll3Moves := slices.Clone(hTwoPoll.Service.inbox.look().Items()[itemID].CapturedMoves())
	hTwoPoll.Service.inbox.Release()
	if len(changed3) != 0 || len(poll3Moves) != 0 {
		t.Fatalf("poll 3 failed to deduplicate mention event 101: changed=%d moves=%+v", len(changed3), poll3Moves)
	}
}

// Regression test for Wave 2 Fix 1:
// 1. Editing an already-open ordinary message to add @me updates the open item and fires watch_source(mentions=["me"]) once.
// 2. Unrelated edits (ordinary typo fix or follow-up typo fix after @me) do NOT spuriously trigger mentions=["me"].
// 3. Editing an already-filed non-mention message to add @me re-opens cleanly once without looping on repeat polls.
// 4. A brand-new item born from an edit-added @me emits exactly one watch event (no double-firing).
func TestLarkXEditAddedMentionTriggersWatchOnceAndIgnoresUnrelatedEdits(t *testing.T) {
	decodeThing := func(raw string) connector.InboxThing {
		var thing connector.InboxThing
		if err := json.Unmarshal([]byte(raw), &thing); err != nil {
			t.Fatalf("unmarshal connector InboxThing: %v", err)
		}
		return thing
	}

	filter := &w.ExternalPreFilter{Mentions: []string{"me"}}
	now := time.Now().UTC().Truncate(time.Second)

	// Case A: Already-open ordinary message at last="101" -> unrelated typo edit -> edit adding @me -> follow-up typo edit.
	hOpen := newInboxHub(t)
	hOpen.Service.inbox.externalCapture = true

	initial := decodeThing(fmt.Sprintf(`{
		"thread": "oc_w2_open",
		"kind": "group",
		"title": "Eng Group",
		"sender": "Alice",
		"preview": "draft update",
		"context": "Alice: draft update",
		"last_text": "draft update",
		"at": %q,
		"last": "101",
		"tags": [{"key": "chat", "value": "oc_w2_open", "name": "Eng Group"}]
	}`, now.Format(time.RFC3339)))
	itemID := connectorInboxItemID("larkx", initial.Thread, initial.Last)

	hOpen.Service.inbox.Hold()
	hOpen.Service.inbox.applyConnector("larkx", "LarkX", []connector.InboxThing{initial}, now)
	it := hOpen.Service.inbox.look().Items()[itemID]
	moves1 := slices.Clone(it.CapturedMoves())
	it.RouteChecked(nil)
	hOpen.Service.inbox.Release()
	for _, ev := range moves1 {
		if taskapp.ExternalFilterMatches(filter, ev) {
			t.Fatalf("initial ordinary message unexpectedly matched mentions=[me]: %+v", ev)
		}
	}

	// Unrelated edit (typo fix, still no @me) must update preview/context without firing mentions=[me].
	unrelatedEdit := decodeThing(fmt.Sprintf(`{
		"thread": "oc_w2_open",
		"kind": "group",
		"title": "Eng Group",
		"sender": "Alice",
		"preview": "draft update fixed",
		"context": "Alice: draft update fixed",
		"last_text": "draft update fixed",
		"at": %q,
		"last": "101",
		"tags": [{"key": "chat", "value": "oc_w2_open", "name": "Eng Group"}]
	}`, now.Format(time.RFC3339)))
	hOpen.Service.inbox.Hold()
	hOpen.Service.inbox.applyConnector("larkx", "LarkX", []connector.InboxThing{unrelatedEdit}, now.Add(time.Second))
	movesUnrelated := slices.Clone(hOpen.Service.inbox.look().Items()[itemID].CapturedMoves())
	previewUnrelated := hOpen.Service.inbox.look().Items()[itemID].Preview
	hOpen.Service.inbox.Release()
	if previewUnrelated != "draft update fixed" {
		t.Fatalf("unrelated edit did not refresh preview: got %q", previewUnrelated)
	}
	if len(movesUnrelated) != 0 {
		t.Fatalf("unrelated edit must not fire external watch moves: %+v", movesUnrelated)
	}

	// Edit adds @me to the already-open message (last still "101", mention_events carries "101:mention").
	addedMention := decodeThing(fmt.Sprintf(`{
		"thread": "oc_w2_open",
		"kind": "mention",
		"title": "Eng Group",
		"sender": "Alice",
		"preview": "@Alex please review",
		"context": "Alice: @Alex please review",
		"last_text": "@Alex please review",
		"mentioned": true,
		"at": %q,
		"last": "101",
		"mention_events": [{
			"id": "101:mention",
			"sender": "Alice",
			"sender_id": "u_a",
			"text": "@Alex please review",
			"at": %q
		}],
		"tags": [{"key": "chat", "value": "oc_w2_open", "name": "Eng Group"}]
	}`, now.Format(time.RFC3339), now.Format(time.RFC3339)))
	hOpen.Service.inbox.Hold()
	changedEdit := hOpen.Service.inbox.applyConnector("larkx", "LarkX", []connector.InboxThing{addedMention}, now.Add(2*time.Second))
	openItem := hOpen.Service.inbox.look().Items()[itemID]
	movesEdit := slices.Clone(openItem.CapturedMoves())
	kindAfter := openItem.Kind
	previewAfter := openItem.Preview
	openItem.RouteChecked(nil)
	hOpen.Service.inbox.Release()
	if len(changedEdit) == 0 || kindAfter != "mention" || previewAfter != "@Alex please review" {
		t.Fatalf("edit-added @me did not update open item: changed=%d kind=%q preview=%q", len(changedEdit), kindAfter, previewAfter)
	}
	var matched int
	for _, ev := range movesEdit {
		if ev.Cursor == "101:mention" && taskapp.ExternalFilterMatches(filter, ev) {
			matched++
		}
	}
	if matched != 1 {
		t.Fatalf("expected exactly 1 watch match for edit-added @me 101:mention, got %d (moves=%+v)", matched, movesEdit)
	}

	// Follow-up typo edit while still @me must deduplicate "101:mention" and fire 0 watch moves.
	followTypo := decodeThing(fmt.Sprintf(`{
		"thread": "oc_w2_open",
		"kind": "mention",
		"title": "Eng Group",
		"sender": "Alice",
		"preview": "@Alex please review ASAP",
		"context": "Alice: @Alex please review ASAP",
		"last_text": "@Alex please review ASAP",
		"mentioned": true,
		"at": %q,
		"last": "101",
		"mention_events": [{
			"id": "101:mention",
			"sender": "Alice",
			"sender_id": "u_a",
			"text": "@Alex please review ASAP",
			"at": %q
		}],
		"tags": [{"key": "chat", "value": "oc_w2_open", "name": "Eng Group"}]
	}`, now.Format(time.RFC3339), now.Format(time.RFC3339)))
	hOpen.Service.inbox.Hold()
	hOpen.Service.inbox.applyConnector("larkx", "LarkX", []connector.InboxThing{followTypo}, now.Add(3*time.Second))
	movesFollow := slices.Clone(hOpen.Service.inbox.look().Items()[itemID].CapturedMoves())
	hOpen.Service.inbox.Release()
	if len(movesFollow) != 0 {
		t.Fatalf("follow-up edit after @me re-fired watch spuriously: %+v", movesFollow)
	}

	// Case B: Already-filed ordinary item edited to add @me opens cleanly once and never loops.
	hDone := newInboxHub(t)
	hDone.Service.inbox.externalCapture = true
	doneOrig := decodeThing(fmt.Sprintf(`{
		"thread": "oc_w2_done",
		"kind": "group",
		"title": "Ops Group",
		"sender": "Bob",
		"preview": "ordinary notice",
		"context": "Bob: ordinary notice",
		"last_text": "ordinary notice",
		"at": %q,
		"last": "201",
		"tags": [{"key": "chat", "value": "oc_w2_done", "name": "Ops Group"}]
	}`, now.Format(time.RFC3339)))
	doneOrigID := connectorInboxItemID("larkx", doneOrig.Thread, doneOrig.Last)
	hDone.Service.inbox.Hold()
	hDone.Service.inbox.applyConnector("larkx", "LarkX", []connector.InboxThing{doneOrig}, now)
	hDone.Service.inbox.File(hDone.Service.inbox.look().Items()[doneOrigID], now.Add(time.Second), "read")
	hDone.Service.inbox.Release()

	doneEdited := decodeThing(fmt.Sprintf(`{
		"thread": "oc_w2_done",
		"kind": "mention",
		"title": "Ops Group",
		"sender": "Bob",
		"preview": "@Alex handle this",
		"context": "Bob: @Alex handle this",
		"last_text": "@Alex handle this",
		"mentioned": true,
		"at": %q,
		"last": "201",
		"mention_events": [{
			"id": "201:mention",
			"sender": "Bob",
			"sender_id": "u_b",
			"text": "@Alex handle this",
			"at": %q
		}],
		"tags": [{"key": "chat", "value": "oc_w2_done", "name": "Ops Group"}]
	}`, now.Format(time.RFC3339), now.Format(time.RFC3339)))
	reopenID := connectorInboxItemID("larkx", doneEdited.Thread, "201:mention")
	hDone.Service.inbox.Hold()
	hDone.Service.inbox.applyConnector("larkx", "LarkX", []connector.InboxThing{doneEdited}, now.Add(2*time.Second))
	reopened := hDone.Service.inbox.look().Items()[reopenID]
	var doneMoves []w.ExternalInboxEvent
	if reopened != nil {
		doneMoves = slices.Clone(reopened.CapturedMoves())
		reopened.RouteChecked(nil)
		hDone.Service.inbox.File(reopened, now.Add(3*time.Second), "read")
	}
	hDone.Service.inbox.Release()
	if reopened == nil {
		t.Fatalf("expected edit-added @me on previously filed ordinary item to open new item %s", reopenID)
	}
	if count := func() int {
		n := 0
		for _, ev := range doneMoves {
			if taskapp.ExternalFilterMatches(filter, ev) {
				n++
			}
		}
		return n
	}(); count != 1 {
		t.Fatalf("expected exactly 1 watch match on reopened edit-added @me, got %d (moves=%+v)", count, doneMoves)
	}
	// Repeat poll after reopened item was filed must not re-create or re-trigger.
	hDone.Service.inbox.Hold()
	changedRepeat := hDone.Service.inbox.applyConnector("larkx", "LarkX", []connector.InboxThing{doneEdited}, now.Add(4*time.Second))
	hDone.Service.inbox.Release()
	if len(changedRepeat) != 0 {
		t.Fatalf("repeat poll after reopened item was filed must be a no-op, got %d changes", len(changedRepeat))
	}

	// Case C (W2-R1-06): Brand-new muted-group item created directly from edit-added @me emits exactly 1 watch event
	// with canonical durable event key "301:mention", so assistant restart replay hashes identically and never double-fires.
	hBrandNew := newInboxHub(t)
	hBrandNew.Service.inbox.externalCapture = true
	mutedEdit := decodeThing(fmt.Sprintf(`{
		"thread": "oc_w2_muted",
		"kind": "mention",
		"title": "Muted Group",
		"sender": "Cara",
		"preview": "@Alex urgent",
		"context": "Cara: @Alex urgent",
		"last_text": "@Alex urgent",
		"mentioned": true,
		"at": %q,
		"last": "301",
		"mention_events": [{
			"id": "301:mention",
			"sender": "Cara",
			"sender_id": "u_c",
			"text": "@Alex urgent",
			"at": %q
		}],
		"tags": [{"key": "chat", "value": "oc_w2_muted", "name": "Muted Group"}]
	}`, now.Format(time.RFC3339), now.Format(time.RFC3339)))
	mutedID := connectorInboxItemID("larkx", mutedEdit.Thread, "301:mention")
	hBrandNew.Service.inbox.Hold()
	hBrandNew.Service.inbox.applyConnector("larkx", "LarkX", []connector.InboxThing{mutedEdit}, now)
	itMuted := hBrandNew.Service.inbox.look().Items()[mutedID]
	if itMuted == nil {
		t.Fatalf("expected brand-new edit-added @me item keyed at %s", mutedID)
	}
	mutedMoves := slices.Clone(itMuted.CapturedMoves())
	itMuted.RouteChecked(nil)
	hBrandNew.Service.inbox.Release()
	var mutedMatches []w.ExternalInboxEvent
	for _, ev := range mutedMoves {
		if taskapp.ExternalFilterMatches(filter, ev) {
			mutedMatches = append(mutedMatches, ev)
		}
	}
	if len(mutedMatches) != 1 || mutedMatches[0].EventID != "301:mention" {
		t.Fatalf("brand-new muted-group edit-added @me must emit 1 canonical 301:mention match, got %+v", mutedMatches)
	}
	// Simulate assistant restart (empty in-memory seenMentionEvents) while item stays open: any re-captured event
	// must hash to the exact same durable Key as first admission so Postgres deduplicates it.
	hBrandNew.Service.inbox.Hold()
	hBrandNew.Service.inbox.seenMentionEvents = nil
	hBrandNew.Service.inbox.applyConnector("larkx", "LarkX", []connector.InboxThing{mutedEdit}, now.Add(time.Second))
	replayMoves := slices.Clone(hBrandNew.Service.inbox.look().Items()[mutedID].CapturedMoves())
	hBrandNew.Service.inbox.look().Items()[mutedID].RouteChecked(nil)
	hBrandNew.Service.inbox.File(hBrandNew.Service.inbox.look().Items()[mutedID], now.Add(2*time.Second), "read")
	hBrandNew.Service.inbox.seenMentionEvents = nil
	changedAfterRestartFile := hBrandNew.Service.inbox.applyConnector("larkx", "LarkX", []connector.InboxThing{mutedEdit}, now.Add(3*time.Second))
	hBrandNew.Service.inbox.Release()
	for _, ev := range replayMoves {
		if ev.Key != mutedMatches[0].Key {
			t.Fatalf("restart replay produced different durable Key %q != %q (would double-fire watch)", ev.Key, mutedMatches[0].Key)
		}
	}
	if len(changedAfterRestartFile) != 0 {
		t.Fatalf("filed 301:mention item reopened after restart: changed=%d", len(changedAfterRestartFile))
	}

	// Case D (W2-R1-03): Editing an EARLIER message (100 behind 101) reopens a filed thread cleanly once.
	hEarlier := newInboxHub(t)
	hEarlier.Service.inbox.externalCapture = true
	filed101 := decodeThing(fmt.Sprintf(`{
		"thread": "oc_w2_earlier",
		"kind": "group",
		"title": "Earlier Edit Group",
		"sender": "Dan",
		"preview": "ordinary 101",
		"context": "Alice: ordinary 100\nDan: ordinary 101",
		"last_text": "ordinary 101",
		"at": %q,
		"last": "101",
		"tags": [{"key": "chat", "value": "oc_w2_earlier", "name": "Earlier Edit Group"}]
	}`, now.Format(time.RFC3339)))
	filed101ID := connectorInboxItemID("larkx", filed101.Thread, filed101.Last)
	hEarlier.Service.inbox.Hold()
	hEarlier.Service.inbox.applyConnector("larkx", "LarkX", []connector.InboxThing{filed101}, now)
	hEarlier.Service.inbox.File(hEarlier.Service.inbox.look().Items()[filed101ID], now.Add(time.Second), "read")
	hEarlier.Service.inbox.Release()

	earlierEdited := decodeThing(fmt.Sprintf(`{
		"thread": "oc_w2_earlier",
		"kind": "mention",
		"title": "Earlier Edit Group",
		"sender": "Dan",
		"preview": "ordinary 101",
		"context": "Alice: @Alex edited 100\nDan: ordinary 101",
		"last_text": "ordinary 101",
		"at": %q,
		"last": "101",
		"mention_events": [{
			"id": "100:mention",
			"sender": "Alice",
			"sender_id": "u_a",
			"text": "@Alex edited 100",
			"at": %q
		}],
		"tags": [{"key": "chat", "value": "oc_w2_earlier", "name": "Earlier Edit Group"}]
	}`, now.Add(2*time.Second).Format(time.RFC3339), now.Add(-10*time.Second).Format(time.RFC3339)))
	reopen100ID := connectorInboxItemID("larkx", earlierEdited.Thread, "100:mention")
	hEarlier.Service.inbox.Hold()
	hEarlier.Service.inbox.applyConnector("larkx", "LarkX", []connector.InboxThing{earlierEdited}, now.Add(2*time.Second))
	reopened100 := hEarlier.Service.inbox.look().Items()[reopen100ID]
	var earlierMoves []w.ExternalInboxEvent
	if reopened100 != nil {
		earlierMoves = slices.Clone(reopened100.CapturedMoves())
		reopened100.RouteChecked(nil)
		hEarlier.Service.inbox.File(reopened100, now.Add(3*time.Second), "read")
	}
	hEarlier.Service.inbox.seenMentionEvents = nil
	changedAfterEarlierFile := hEarlier.Service.inbox.applyConnector("larkx", "LarkX", []connector.InboxThing{earlierEdited}, now.Add(4*time.Second))
	hEarlier.Service.inbox.Release()
	if reopened100 == nil {
		t.Fatalf("editing earlier message 100 behind 101 failed to reopen filed thread (want item %s)", reopen100ID)
	}
	var earlierMatchCount int
	for _, ev := range earlierMoves {
		if ev.Cursor == "100:mention" && taskapp.ExternalFilterMatches(filter, ev) {
			earlierMatchCount++
		}
	}
	if earlierMatchCount != 1 {
		t.Fatalf("expected exactly 1 watch match for earlier edit-added mention 100:mention, got %d (moves=%+v)", earlierMatchCount, earlierMoves)
	}
	if len(changedAfterEarlierFile) != 0 {
		t.Fatalf("reopened earlier-edit item looped after filing + restart: changed=%d", len(changedAfterEarlierFile))
	}
}

// Regression test for Wave 2 W2-R1-02: recalling the current open cursor (101) replaces stale recalled
// content with surviving message 100 without treating 100 as new activity or incrementing Count,
// while ordinary older notifications without recalled_cursors still do not rewind open items.
func TestLarkXRecallingLatestCursorReplacesStaleOpenItemWithoutNewActivity(t *testing.T) {
	decodeThing := func(raw string) connector.InboxThing {
		var thing connector.InboxThing
		if err := json.Unmarshal([]byte(raw), &thing); err != nil {
			t.Fatalf("unmarshal connector InboxThing: %v", err)
		}
		return thing
	}

	now := time.Now().UTC().Truncate(time.Second)
	h := newInboxHub(t)
	h.Service.inbox.externalCapture = true

	open101 := decodeThing(fmt.Sprintf(`{
		"thread": "oc_w2_rec_latest",
		"kind": "mention",
		"title": "Normal Group",
		"sender": "Alice",
		"preview": "@Alex confidential 101",
		"context": "Bob: earlier 100\nAlice: @Alex confidential 101",
		"last_text": "@Alex confidential 101",
		"mentioned": true,
		"at": %q,
		"last": "101",
		"tags": [{"key": "chat", "value": "oc_w2_rec_latest", "name": "Normal Group"}]
	}`, now.Format(time.RFC3339)))
	itemID := connectorInboxItemID("larkx", open101.Thread, open101.Last)

	h.Service.inbox.Hold()
	h.Service.inbox.applyConnector("larkx", "LarkX", []connector.InboxThing{open101}, now)
	it := h.Service.inbox.look().Items()[itemID]
	it.RouteChecked(nil)
	origCount := it.Count
	h.Service.inbox.Release()

	// An older notification WITHOUT recalled_cursors must NOT rewind the open item.
	staleOlder := decodeThing(fmt.Sprintf(`{
		"thread": "oc_w2_rec_latest",
		"kind": "group",
		"title": "Normal Group",
		"sender": "Bob",
		"preview": "earlier 100",
		"context": "Bob: earlier 100",
		"last_text": "earlier 100",
		"at": %q,
		"last": "100",
		"tags": [{"key": "chat", "value": "oc_w2_rec_latest", "name": "Normal Group"}]
	}`, now.Add(-10*time.Second).Format(time.RFC3339)))
	h.Service.inbox.Hold()
	h.Service.inbox.applyConnector("larkx", "LarkX", []connector.InboxThing{staleOlder}, now.Add(time.Second))
	stillLast := h.Service.inbox.look().Items()[itemID].Last
	h.Service.inbox.Release()
	if stillLast != "101" {
		t.Fatalf("older notification without recalled_cursors rewound item to %q", stillLast)
	}

	// Explicit recall of cursor 101 replaces stale recalled content with surviving 100 cleanly.
	afterRecall := decodeThing(fmt.Sprintf(`{
		"thread": "oc_w2_rec_latest",
		"kind": "group",
		"title": "Normal Group",
		"sender": "Bob",
		"preview": "earlier 100",
		"context": "Bob: earlier 100",
		"last_text": "earlier 100",
		"at": %q,
		"last": "100",
		"recalled_cursors": ["101"],
		"tags": [{"key": "chat", "value": "oc_w2_rec_latest", "name": "Normal Group"}]
	}`, now.Add(-10*time.Second).Format(time.RFC3339)))
	h.Service.inbox.Hold()
	changed := h.Service.inbox.applyConnector("larkx", "LarkX", []connector.InboxThing{afterRecall}, now.Add(2*time.Second))
	updated := h.Service.inbox.look().Items()[itemID]
	moves := slices.Clone(updated.CapturedMoves())
	gotLast, gotKind, gotPreview, gotCount := updated.Last, updated.Kind, updated.Preview, updated.Count
	h.Service.inbox.Release()
	if len(changed) == 0 || gotLast != "100" || gotKind != "group" || gotPreview != "earlier 100" {
		t.Fatalf("recalled cursor 101 was not replaced cleanly: changed=%d last=%q kind=%q preview=%q", len(changed), gotLast, gotKind, gotPreview)
	}
	if gotCount != origCount {
		t.Fatalf("replacing recalled cursor incremented Count from %d to %d", origCount, gotCount)
	}
	if len(moves) != 0 {
		t.Fatalf("surviving earlier message 100 must not fire new watch activity: %+v", moves)
	}
}
