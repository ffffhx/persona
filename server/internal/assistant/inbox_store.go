package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/pushgrade"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
)

// inboxStore is the database's inbox (table inbox_items); a store without it keeps the inbox in memory. It keeps the
// done items for inboxKeepHistory (GET /api/v1/inbox/done pages them); the manager holds the open ones and those done
// within inboxForget.
type inboxStore interface {
	PutInboxItem(ctx context.Context, id string, data []byte, updatedAt time.Time, doneAt *time.Time) error
	// InboxItems hands each open item, and each one done since doneSince, to each (raw is valid only during the call).
	InboxItems(ctx context.Context, doneSince time.Time, each func(raw []byte) error) error
	// StoredInboxSources names every source retained, including completed items older than InboxItems holds.
	StoredInboxSources(ctx context.Context) ([]string, error)
	StoredInboxSourceLabels(ctx context.Context) ([]db.InboxSourceLabel, error)
	DoneInboxItems(ctx context.Context, q db.InboxDoneQuery) ([]db.InboxRow, error)
	DoneInboxDays(ctx context.Context, zone string, connectors bool) ([]db.InboxDay, error)
	DoneInboxItemsByID(ctx context.Context, ids []string) ([][]byte, error)
	PurgeInboxItems(ctx context.Context, doneBefore time.Time) (int64, error)
	DeleteInboxSource(ctx context.Context, source string, ids []string) ([]string, error)
}

func (s *Service) inboxDB() inboxStore {
	st, _ := s.store().(inboxStore)
	return st
}

// errInboxUnavailable: what the inbox keeps could not be read (CodeInboxUnavailable).
var errInboxUnavailable = &rpc.Error{Code: assistantwire.CodeInboxUnavailable, Message: "收件箱暂时读不到存着的内容，稍后再试"}

// inboxReady loads what the inbox keeps (its items and mutes) the first time anything needs it. A load that failed
// (the database did not answer) is errInboxUnavailable and is tried again the next time: until one goes through
// nothing is taken or written, so the items and mutes stored are not overwritten with what memory has.
func (s *Service) inboxReady(ctx context.Context) error {
	b := &s.inbox
	b.init()
	if b.loaded.Load() {
		return nil
	}
	b.loadMu.Lock()
	defer b.loadMu.Unlock()
	if b.loaded.Load() {
		return nil
	}
	if !s.loadInbox(ctx) {
		return errInboxUnavailable
	}
	syncExtRuleVis(ctx, s) // extension-created rules are judged by a live snapshot from the start, not an empty one
	b.loaded.Store(true)
	s.tellInboxNeedsYou() // the hub was told none while it was unread
	return nil
}

// inboxItemIsGroup reports whether the referenced item is from a group chat, including older Lark items.
func (s *Service) inboxItemIsGroup(ctx context.Context, id string) (bool, error) {
	if id == "" {
		return false, nil
	}
	if err := s.inboxReady(ctx); err != nil {
		return false, err
	}
	b := &s.inbox
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.isGroupLocked(id), nil
}

// inboxUp is inboxReady for a route: false when it answered 503 inbox_unavailable.
func (s *Service) inboxUp(w http.ResponseWriter, r *http.Request) bool {
	if err := s.inboxReady(r.Context()); err != nil {
		apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeInboxUnavailable, err)
		return false
	}
	return true
}

// loadInbox reads the items still remembered and the mutes; false when the database could not be read.
func (s *Service) loadInbox(ctx context.Context) bool {
	b := &s.inbox
	if !s.loadInboxMutes(ctx) || !s.loadInboxPolicies(ctx) || !s.loadInboxFolders(ctx) || !s.loadMailBaselines(ctx) {
		return false
	}
	st := s.inboxDB()
	if st == nil {
		return true
	}
	now := time.Now()
	s.purgeInboxHistory(ctx, st, now)
	// Each row is decoded straight from the driver's buffer (json.Unmarshal copies every string and json.RawMessage it
	// keeps), so the rows' bytes are never all held besides the items; nothing is taken in until the read has ended.
	var loaded []*InboxItem
	err := st.InboxItems(ctx, now.Add(-inboxForget), func(raw []byte) error {
		var it InboxItem
		if json.Unmarshal(raw, &it) == nil && it.ID != "" {
			loaded = append(loaded, &it)
		}
		return nil
	})
	if err != nil {
		s.logf("inbox: load: %v", err)
		return false
	}
	cfg := s.inboxConfig(ctx)
	b.knowExtensions(cfg.Extensions)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.larkAccount = cfg.LarkAccount
	for _, it := range loaded {
		if _, have := b.items[it.ID]; have {
			continue // newer in memory than in the database
		}
		b.stored(it)
		b.publishItem(it.ID, it)
	}
	return true
}

