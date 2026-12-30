package approvaldurable

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/proto"
)

// One Allow never confirms; a second one inside the window does; two that land together are one touch.
func TestSendReconfirmPressesNeedTwoSeparateAllows(t *testing.T) {
	var b sendReconfirmPresses
	t0 := time.Date(2026, 12, 29, 13, 15, 0, 0, time.UTC)
	if b.confirm("ix_a", t0) {
		t.Fatal("the first Allow confirmed")
	}
	if b.confirm("ix_a", t0.Add(300*time.Millisecond)) {
		t.Fatal("a double touch confirmed")
	}
	if b.confirm("ix_b", t0.Add(5*time.Second)) {
		t.Fatal("another card's first Allow confirmed")
	}
	if !b.confirm("ix_a", t0.Add(5*time.Second)) {
		t.Fatal("the second Allow did not confirm")
	}
	// The same answer is checked again on its way to the card: the confirmation carries for a moment.
	if !b.confirm("ix_a", t0.Add(6*time.Second)) {
		t.Fatal("the confirmation did not carry to the card's own check")
	}
	// Later it is spent: the next Allow starts over.
	if b.confirm("ix_a", t0.Add(5*time.Second+sendReconfirmCarry+time.Second)) {
		t.Fatal("a spent confirmation was reused")
	}
}

func TestSendReconfirmPressesForgetAnOldFirstAllow(t *testing.T) {
	var b sendReconfirmPresses
	t0 := time.Date(2026, 12, 29, 13, 15, 0, 0, time.UTC)
	b.confirm("ix_a", t0)
	late := t0.Add(sendReconfirmPressWindow + time.Second)
	if b.confirm("ix_a", late) {
		t.Fatal("an Allow after the window confirmed")
	}
	if !b.confirm("ix_a", late.Add(3*time.Second)) {
		t.Fatal("the Allow after the window did not start a new confirmation")
	}
	b.confirm("ix_old", t0)
	b.confirm("ix_new", t0.Add(sendReconfirmPressWindow+sendReconfirmCarry+time.Minute))
	b.mu.Lock()
	_, kept := b.m["ix_old"]
	b.mu.Unlock()
	if kept {
		t.Fatal("an abandoned first Allow was kept")
	}
}

// Only the owner's own second Allow confirms; an answer given for them, a Deny, or any answer to a fresh or ordinary
// card is judged as before and leaves nothing behind.
func TestValidateSendReconfirmNeedsTheOwnersSecondAllow(t *testing.T) {
	yes, no := true, false
	now := time.Date(2026, 12, 29, 13, 15, 0, 0, time.UTC)
	stale := proto.Interaction{ID: "ix_send", Kind: proto.IxPermission, ToolName: "message_send", OutwardWrite: true, CreatedAt: now.Add(-6*time.Hour - 15*time.Minute)}
	fresh := stale
	fresh.ID, fresh.CreatedAt = "ix_fresh", now.Add(-time.Minute)
	plain := proto.Interaction{ID: "ix_plain", Kind: proto.IxPermission, ToolName: "Bash", CreatedAt: stale.CreatedAt}
	var book sendReconfirmPresses
	refused := func(ix proto.Interaction, r proto.Resolution, at time.Time) bool {
		err := validateSendReconfirm(&book, ix, r, at)
		if err != nil && !errors.Is(err, cardpolicy.ErrSendReconfirmRequired) {
			t.Fatalf("unexpected error %v", err)
		}
		return err != nil
	}

	if !refused(stale, proto.Resolution{Allow: &yes}, now) {
		t.Fatal("the first Allow of a send card that waited was accepted")
	}
	// Answers given for the owner never confirm, however many arrive; a Deny passes and confirms nothing.
	later := now.Add(10 * time.Second)
	if !refused(stale, proto.Resolution{Allow: &yes, AnsweredBy: proto.AnsweredByAssistant}, later) {
		t.Fatal("an assistant's Allow confirmed")
	}
	if !refused(stale, proto.Resolution{Allow: &yes, Remembered: true}, later) {
		t.Fatal("a remembered Always confirmed")
	}
	if refused(stale, proto.Resolution{Allow: &no}, later) {
		t.Fatal("a Deny was refused")
	}
	if refused(stale, proto.Resolution{Allow: &yes}, later) {
		t.Fatal("the owner's second Allow was refused")
	}
	// The same answer reaches the card's own check a moment later.
	if refused(stale, proto.Resolution{Allow: &yes}, later.Add(time.Second)) {
		t.Fatal("the confirmed answer was refused at the card's own check")
	}
	// An app that asked the owner itself needs no second answer.
	if refused(proto.Interaction{ID: "ix_app", Kind: proto.IxPermission, OutwardWrite: true, CreatedAt: stale.CreatedAt}, proto.Resolution{Allow: &yes, AckStale: true}, now) {
		t.Fatal("an Allow carrying ack_stale was refused")
	}
	for _, ix := range []proto.Interaction{fresh, plain} {
		if refused(ix, proto.Resolution{Allow: &yes}, now) {
			t.Fatalf("%s: an Allow that needs no confirmation was refused", ix.ID)
		}
	}
	book.mu.Lock()
	n := len(book.m)
	book.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d cards remembered, want only the send card that waited", n)
	}
}

