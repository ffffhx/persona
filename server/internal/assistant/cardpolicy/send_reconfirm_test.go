package cardpolicy

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func sendCard(created time.Time) proto.Interaction {
	return proto.Interaction{ID: "ix_send", Kind: proto.IxPermission, ToolName: "message_send", OutwardWrite: true, CreatedAt: created}
}

// Only a permission card marked as an outward write is a send card; an owner-action proposal answers through its
// own exact-phrase book and is left alone, as is every ordinary approval.
func TestIsOutwardSendCard(t *testing.T) {
	created := time.Date(2026, 12, 29, 7, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		ix   proto.Interaction
		want bool
	}{
		{"message_send", sendCard(created), true},
		{"extension outward write", proto.Interaction{Kind: proto.IxPermission, ToolName: "chat_reply", OutwardWrite: true, CreatedAt: created}, true},
		{"command gate send", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", OutwardWrite: true, MessagePreview: &proto.ApprovalMessagePreview{Body: "hi"}, CreatedAt: created}, true},
		{"ordinary command", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", CreatedAt: created}, false},
		{"file write", proto.Interaction{Kind: proto.IxPermission, ToolName: "Write", WriteOperation: true, CreatedAt: created}, false},
		{"outward question", proto.Interaction{Kind: proto.IxQuestion, OutwardWrite: true, CreatedAt: created}, false},
		{"owner proposal", proto.Interaction{Kind: proto.IxPermission, OutwardWrite: true, OwnerProposal: true, CreatedAt: created}, false},
		{"batch item", proto.Interaction{Kind: proto.IxPermission, OutwardWrite: true, ApprovalBatchID: "batch_1", CreatedAt: created}, false},
	} {
		if got := IsOutwardSendCard(tc.ix); got != tc.want {
			t.Errorf("%s: IsOutwardSendCard = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestSendReconfirmAfterIsThirtyMinutesFromCreation(t *testing.T) {
	created := time.Date(2026, 12, 29, 15, 0, 0, 0, time.FixedZone("UTC+8", 8*3600))
	at, ok := SendReconfirmAfter(sendCard(created))
	if !ok || !at.Equal(created.Add(30*time.Minute)) || at.Location() != time.UTC {
		t.Fatalf("SendReconfirmAfter = %v, %v; want %v in UTC", at, ok, created.Add(30*time.Minute))
	}
	if _, ok := SendReconfirmAfter(sendCard(time.Time{})); ok {
		t.Fatal("a card with no creation time has nothing to measure from")
	}
	if _, ok := SendReconfirmAfter(proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", CreatedAt: created}); ok {
		t.Fatal("an ordinary approval card got a reconfirmation moment")
	}
}

// The displayed field is derived, never taken from what a node or runtime declared.
func TestStampSendReconfirm(t *testing.T) {
	created := time.Date(2026, 12, 29, 7, 0, 0, 0, time.UTC)
	got := StampSendReconfirm(sendCard(created))
	if got.ReconfirmAfter == nil || !got.ReconfirmAfter.Equal(created.Add(SendReconfirmWindow)) {
		t.Fatalf("send card stamped %v", got.ReconfirmAfter)
	}
	raw, err := json.Marshal(got)
	if err != nil || !strings.Contains(string(raw), `"reconfirm_after":"2026-12-29T07:30:00Z"`) {
		t.Fatalf("wire = %s, %v", raw, err)
	}
	declared := created.Add(72 * time.Hour)
	plain := proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", CreatedAt: created, ReconfirmAfter: &declared}
	if got := StampSendReconfirm(plain); got.ReconfirmAfter != nil {
		t.Fatalf("an ordinary card kept a declared reconfirm_after %v", got.ReconfirmAfter)
	}
	forged := sendCard(created)
	forged.ReconfirmAfter = &declared
	if got := StampSendReconfirm(forged); !got.ReconfirmAfter.Equal(created.Add(SendReconfirmWindow)) {
		t.Fatalf("a declared reconfirm_after survived: %v", got.ReconfirmAfter)
	}
	raw, _ = json.Marshal(StampSendReconfirm(plain))
	if strings.Contains(string(raw), "reconfirm_after") {
		t.Fatalf("an ordinary card carries reconfirm_after on the wire: %s", raw)
	}
}

// The incident this rule answers: a send card drafted at 15:00 and allowed with one touch at 21:15.
func TestValidateSendReconfirm(t *testing.T) {
	created := time.Date(2026, 12, 29, 7, 0, 0, 0, time.UTC)
	yes, no := true, false
	ix := sendCard(created)
	fresh, edge, late := created.Add(29*time.Minute+59*time.Second), created.Add(30*time.Minute), created.Add(6*time.Hour+15*time.Minute)
	for _, tc := range []struct {
		name    string
		ix      proto.Interaction
		r       proto.Resolution
		now     time.Time
		refused bool
	}{
		{"allow inside the window", ix, proto.Resolution{Allow: &yes}, fresh, false},
		{"allow at the window's end", ix, proto.Resolution{Allow: &yes}, edge, true},
		{"allow hours later", ix, proto.Resolution{Allow: &yes}, late, true},
		{"always allow hours later", ix, proto.Resolution{Allow: &yes, Always: true}, late, true},
		{"edited allow hours later", ix, proto.Resolution{Allow: &yes, EditedText: "new text"}, late, true},
		{"confirmed allow hours later", ix, proto.Resolution{Allow: &yes, AckStale: true}, late, false},
		{"deny hours later", ix, proto.Resolution{Allow: &no}, late, false},
		{"dismiss hours later", ix, proto.Resolution{Dismiss: true}, late, false},
		{"cancel hours later", ix, proto.Resolution{Cancel: true, Allow: &yes}, late, false},
		{"no decision", ix, proto.Resolution{}, late, false},
		{"ordinary card hours later", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", CreatedAt: created}, proto.Resolution{Allow: &yes}, late, false},
		{"owner proposal hours later", proto.Interaction{Kind: proto.IxPermission, OutwardWrite: true, OwnerProposal: true, CreatedAt: created}, proto.Resolution{Allow: &yes}, late, false},
		{"send card without a creation time", sendCard(time.Time{}), proto.Resolution{Allow: &yes}, late, false},
	} {
		err := ValidateSendReconfirm(tc.ix, tc.r, tc.now)
		if tc.refused != (err != nil) {
			t.Errorf("%s: err = %v, refused want %v", tc.name, err, tc.refused)
		}
		if err != nil && !errors.Is(err, ErrSendReconfirmRequired) {
			t.Errorf("%s: err = %v, want ErrSendReconfirmRequired", tc.name, err)
		}
	}
	if !SendNeedsReconfirm(ix, late) || SendNeedsReconfirm(ix, fresh) {
		t.Fatal("SendNeedsReconfirm disagrees with the window")
	}
}