// stored brings an item read from the database up to what the inbox holds now, under b.mu: the Lark account the apps
// pass for it, and what rows from before arrivals and chains lack.
func (b *inboxBook) stored(it *InboxItem) {
	b.larkRequestAccount(it)
	// Normalize historical reservations in memory only. No startup writes, stops or work.
	if a := it.Agent; !it.open() && a != nil && (a.State == AgentRunning || a.State == AgentQueued || it.Handling != nil && (it.Handling.State == HandlingLooking || it.Handling.State == HandlingAgent)) {
		it.retireTurn(false)
	}
	for _, a := range it.SuggestionAttempts {
		if a != nil && a.Status == suggestionSending {
			// No process-local sender survived loading this row. The original identity stays reserved, but its
			// delivery must be checked in the source rather than retried under a new caller UUID.
			a.Status, a.Retryable, a.active = suggestionUnknown, false, false
		}
	}
	if it.ArrivedOf == "" { // stored before arrivals were stamped
		it.ArrivedOf, it.ArrivedAt = it.Last, it.UpdatedAt
		it.timing.Unobserved(it.Last)
	}
	if len(it.Chain) == 0 { // stored before chains: received and triaged, from its fields
		it.Chain = synthesizedChain(b.userLang(), it)
		it.ChainSeq = len(it.Chain)
	}
	// Loading a previously linked item is not a new message. Resume the process-local signal cursor at the
	// stored snapshot; new batches collected after loading still change Last and reach the supervisor.
	if a := it.Agent; a != nil && a.TodoID != "" {
		_, a.signaled = receivedSince(it, 0, false)
		a.signaledOf = it.Last
	}
}

// purgeInboxHistory deletes the items done more than inboxKeepHistory ago: at load, then from the rounds at most every
// inboxPurgeEvery. One that fails is only logged; the next one deletes them.
func (s *Service) purgeInboxHistory(ctx context.Context, st inboxStore, now time.Time) {
	b := &s.inbox
	b.mu.Lock()
	due := now.Sub(b.purgedAt) >= inboxPurgeEvery
	if due {
		b.purgedAt = now
	}
	b.mu.Unlock()
	if !due {
		return
	}
	if _, err := st.PurgeInboxItems(ctx, now.Add(-inboxKeepHistory)); err != nil {
		s.logf("inbox: purge the done items past %s: %v", inboxKeepHistory, err)
	}
}

// saveInbox persists changed items and tells the hub (it tells the extensions and the apps). It returns the ids
// whose rows could not be written (the in-memory state of those is the caller's to roll back: with saveInboxUndo).
func (s *Service) saveInbox(ctx context.Context, changed []*InboxItem) map[string]bool {
	return s.saveInboxUndo(ctx, changed, nil)
}

// saveInboxUndo is saveInbox with the rollback of what could not be written: undo runs with the failed ids, b.mu
// held, before the next save may start. Undone after b.saving, a save queued behind the failed one (the store back
// by then) would write the change first and the undo would leave memory behind the row until a restart (#4924).
func (s *Service) saveInboxUndo(ctx context.Context, changed []*InboxItem, undo func(failed map[string]bool)) map[string]bool {
	return s.saveInboxPrepared(ctx, changed, nil, undo)
}

// saveInboxPrepared can stage a detached row and publish its committed effects under mu before saving is released.
// prepare runs under mu; finish runs there after the store answers, including when every row succeeded. Every change
// of an item reaches the database here, so this is also where GET /api/v1/inbox forgets the changed items' kept bytes
// (inbox_list_memo.go): first, before waiting for another save, so a GET meanwhile lists what memory holds; as the rows
// are taken; and after finish, which may undo a change.
func (s *Service) saveInboxPrepared(ctx context.Context, changed []*InboxItem, prepare func(*InboxItem) *InboxItem, finish func(map[string]bool)) map[string]bool {
	return s.saveInboxRows(ctx, changed, nil, prepare, finish, nil, false, nil)
}

