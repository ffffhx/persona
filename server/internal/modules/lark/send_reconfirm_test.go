package lark

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// In the bot chat a stale send card is confirmed by a second Allow press, not by the first and not by a double touch.
func TestConfirmStaleSendPress(t *testing.T) {
	s := core{t: &turns{}}
	created := time.Date(2026, 12, 29, 7, 0, 0, 0, time.UTC)
	now := created.Add(6*time.Hour + 15*time.Minute)
	if s.confirmStaleSendPress("ix_send", created, now) {
		t.Fatal("the first press confirmed")
	}
	if s.confirmStaleSendPress("ix_send", created, now.Add(500*time.Millisecond)) {
		t.Fatal("a double touch confirmed")
	}
	// A replacement card under the same id is another occurrence: its first press confirms nothing.
	if s.confirmStaleSendPress("ix_send", created.Add(time.Hour), now.Add(10*time.Second)) {
		t.Fatal("the first press on a replacement card confirmed")
	}
	if !s.confirmStaleSendPress("ix_send", created, now.Add(10*time.Second)) {
		t.Fatal("the second press did not confirm")
	}
	if s.confirmStaleSendPress("ix_send", created, now.Add(20*time.Second)) {
		t.Fatal("a spent confirmation was reused")
	}
	if s.confirmStaleSendPress("ix_late", created, now) || s.confirmStaleSendPress("ix_late", created, now.Add(sendReconfirmPressWindow+time.Second)) {
		t.Fatal("a press after the window confirmed")
	}
}

func TestStaleSendToastSaysHowLongAgo(t *testing.T) {
	created := time.Date(2026, 12, 29, 7, 0, 0, 0, time.UTC)
	ix := proto.Interaction{ID: "ix_send", Kind: proto.IxPermission, OutwardWrite: true, CreatedAt: created}
	if got := staleSendToast(i18n.En, ix, created.Add(45*time.Minute)); !strings.Contains(got, "45 minutes ago") || !strings.Contains(got, "Allow again") {
		t.Fatalf("toast = %q", got)
	}
	if got := staleSendToast(i18n.En, ix, created.Add(6*time.Hour+15*time.Minute)); !strings.Contains(got, "6 hours ago") {
		t.Fatalf("toast = %q", got)
	}
	if got := staleSendToast(i18n.ZhHans, ix, created.Add(6*time.Hour+15*time.Minute)); !strings.Contains(got, "6 小时前") {
		t.Fatalf("toast = %q", got)
	}
}