// The refusals of an outbound card's answer keep their HTTP codes; the new one is a conflict that leaves the card.
func TestAnswerRefusalCodes(t *testing.T) {
	for _, tc := range []struct {
		err    error
		code   string
		status int
	}{
		{outboundvoice.ErrApprovedTextMismatch, "approved_text_mismatch", 409},
		{outboundvoice.ErrAckRequired, "voice_lint_ack_required", 400},
		{outboundvoice.ErrInvalidEditReason, "invalid_edit_reason", 400},
		{cardpolicy.ErrSendReconfirmRequired, "send_reconfirm_required", 409},
		{fmt.Errorf("resolve: %w", cardpolicy.ErrSendReconfirmRequired), "send_reconfirm_required", 409},
	} {
		if code, status := AnswerRefusalCode(tc.err), AnswerRefusalStatus(tc.err); code != tc.code || status != tc.status {
			t.Errorf("%v: %q %d, want %q %d", tc.err, code, status, tc.code, tc.status)
		}
	}
	if code := AnswerRefusalCode(ErrInvalidSenderSelection); code != "" {
		t.Fatalf("an unrelated error got the code %q", code)
	}
}

// ValidateOwnerAnswer keeps the sender whitelist and adds the wait: a single Allow of a send card that waited is
// refused, and the card's Deny is not.
func TestValidateOwnerAnswer(t *testing.T) {
	yes, no := true, false
	stale := proto.Interaction{ID: "ix_owner_answer", Kind: proto.IxPermission, ToolName: "message_send", OutwardWrite: true, CreatedAt: time.Now().Add(-45 * time.Minute)}
	if err := ValidateOwnerAnswer(stale, proto.Resolution{Allow: &yes}); !errors.Is(err, cardpolicy.ErrSendReconfirmRequired) {
		t.Fatalf("a single Allow of a send card that waited: %v", err)
	}
	if err := ValidateOwnerAnswer(stale, proto.Resolution{Allow: &no}); err != nil {
		t.Fatalf("Deny: %v", err)
	}
	if err := ValidateOwnerAnswer(stale, proto.Resolution{Allow: &yes, AckStale: true}); err != nil {
		t.Fatalf("confirmed Allow: %v", err)
	}
	if err := ValidateOwnerAnswer(stale, proto.Resolution{Allow: &yes, SelectedSender: "larkcli:user"}); !errors.Is(err, ErrInvalidSenderSelection) {
		t.Fatalf("a sender picked on a card with no sender options: %v", err)
	}
}