func (s *Service) saveInboxRows(ctx context.Context, changed, silent []*InboxItem, prepare func(*InboxItem) *InboxItem, finish func(map[string]bool), merge map[string]InboxItem, replay bool, receipt *inboxreconcile.WriteReceipt) map[string]bool {
	visible := len(changed)
	changed = append(changed, silent...)
	b := &s.inbox
	source, post := ctx.Value(inboxPostConversation{}).([2]string)
	if len(changed) == 0 {
		return nil
	}
	b.mu.Lock()
	b.forgetListed(changed)
	b.mu.Unlock()
	if !b.loaded.Load() { // not read yet: what is stored stays as it is (inboxReady)
		if merge != nil {
			b.saving.Unlock()
		}
		s.logf("inbox: %d changed items not saved: what is stored was not read", len(changed))
		return nil
	}
	var told []assistantwire.InboxChangedItem
	if merge == nil {
		b.saving.Lock()
	} // merge takes the save lock before changing any member
	var rollback []db.InboxRow
	decisions := map[*InboxItem]<-chan struct{}{}
	b.mu.Lock()
	b.forgetListed(changed)
	rows := make([]db.InboxRow, 0, len(changed))
	events := map[string][]assistantwire.ExternalInboxEvent{}
	now := time.Now()
	for i, it := range changed {
		if current := b.items[it.ID]; current != it {
			if !post || prepare == nil || it.Source != inboxPostSource || it.Kind != inboxPostKind {
				continue // generic saves still refuse forgotten/replaced rows; only a typed post stages a detached candidate
			}
		}
		it.arrived(now)
		row := it
		if prepare != nil {
			row = prepare(it)
		} else {
			row, _ = b.filingSnapshot(it, nil)
		}
		if post {
			row.arrived(now) // the staged post, never the previously committed row
		}
		if i < visible && !it.externalChecking && len(it.externalMoves) != 0 {
			events[it.ID] = slices.Clone(it.externalMoves)
		}
		if done := b.closing.Decision(it); done != nil && row.DoneAt == it.DoneAt && row.MergedInto == it.MergedInto {
			decisions[it] = done
		}
		if merge != nil {
			prev := merge[it.ID]
			raw, _ := json.Marshal(&prev)
			rollback = append(rollback, db.InboxRow{ID: it.ID, Data: raw, UpdatedAt: prev.UpdatedAt, DoneAt: prev.DoneAt})
		}
		raw, _ := json.Marshal(row)
		receipt.Snapshot(row.SuggestSeq, len(changed) == 1 && len(raw) > 0)
		rows = append(rows, db.InboxRow{ID: row.ID, Data: raw, UpdatedAt: row.UpdatedAt, DoneAt: row.DoneAt})
		if i < min(visible, 50) { // a first round's hundreds: the plugin reads the inbox if it wants them all
			told = append(told, assistantwire.InboxChangedItem{ID: it.ID, Source: it.Source, Kind: it.Kind, Title: it.Title})
		}
	}
	b.mu.Unlock()
	if len(rows) == 0 {
		b.saving.Unlock()
		return nil
	}
	var failed map[string]bool
	if st := s.inboxDB(); st != nil {
		routing, _ := st.(externalInboxStore)
		failed = inboxreconcile.PutRows(ctx, st, routing, source, post, s.logf, rollback, rows, events, now)
		receipt.Confirm(failed[rows[0].ID])
	}
	var plans []inboxautoagent.HardBrakeTarget
	released := false
	if finish != nil || len(events) != 0 || len(decisions) != 0 {
		b.mu.Lock()
		if finish != nil {
			finish(failed)
			b.forgetListed(changed)
		}
		plans, released = b.closing.Commit(decisions, failed, &b.hardBrakes, func(it *InboxItem) (string, bool, bool, *time.Time) {
			return it.ID, b.filing[it.ID] != nil, b.items[it.ID] == it && !it.open(), it.DoneAt
		}, func(id string) bool { return b.items[id] == nil || b.items[id].open() })
		for _, it := range changed {
			if sent := events[it.ID]; len(sent) > 0 && !failed[it.ID] {
				it.externalMoves = slices.DeleteFunc(it.externalMoves, func(e assistantwire.ExternalInboxEvent) bool {
					return slices.ContainsFunc(sent, func(saved assistantwire.ExternalInboxEvent) bool { return e.Key == saved.Key })
				})
			}
		}
		b.mu.Unlock()
	}
	b.saving.Unlock()
	if len(plans) > 0 {
		go executeInboxHardBrakes(context.WithoutCancel(ctx), s, plans)
	}
	if released && !replay {
		// A queue pass is global. Never propagate a request's guarded writer
		// (possibly a failed successor filing) into unrelated delivery receipts.
		s.handInbox(context.Background())
	}
	if len(failed) > 0 {
		// What was not stored is not announced: the apps would otherwise drop items the database still holds open.
		told = slices.DeleteFunc(told, func(i assistantwire.InboxChangedItem) bool { return failed[i.ID] })
	}
	if visible > 0 {
		s.inboxChanged(ctx, told)
	}
	if len(events) > 0 {
		s.wakeExternalInbox()
	}
	return failed
}

