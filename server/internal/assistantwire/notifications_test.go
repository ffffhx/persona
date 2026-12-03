package assistantwire

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

func TestNotificationRoutesRegistered(t *testing.T) {
	for _, want := range []string{
		"GET /api/v1/assistant/notifications",
		"POST /api/v1/assistant/notifications/{id}/ack",
	} {
		if !slices.Contains(Routes, want) {
			t.Errorf("assistantwire.Routes missing %q", want)
		}
	}
}

func TestNotificationEnumsValid(t *testing.T) {
	if !NotificationKindNotifyUser.Valid() || !NotificationKindRoutinePush.Valid() {
		t.Fatal("known notification kinds must be valid")
	}
	if NotificationKind("future_kind").Valid() {
		t.Fatal("unknown notification kind must not be valid")
	}

	for _, status := range []NotificationRunStatus{NotificationRunStatusOK, NotificationRunStatusFailed, NotificationRunStatusSkipped} {
		if !status.Valid() {
			t.Fatalf("known run status %q must be valid", status)
		}
	}
	if NotificationRunStatus("future_status").Valid() || NotificationRunStatus("").Valid() {
		t.Fatal("unknown or empty run status must not be valid")
	}

	if !NotificationAckUnhandled.Valid() || !NotificationAckHandled.Valid() {
		t.Fatal("known notification ack states must be valid")
	}
	if NotificationAckState("future_state").Valid() || NotificationAckState("").Valid() {
		t.Fatal("unknown or empty notification ack state must not be valid")
	}

	for _, outcome := range []PushDeliveryOutcome{
		PushDeliveryOutcomePending, PushDeliveryOutcomeAccepted, PushDeliveryOutcomeRefused, PushDeliveryOutcomeUnknown,
	} {
		if !outcome.Valid() {
			t.Fatalf("known push delivery outcome %q must be valid", outcome)
		}
	}
	if PushDeliveryOutcome("future_outcome").Valid() || PushDeliveryOutcome("").Valid() {
		t.Fatal("unknown or empty push delivery outcome must not be valid")
	}
}

func TestNotificationAckAndEventJSON(t *testing.T) {
	evRaw, err := json.Marshal(NotificationsChangedEvent{Type: EventNotificationsChanged})
	if err != nil {
		t.Fatalf("marshal event: %v", err)
	}
	if string(evRaw) != `{"type":"assistant_notifications"}` {
		t.Fatalf("event JSON = %s, want %s", evRaw, `{"type":"assistant_notifications"}`)
	}

	unhandledRaw, err := json.Marshal(UnhandledNotificationAck())
	if err != nil {
		t.Fatalf("marshal unhandled ack: %v", err)
	}
	if string(unhandledRaw) != `{"state":"unhandled"}` {
		t.Fatalf("unhandled ack JSON = %s, want %s", unhandledRaw, `{"state":"unhandled"}`)
	}

	at := time.Date(2026, 12, 1, 9, 5, 0, 0, time.UTC)
	handled := HandledNotificationAck(at)
	if !handled.Handled() || UnhandledNotificationAck().Handled() {
		t.Fatal("Handled() mismatch")
	}
	handledRaw, err := json.Marshal(handled)
	if err != nil {
		t.Fatalf("marshal handled ack: %v", err)
	}
	if string(handledRaw) != `{"state":"handled","at":"2026-12-01T09:05:00Z"}` {
		t.Fatalf("handled ack JSON = %s", handledRaw)
	}
}
