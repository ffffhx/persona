package assistant

import (
	"context"
	"net/http"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/pushgrade"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// What the rest of the assistant asks of the Inbox's stored items: the ledger's operations under the names their callers
// have, and the texts the user reads.

func (s *Service) inboxDB() ledger.Rows {
	st, _ := s.store().(ledger.Rows)
	return st
}

// errInboxUnavailable: what the inbox keeps could not be read (CodeInboxUnavailable).
var errInboxUnavailable = &rpc.Error{Code: assistantwire.CodeInboxUnavailable, Message: "收件箱暂时读不到存着的内容，稍后再试"}

// inboxReady loads what the inbox keeps (its items and rules) the first time anything needs it. A load that failed is
// errInboxUnavailable and is tried again the next time: until one goes through nothing is taken or written. So is a read
// while a purge of what is stored is unfinished.
func (s *Service) inboxReady(ctx context.Context) error {
	if s.inbox.Ready(ctx) != nil {
		return errInboxUnavailable
	}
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
	return b.IsGroupChat(id), nil
}

// inboxUp is inboxReady for a route: false when it answered 503 inbox_unavailable.
func (s *Service) inboxUp(w http.ResponseWriter, r *http.Request) bool {
	if err := s.inboxReady(r.Context()); err != nil {
		apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeInboxUnavailable, err)
		return false
	}
	s.syncInboxMainHandoff(r.Context())
	return true
}

// saveInbox persists changed items and announces them. It returns the ids whose rows could not be written (the in-memory
// state of those is the caller's to roll back: with SaveUndo).
func (s *Service) saveInbox(ctx context.Context, changed []*InboxItem) map[string]bool {
	return s.inbox.Save(ctx, changed)
}

// SaveWrites persists the items of settled writes and undoes each one whose row failed; what names the change in the
// log. It returns the failed ids.
func (s *Service) saveWrites(ctx context.Context, ws []*ledger.Write, what string) map[string]bool {
	return s.inbox.SaveWrites(ctx, ws, what)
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
	s.alertInboxNeedsYou(ctx, inboxcontext.NeedsYouAnswersOnly(ctx)) // a save of queued alerts' answers is no occasion to decide the inbox again
}

// alertInboxNeedsYou starts a needs-you alert pass after an inbox change (inboxcontext.StartNeedsYouAlerts: off unless
// the environment names a mode, and never holding its caller up). The items and their lock are the ledger's
// (NeedsYouAlertHost); the period, the saves and the push are handed to it here. answersOnly is for the outbox, whose
// batches are no inbox change: that pass decides no item and only writes down queued alerts' answers.
func (s *Service) alertInboxNeedsYou(ctx context.Context, answersOnly bool) {
	b, ctx := &s.inbox, context.WithoutCancel(ctx)
	since := func(mode string) time.Time {
		return b.alertPeriod.Since(ctx, s.store(), mode, s.born, time.Now(), s.logf)
	}
	inboxcontext.StartNeedsYouAlerts(os.Getenv, answersOnly, b.Loaded(), since, func() inboxcontext.NeedsYouAlertHost[*InboxItem] {
		own := func(it *InboxItem, owner string) bool { return isSelfAuthoredInboxItem(it, owner, nil) }
		return b.NeedsYouAlertHost(own).
			Outside(func() string { return s.hello(ctx).Owner }, func(items []*InboxItem) { s.saveInbox(ctx, items) }).
			Replays(ctx, s.notifyLog().InboxReplays, pushgrade.Missed, s.saveInbox). // a queued alert's later answer joins its item's entries
			Hub(s.hub != nil, func(id string) (_, _ bool, _ error) { return s.notifyLog().ClaimOnceWhy(ctx, id) },
				func(id string, n Notification) (_, _, _ string, _ bool) { return pushInboxNeedsYouAlert(ctx, s, id, n) })
	})
}

// pushInboxNeedsYouAlert asks the hub for an alert's push through the one entry every push of the assistant's takes
// (pushResult) and writes it to the notifications log with what is known of where it went (NeedsYouAlertPushed). It
// names P0 outside the owner's quiet hours and no level inside them (why: inboxcontext/needs_you_alert_pass.go). The
// record carries the item's id; saved says a store took it, and only then does the item's chain entry carry its id.
func pushInboxNeedsYouAlert(ctx context.Context, s *Service, itemID string, n Notification) (outcome, hubSaid, delivery string, saved bool) {
	if _, quiet := autopullInQuietHours(s.settings(ctx), time.Now()); !quiet {
		n.Level = assistantwire.LevelP0
	}
	res, err := s.pushResult(withCard(ctx, cardInboxNeedsYou), n) // the card ledger counts it as an alert the owner subscribed to
	outcome, hubSaid, delivery, rec := inboxcontext.NeedsYouAlertPushed(n, itemID, cardInboxNeedsYou, err, answered(err), res, pushgrade.Missed(res))
	return outcome, hubSaid, delivery, s.notifyLog().RecordSaved(ctx, rec, false)
}

// tellInboxNeedsYou tells the hub how many open items are in "Needs you" (EventInboxNeedsYou), for the roster's
// inbox_needs_you: after every change (inboxChanged) and each handshake (BusHub.onHello). It never waits for the hub.
func (s *Service) tellInboxNeedsYou() { s.inbox.TellNeedsYou() }

// inboxNeedsYouCounter counts the open items in "Needs you" and tells hub, the one there was when the telling was asked
// for: a test can swap the hub while a teller runs (setHub).
type inboxNeedsYouCounter struct {
	b   *inboxBook
	hub Hub
}

func (c inboxNeedsYouCounter) Tell() {
	n, unread, handoffs := c.b.NeedsYouCounts()
	_ = c.hub.Tell(assistantwire.EventInboxNeedsYou, assistantwire.InboxNeedsYou{Count: n, Unread: &unread, HasOpenHandoffs: &handoffs}) // an error: not connected, told at the handshake
}