func (s *Service) wakeExternalInbox() {
	select {
	case s.inbox.externalWake <- struct{}{}:
	default:
	}
}

// inboxChanged tells the hub what changed (EventInboxChanged): it tells the extensions and the apps.
func (s *Service) inboxChanged(ctx context.Context, items []assistantwire.InboxChangedItem) {
	if items == nil {
		items = []assistantwire.InboxChangedItem{}
	}
	s.hub.InboxChanged(ctx, assistantwire.InboxChanged{Items: items})
	s.tellInboxNeedsYou()
	s.alertInboxNeedsYou(ctx)
}

// alertInboxNeedsYou starts a needs-you alert pass after an inbox change: the rules, the marker and the decisions it
// keeps are inboxcontext's (RunNeedsYouAlerts), the items, their lock and the push are handed to it here. Off unless the
// environment names a mode. It never holds its caller up: the pass runs on its own goroutine.
func (s *Service) alertInboxNeedsYou(ctx context.Context) {
	b, mode := &s.inbox, inboxcontext.ParseNeedsYouAlertMode(os.Getenv(inboxcontext.NeedsYouAlertEnv))
	if mode == inboxcontext.NeedsYouAlertModeOff || !b.loaded.Load() {
		return
	}
	ctx = context.WithoutCancel(ctx)
	quiet := inboxcontext.ParseNeedsYouAlertQuietList(os.Getenv(inboxcontext.NeedsYouAlertQuietEnv))
	since := func() time.Time { return b.alertPeriod.Since(ctx, s.store(), mode, s.born, time.Now(), s.logf) }
	go inboxcontext.RunNeedsYouAlerts(mode, quiet, since, inboxcontext.NeedsYouAlertInbox(&b.mu,
		func() map[string]*InboxItem { return b.items }, needsYouAlertView).
		Reads(time.Now, b.userLang, b.sourceName).
		Judges(func(it *InboxItem, owner string) bool { return isSelfAuthoredInboxItem(it, owner, nil) },
			func(it *InboxItem) bool { return b.mutedBy(it) != nil },
			func(it *InboxItem, since time.Time) bool {
				return inboxcontext.ChainStepSince(it.Chain, since, inboxChainStep,
					ChainSent, ChainSelfReplied, ChainConfirmed, ChainRejected, ChainInstructed, ChainDone, ChainReopened)
			}).
		Hides(func(now time.Time) map[string]bool {
			cutoff := now.Add(-inboxKeepDone)
			return b.larkDuplicates(cutoff, b.listedDoneCut(cutoff, true), true).hidden
		}).
		Notes(func(it *InboxItem) { b.listMemo.forget(it.ID) }). // the item is listed with the decision among its chain's entries
		Outside(func() string { return s.hello(ctx).Owner }, func(items []*InboxItem) { s.saveInbox(ctx, items) }).
		Hub(s.hub != nil, func(id string) bool { return s.notifyLog().ClaimOnce(ctx, id) },
			func(itemID string, n Notification) (string, string) { return pushInboxNeedsYouAlert(ctx, s, itemID, n) }))
}

// settleNeedsYouAlertPeriod settles the needs-you alert's period as the assistant starts: a process that starts with
// the alert off ends the period it finds, whatever comes into the inbox while it runs (inboxcontext.NeedsYouAlertPeriod).
func (s *Service) settleNeedsYouAlertPeriod(ctx context.Context) {
	mode := inboxcontext.ParseNeedsYouAlertMode(os.Getenv(inboxcontext.NeedsYouAlertEnv))
	s.inbox.alertPeriod.Since(ctx, s.store(), mode, s.born, time.Now(), s.logf)
}

// stopNeedsYouAlertPeriod tells the store what the next process reads of the period, as the assistant stops (Stops).
func (s *Service) stopNeedsYouAlertPeriod(ctx context.Context) {
	s.inbox.alertPeriod.Stops(ctx, s.store(), time.Now(), s.logf)
}

// needsYouAlertEntry is a needs-you alert decision as an item's listing shows it among its chain's entries.
func needsYouAlertEntry(id string, at time.Time, text, detail string) InboxChainEntry {
	return InboxChainEntry{ID: id, Kind: inboxcontext.NeedsYouAlertChain, At: at, Text: text, Detail: detail, Via: ViaAssistant}
}

