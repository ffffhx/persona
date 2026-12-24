package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const outgoingDraftWithdrawnEvent = "outgoing_draft_withdrawn"

func cardWithdrawnAt(it FeedItem) *time.Time {
	var b struct {
		At *time.Time `json:"withdrawn_at"`
	}
	_ = json.Unmarshal(it.Body, &b)
	return b.At
}

func cardWithdrawnReason(it FeedItem) string {
	var b struct {
		Reason string `json:"withdrawn_reason"`
	}
	_ = json.Unmarshal(it.Body, &b)
	return strings.TrimSpace(b.Reason)
}

func (s *Service) resolveDraftConversation(ctx context.Context, self string) string {
	if conv := strings.TrimSpace(self); conv != "" {
		return conv
	}
	return strings.TrimSpace(s.settings(ctx).Main)
}

// validateReplaceableDraftLocked inspects draftID while the caller holds s.inbox.cardSends for draftID.
// Only open, unsent, undismissed standalone outgoing drafts belonging to conv may be replaced or withdrawn.
func (s *Service) validateReplaceableDraftLocked(ctx context.Context, conv, draftID string) (FeedItem, MessageCard, bool, error) {
	card, err := s.feedItem(ctx, draftID)
	if err != nil {
		return FeedItem{}, MessageCard{}, false, err
	}
	if card == nil || card.Kind != feedMessage {
		return FeedItem{}, MessageCard{}, false, fmt.Errorf("draft %s not found", draftID)
	}
	var b MessageCard
	if err := json.Unmarshal(card.Body, &b); err != nil {
		return FeedItem{}, MessageCard{}, false, fmt.Errorf("draft %s has invalid body: %w", draftID, err)
	}
	if !b.IsOutgoing() {
		return FeedItem{}, MessageCard{}, false, fmt.Errorf("draft %s is not a standalone outgoing draft and cannot be withdrawn", draftID)
	}
	if conv != "" && card.Conversation != conv {
		return FeedItem{}, MessageCard{}, false, fmt.Errorf("draft %s belongs to another conversation; only its originating conversation can withdraw it", draftID)
	}
	if cardSentAt(*card) != nil {
		return FeedItem{}, MessageCard{}, false, fmt.Errorf("draft %s was already sent and cannot be withdrawn", draftID)
	}
	if cardWithdrawnAt(*card) != nil {
		return *card, b, true, nil
	}
	if cardDismissalID(*card) != "" {
		return FeedItem{}, MessageCard{}, false, fmt.Errorf("draft %s was already discarded by the user", draftID)
	}
	return *card, b, false, nil
}

// withdrawOutgoingDraftLocked records withdrawal audit fields and sets dismissal markers so every client
// immediately removes the draft from Needs you. Caller must hold s.inbox.cardSends for draftID.
func (s *Service) withdrawOutgoingDraftLocked(ctx context.Context, conv, draftID, reason, supersededBy string) (FeedItem, bool, error) {
	card, b, alreadyWithdrawn, err := s.validateReplaceableDraftLocked(ctx, conv, draftID)
	if err != nil {
		return FeedItem{}, false, err
	}
	if alreadyWithdrawn {
		return card, true, nil
	}
	cleanReason := clip(oneLine(strings.TrimSpace(reason)), 200)
	if cleanReason == "" {
		if supersededBy != "" {
			cleanReason = "Replaced by newer draft " + supersededBy
		} else {
			cleanReason = "Withdrawn by assistant"
		}
	}
	now := decisionNow()
	if changed := cardChangedAt(card); changed != nil && !now.After(*changed) {
		now = changed.Add(time.Microsecond)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(card.Body, &body); err != nil {
		return FeedItem{}, false, err
	}
	body["dismissal_id"], _ = json.Marshal("wdr_" + randomHex(8))
	body["dismissed_at"], _ = json.Marshal(now)
	body["dismissal_updated_at"], _ = json.Marshal(now)
	body["withdrawn_at"], _ = json.Marshal(now)
	body["withdrawn_reason"], _ = json.Marshal(cleanReason)
	if supersededBy != "" {
		body["superseded_by"], _ = json.Marshal(supersededBy)
	}
	raw, _ := json.Marshal(body)
	changed, err := s.applyStandaloneDraftBody(ctx, card, raw, now)
	if err != nil {
		return FeedItem{}, false, err
	}
	if !changed {
		return FeedItem{}, false, fmt.Errorf("draft %s changed concurrently; nothing was withdrawn", draftID)
	}
	card.Body = raw
	s.broadcastFeedItem(ctx, card.Conversation, card)
	s.workEvent("", card.Conversation, outgoingDraftWithdrawnEvent, map[string]any{
		"draft_id":      card.ID,
		"conversation":  card.Conversation,
		"chat":          b.Chat,
		"chat_id":       b.ChatID,
		"reason":        cleanReason,
		"superseded_by": supersededBy,
	})
	s.logf("outgoing draft %s: withdrawn by %s (superseded_by=%q): %s", card.ID, short(conv), supersededBy, cleanReason)
	return card, false, nil
}

// toolInboxDraftWithdraw withdraws an open, unsent standalone outgoing draft from Needs you.
func (s *Service) toolInboxDraftWithdraw(ctx context.Context, _ string, self string, args json.RawMessage) (string, error) {
	var a struct {
		DraftID string `json:"draft_id"`
		Reason  string `json:"reason"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", errors.New("draft_id is required")
	}
	draftID := strings.TrimSpace(a.DraftID)
	if draftID == "" {
		return "", errors.New("draft_id is required: pass the outgoing draft id returned by inbox_draft")
	}
	conv := s.resolveDraftConversation(ctx, self)
	if conv == "" {
		return "", errors.New("no conversation available for draft withdrawal")
	}
	s.inbox.cardSends.acquire(draftID)
	defer s.inbox.cardSends.release(draftID)

	card, already, err := s.withdrawOutgoingDraftLocked(ctx, conv, draftID, a.Reason, "")
	if err != nil {
		return "", err
	}
	if already {
		prev := cardWithdrawnReason(card)
		if prev != "" {
			return fmt.Sprintf("Outgoing draft %s was already withdrawn (%s); nothing changed.", draftID, prev), nil
		}
		return fmt.Sprintf("Outgoing draft %s was already withdrawn; nothing changed.", draftID), nil
	}
	return fmt.Sprintf("Withdrew outgoing draft %s from Needs you; nothing was sent. Reason recorded: %s", draftID, cardWithdrawnReason(card)), nil
}
