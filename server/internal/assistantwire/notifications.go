package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

// notificationRoutes are the assistant's unified notification log routes: full-access clients
// read durable notify_user and scheduled-task push records and mark them handled or unhandled.
var notificationRoutes = []string{
	"GET /api/v1/assistant/notifications",
	"POST /api/v1/assistant/notifications/{id}/ack",
}

func init() { Routes = append(Routes, notificationRoutes...) }

// NotificationsChangedEventType names the WebSocket event telling clients to reload the notification timeline.
type NotificationsChangedEventType string

// EventNotificationsChanged is broadcast over ws.broadcast whenever a notification is recorded or acknowledged.
const EventNotificationsChanged NotificationsChangedEventType = "assistant_notifications"

// NotificationsChangedEvent tells full-access clients that the assistant notification log changed.
type NotificationsChangedEvent struct {
	Type NotificationsChangedEventType `json:"type"`
}

// NotificationID identifies one notification record in the unified assistant notification log.
type NotificationID string

// PushID identifies one logical alert push row in hub_push_sent.
type PushID string

// PushDeliveryOutcome classifies an asynchronous APNs/relay push delivery outcome reported by the hub.
// Unknown values from newer peers keep their raw string and report Valid() == false.
type PushDeliveryOutcome string

const (
	PushDeliveryOutcomePending  PushDeliveryOutcome = "pending"
	PushDeliveryOutcomeAccepted PushDeliveryOutcome = "accepted"
	PushDeliveryOutcomeRefused  PushDeliveryOutcome = "refused"
	PushDeliveryOutcomeUnknown  PushDeliveryOutcome = "unknown"
)

// Valid reports whether o is a known push delivery outcome.
func (o PushDeliveryOutcome) Valid() bool {
	switch o {
	case PushDeliveryOutcomePending, PushDeliveryOutcomeAccepted, PushDeliveryOutcomeRefused, PushDeliveryOutcomeUnknown:
		return true
	default:
		return false
	}
}

// PushDeliveryFailed is push.delivery_failed's params: sent asynchronously by the hub to the originating manager when
// every targeted APNs/relay device for an alert push finished refused or unknown and no live WebSocket or Web Push
// delivery took it.
type PushDeliveryFailed struct {
	PushID         PushID              `json:"push_id"`
	NotificationID NotificationID      `json:"notification_id,omitempty"`
	RelatedKey     string              `json:"related_key,omitempty"`
	Outcome        PushDeliveryOutcome `json:"outcome"`
	Reason         string              `json:"reason,omitempty"`
	RefusedCount   int                 `json:"refused_count,omitempty"`
	UnknownCount   int                 `json:"unknown_count,omitempty"`
}

// ScheduledTaskID identifies a scheduled routine or one-off task.
type ScheduledTaskID string

// ScheduleRunID identifies one recorded execution of a scheduled task.
type ScheduleRunID string

// NotificationKind classifies a persisted assistant notification record. Unknown values from newer peers keep
// their raw string and report Valid() == false.
type NotificationKind string

const (
	NotificationKindNotifyUser  NotificationKind = "notify_user"
	NotificationKindRoutinePush NotificationKind = "routine_push"
)

// Valid reports whether k is a known notification kind.
func (k NotificationKind) Valid() bool {
	switch k {
	case NotificationKindNotifyUser, NotificationKindRoutinePush:
		return true
	default:
		return false
	}
}

// NotificationRunStatus classifies the execution status of a scheduled run attached to a notification record.
// Unknown values from newer peers keep their raw string and report Valid() == false.
type NotificationRunStatus string

const (
	NotificationRunStatusOK      NotificationRunStatus = "ok"
	NotificationRunStatusFailed  NotificationRunStatus = "failed"
	NotificationRunStatusSkipped NotificationRunStatus = "skipped"
)

// Valid reports whether s is a known notification run status.
func (s NotificationRunStatus) Valid() bool {
	switch s {
	case NotificationRunStatusOK, NotificationRunStatusFailed, NotificationRunStatusSkipped:
		return true
	default:
		return false
	}
}

// NotificationAckState classifies whether a notification record has been handled by the user.
// Unknown values from newer peers keep their raw string and report Valid() == false.
type NotificationAckState string

const (
	NotificationAckUnhandled NotificationAckState = "unhandled"
	NotificationAckHandled   NotificationAckState = "handled"
)

// Valid reports whether s is a known notification acknowledgment state.
func (s NotificationAckState) Valid() bool {
	switch s {
	case NotificationAckUnhandled, NotificationAckHandled:
		return true
	default:
		return false
	}
}

// NotificationAck holds a notification's acknowledgment state and the UTC timestamp when it was handled.
type NotificationAck struct {
	State NotificationAckState `json:"state"`
	At    time.Time            `json:"at,omitzero"`
}

// Handled reports whether the notification has been acknowledged as handled.
func (a NotificationAck) Handled() bool {
	return a.State == NotificationAckHandled
}

// UnhandledNotificationAck returns the unhandled acknowledgment state.
func UnhandledNotificationAck() NotificationAck {
	return NotificationAck{State: NotificationAckUnhandled}
}

// HandledNotificationAck returns the handled acknowledgment state stamped at at (UTC).
func HandledNotificationAck(at time.Time) NotificationAck {
	return NotificationAck{State: NotificationAckHandled, At: at.UTC()}
}

// NotificationRecord is one persisted notify_user or scheduled-task push record returned by
// GET /api/v1/assistant/notifications.
type NotificationRecord struct {
	ID                NotificationID        `json:"id"`
	Kind              NotificationKind      `json:"kind"`
	Source            string                `json:"source,omitempty"`
	Title             string                `json:"title"`
	Body              string                `json:"body,omitempty"`
	At                time.Time             `json:"at"`
	MachineID         wireids.MachineID     `json:"machine_id,omitempty"`
	SessionID         wireids.SessionID     `json:"session_id,omitempty"`
	ConversationTitle string                `json:"conversation_title,omitempty"`
	TodoID            wireids.TodoID        `json:"todo_id,omitempty"`
	TaskID            ScheduledTaskID       `json:"task_id,omitempty"`
	TaskTitle         string                `json:"task_title,omitempty"`
	RunID             ScheduleRunID         `json:"run_id,omitempty"`
	RunStatus         NotificationRunStatus `json:"run_status,omitempty"`
	Space             string                `json:"space,omitempty"`
	Held              bool                  `json:"held,omitempty"`
	HeldReason        string                `json:"held_reason,omitempty"`
	PushID            PushID                `json:"push_id,omitempty"`
	DeliveryFailed    bool                  `json:"delivery_failed,omitempty"`
	DeliveryOutcome   PushDeliveryOutcome   `json:"delivery_outcome,omitempty"`
	DeliveryReason    string                `json:"delivery_reason,omitempty"`
	Ack               NotificationAck       `json:"ack"`
}

// NotificationsResponse answers GET /api/v1/assistant/notifications, newest first.
type NotificationsResponse struct {
	Notifications []NotificationRecord `json:"notifications"`
}

// NotificationAckRequest is the optional body of POST /api/v1/assistant/notifications/{id}/ack.
// Omitting State (or sending an empty string) defaults to NotificationAckHandled.
type NotificationAckRequest struct {
	State NotificationAckState `json:"state,omitempty"`
}

// NotificationAckResponse answers POST /api/v1/assistant/notifications/{id}/ack.
type NotificationAckResponse struct {
	Notification NotificationRecord `json:"notification"`
}