// needsYouAlertView is what a needs-you alert pass reads of it. Under b.mu.
func needsYouAlertView(it *InboxItem) inboxcontext.NeedsYouAlertItem {
	return inboxcontext.NeedsYouAlertOf(it.ID, &it.NeedsYouAlert).Blocks(it.Lark, it.Group, it.Connector).
		Newest(it.Last).From(it.Source).OfKind(it.Kind).HasMail(it.Mail != nil).HasOtherBlock(it.Doc != nil || it.Moment != nil).
		InNeedsYou(it.status() == StatusAction && (it.tiered() || it.Suggestion != nil || it.Handling != nil)).
		Open(it.open()).ConversationTakes(it.handlesNewMessages()).
		Read(it.Read).Excluded(it.VisibilityExcluded).AutoAgent(it.Agent != nil && it.Agent.AutoAgentNotify != nil).
		Answered(it.OwnerResponse).SenderExternal(it.SenderExternal).Arrived(it.ArrivedAt).Updated(it.UpdatedAt).
		Titled(it.Title).SentBy(it.Sender).Previewed(it.Preview).Summarized(it.Summary)
}

// pushInboxNeedsYouAlert asks the hub for an alert's push through the one entry every push of the assistant's takes
// (pushResult) and writes it to the notifications log whatever became of it. It names P0 outside the owner's quiet
// hours and no level inside them (why: inboxcontext/needs_you_alert_pass.go). The record carries the item's id and
// the item's chain entry carries the record's: each is found from the other.
func pushInboxNeedsYouAlert(ctx context.Context, s *Service, itemID string, n Notification) (outcome, hubSaid string) {
	if _, quiet := autopullInQuietHours(s.settings(ctx), time.Now()); !quiet {
		n.Level = assistantwire.LevelP0
	}
	res, err := s.pushResult(withCard(ctx, cardInboxNeedsYou), n) // the card ledger counts it as an alert the owner subscribed to
	outcome, hubSaid = inboxcontext.NeedsYouAlertPushOutcome(err, pushgrade.Missed(res), res.Reason)
	s.notifyLog().Record(ctx, inboxcontext.NeedsYouAlertRecord(n, itemID, cardInboxNeedsYou, outcome, err, res.Held, res.Reason), false)
	return outcome, hubSaid
}

// inboxTeller is tellInboxNeedsYou's state, under inboxBook.needsYouMu: a teller runs (telling), and the inbox changed
// since it last counted (again). The teller reads s.hub through currentHub() (under s.hubMu), so a test can swap the
// hub while one runs (setHub); nothing else changes it after New.
type inboxTeller struct{ telling, again bool }

// tellInboxNeedsYou tells the hub how many open items are in "Needs you" (EventInboxNeedsYou), for the roster's
// inbox_needs_you: after every change (inboxChanged), once what is stored was first read (inboxReady), and after each
// handshake (BusHub.onHello). Nothing is told while the stored items are unread: the hub then shows no number.
//
// It never waits for the hub: one teller at a time counts and tells on its own goroutine, and a change that comes
// while it does is counted and told by it afterwards. So a save's tail is not held up by a connection that stalls,
// the counts reach the hub in the order they were counted, and the last one told is of the inbox as it is.
func (s *Service) tellInboxNeedsYou() {
	b := &s.inbox
	if !b.loaded.Load() {
		return
	}
	b.needsYouMu.Lock()
	if b.needsYou.telling {
		b.needsYou.again = true
		b.needsYouMu.Unlock()
		return
	}
	b.needsYou.telling = true
	b.needsYouMu.Unlock()
	hub := s.currentHub()
	go func() {
		for {
			n, unread, handoffs := 0, 0, false
			b.mu.Lock()
			cutoff := time.Now().Add(-inboxKeepDone)
			duplicates := b.larkDuplicates(cutoff, b.listedDoneCut(cutoff, true), true)
			for _, it := range b.items {
				if duplicates.hidden[it.ID] {
					continue
				}
				handoffs = handoffs || (len(it.Handoffs) > 0 && it.open())
				if it.status() == StatusAction {
					n++
					if !it.Read {
						unread++
					}
				}
			}
			b.mu.Unlock()
			_ = hub.Tell(assistantwire.EventInboxNeedsYou, assistantwire.InboxNeedsYou{Count: n, Unread: &unread, HasOpenHandoffs: &handoffs}) // an error: not connected, told at the handshake
			b.needsYouMu.Lock()
			if !b.needsYou.again {
				b.needsYou.telling = false
				b.needsYouMu.Unlock()
				return
			}
			b.needsYou.again = false
			b.needsYouMu.Unlock()
			hub = s.currentHub()
		}
	}()
}
