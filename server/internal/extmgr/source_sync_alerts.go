package extmgr

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

const (
	connectorSyncHealthKey = "source_sync_health.v1.connectors"
	connectorOutageGrace   = 2 * time.Minute
)

type connectorSyncRecord struct {
	OutageSince time.Time                                          `json:"outage_since,omitzero"`
	Stages      map[connectorwire.SyncStage]connectorwire.SyncHealth `json:"stages,omitempty"`
}

type connectorSyncState struct {
	Connectors map[string]connectorSyncRecord `json:"connectors,omitempty"`
}

// SourceSyncIncidents reads durable health without calling provider APIs or
// using account names, subscription labels, or provider error messages.
func (h *Manager) SourceSyncIncidents(ctx context.Context) ([]connectorwire.SyncIncident, error) {
	select {
	case <-h.started:
	default:
		return nil, errors.New("source sync state is starting")
	}
	var out []connectorwire.SyncIncident
	var readErr error
	if h.mail != nil && h.connectors.Enabled("mail") {
		var state mailSyncState
		if h.store != nil {
			_, readErr = h.store.Setting(ctx, mailSyncHealthKey, &state)
		}
		if readErr == nil {
			out = h.mailIncidents(state)
		}
	}
	if c := h.connectors.Get(larksyncwire.ConnectorID); c != nil && h.sourceArchiveEnabled(c.ID()) {
		if local, ok := c.(localSourceSync); ok {
			incidents, err := local.SourceSyncIncidents(ctx)
			if err != nil {
				readErr = errors.Join(readErr, err)
			}
			out = append(out, incidents...)
		}
	}
	if h.connectors != nil {
		var connState connectorSyncState
		var connReadErr error
		if h.store != nil {
			_, connReadErr = h.store.Setting(ctx, connectorSyncHealthKey, &connState)
		}
		if connReadErr != nil {
			readErr = errors.Join(readErr, connReadErr)
		} else {
			out = append(out, h.connectorSyncIncidents(ctx, &connState, h.sourceHealthTime(), false)...)
		}
	}
	incidents, err := h.sources().Incidents(ctx, h.sourceHealthTime)
	if err != nil {
		readErr = errors.Join(readErr, err)
	}
	return append(out, incidents...), readErr
}

func (h *Manager) statusHealthConnectors() []connector.Connector {
	if h.connectors == nil {
		return nil
	}
	var out []connector.Connector
	for _, c := range h.connectors.All() {
		id := c.ID()
		if id == "mail" {
			continue
		}
		if _, local := c.(localSourceSync); local {
			continue
		}
		if !h.connectors.Enabled(id) || h.inboxVisibilityBlocksSource(id) {
			continue
		}
		if !c.Manifest().Has(connector.CapStatus) {
			continue
		}
		inbox := h.connectors.Feeds(id, connector.FeedInbox)
		archive := h.sourceArchiveEnabled(id)
		if !inbox && !archive {
			continue
		}
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b connector.Connector) int {
		return cmp.Compare(a.ID(), b.ID())
	})
	return out
}

func statusUnavailable(st string) bool {
	return st == "" || st == connector.StateError || st == connector.StateStarting
}

func (h *Manager) connectorSyncIncidents(ctx context.Context, state *connectorSyncState, now time.Time, mutate bool) []connectorwire.SyncIncident {
	conns := h.statusHealthConnectors()
	if len(conns) == 0 {
		return nil
	}
	var out []connectorwire.SyncIncident
	for _, c := range conns {
		id := c.ID()
		status := connector.StatusOf(ctx, c)
		inbox := h.connectors.Feeds(id, connector.FeedInbox)
		var prevRec connectorSyncRecord
		if state != nil && state.Connectors != nil {
			prevRec = state.Connectors[id]
		}
		if len(status.SyncHealth) == 0 {
			// Distinguish transient unavailable/error status from confirmed healthy recovery (LXH-R1-04):
			// during read-only reconciliation (mutate == false), carry forward persisted active incidents
			// so pending outbox notifications are not discarded while a status RPC fails; during mutate == true,
			// leave persisted state untouched and never reserve new notices from missing status.
			if !mutate && statusUnavailable(status.State) {
				for _, prevHealth := range prevRec.Stages {
					if !prevHealth.ActiveFailure() {
						continue
					}
					inc := connectorwire.SyncIncident{
						Source:       id,
						Health:       prevHealth,
						BlocksInbox:  inbox,
						OutageSince:  prevRec.OutageSince,
						P1After:      connectorOutageGrace,
						SingleNotice: true,
					}
					if inbox {
						inc.InboxSince = prevHealth.FailureSince
					}
					out = append(out, inc)
				}
			}
			continue
		}
		var beforeIncidents []connectorwire.SyncIncident
		for _, prevHealth := range prevRec.Stages {
			beforeIncidents = append(beforeIncidents, connectorwire.SyncIncident{
				Source:      id,
				Health:      prevHealth,
				OutageSince: prevRec.OutageSince,
			})
		}
		nextStages := make(map[connectorwire.SyncStage]connectorwire.SyncHealth, len(prevRec.Stages)+len(status.SyncHealth))
		for stage, rec := range prevRec.Stages {
			nextStages[stage] = rec
		}
		var afterIncidents []connectorwire.SyncIncident
		for _, rawHealth := range status.SyncHealth {
			sanitized, ok := rawHealth.ForKnowledge()
			if !ok || sanitized.Stage == "" || sanitized.State == connectorwire.SyncDisabled {
				continue
			}
			prev := prevRec.Stages[sanitized.Stage]
			if sanitized.LastP0At.IsZero() {
				sanitized.LastP0At = prev.LastP0At
			}
			if sanitized.LastP1At.IsZero() {
				sanitized.LastP1At = prev.LastP1At
			}
			// Only promote an unflagged non-rate-limit partial failure when the connector's own
			// observation timestamp (LastAttemptAt) proves the failure actually persisted through grace.
			// Never promote a stale cached snapshot using wall-clock now - FailureSince (LXH-R1-02).
			if sanitized.State == connectorwire.SyncPartial && !sanitized.Sustained &&
				sanitized.Code != connectorwire.SyncReadRateLimited &&
				!sanitized.FailureSince.IsZero() && !sanitized.LastAttemptAt.IsZero() &&
				sanitized.LastAttemptAt.Sub(sanitized.FailureSince) >= connectorOutageGrace {
				sanitized.Sustained = true
			}
			if sanitized.State == connectorwire.SyncHealthy {
				sanitized.Code = ""
				sanitized.FailureSince = time.Time{}
				sanitized.Failures = 0
				sanitized.Sustained = false
			}
			nextStages[sanitized.Stage] = sanitized
			inc := connectorwire.SyncIncident{
				Source:       id,
				Health:       sanitized,
				BlocksInbox:  inbox,
				P1After:      connectorOutageGrace,
				SingleNotice: true,
			}
			if inbox && sanitized.ActiveFailure() {
				inc.InboxSince = sanitized.FailureSince
			}
			afterIncidents = append(afterIncidents, inc)
		}
		if len(afterIncidents) == 0 {
			continue
		}
		outageSince := connectorwire.SyncOutageStart(beforeIncidents, afterIncidents, now)
		for i := range afterIncidents {
			afterIncidents[i].OutageSince = outageSince
		}
		if mutate && state != nil {
			if state.Connectors == nil {
				state.Connectors = make(map[string]connectorSyncRecord)
			}
			state.Connectors[id] = connectorSyncRecord{
				OutageSince: outageSince,
				Stages:      nextStages,
			}
		}
		out = append(out, afterIncidents...)
	}
	return out
}

type localSourceSync interface {
	SourceSyncIncidents(context.Context) ([]connectorwire.SyncIncident, error)
	QueueSourceSyncNotices(context.Context, time.Time, func(connectorwire.SyncNotice) assistantwire.Notification) error
}

func (h *Manager) sourceArchiveEnabled(id string) bool {
	return h.connectors.Enabled(id) && h.connectors.Feeds(id, connector.FeedArchive) && !h.kbOff() && !h.kbReadOnly() && !h.inboxVisibilityBlocksSource(id)
}

func (h *Manager) mailIncidents(state mailSyncState) []connectorwire.SyncIncident {
	inbox := h.connectors.Feeds("mail", connector.FeedInbox)
	archive := h.connectors.Feeds("mail", connector.FeedArchive)
	var out []connectorwire.SyncIncident
	for _, record := range h.projectMailSync(state.Stages, h.connectors.Enabled("mail"), &inbox, &archive) {
		entry := false
		var since time.Time
		switch record.Stage {
		case connectorwire.SyncInboxAccounts:
			entry, since = true, record.FailureSince
		case connectorwire.SyncInboxAccount:
			var observed bool
			since, observed = state.InboxBlockedSince[record.Subject]
			entry = !since.IsZero() || !observed && record.State == connectorwire.SyncReconnect
		case connectorwire.SyncArchiveAccounts, connectorwire.SyncArchiveAccount:
		default:
			continue // stage outcomes roll up into the account outcome
		}
		out = append(out, connectorwire.SyncIncident{Source: "mail", Category: connectorwire.SyncCategoryMail, Health: record, BlocksInbox: entry, InboxSince: since,
			OutageSince: state.Outages[record.Subject]})
	}
	return out
}

// QueueSourceSyncNotices reserves each source's notices on the same row that
// owns its health. Each edit rechecks the current state under the write lock.
func (h *Manager) QueueSourceSyncNotices(ctx context.Context, at time.Time, build func(connectorwire.SyncNotice) assistantwire.Notification) error {
	select {
	case <-h.started:
	default:
		return nil
	}
	store, ok := h.store.(sourceSyncNoticeStore)
	if !ok {
		return nil
	}
	if h.mail != nil && h.connectors.Enabled("mail") {
		if err := store.UpdateSettingWithPushes(ctx, mailSyncHealthKey, at, func(raw json.RawMessage) (json.RawMessage, []assistantwire.Notification, error) {
			var state mailSyncState
			if len(raw) > 0 {
				if err := json.Unmarshal(raw, &state); err != nil {
					return nil, nil, err
				}
			}
			incidents := h.mailIncidents(state)
			issued := connectorwire.SyncNotices(incidents, at, true)
			if len(issued) == 0 {
				return nil, nil, nil
			}
			for _, incident := range incidents {
				record := incident.Health
				// A disabled projection has no timestamps. Keep its durable history.
				if record.State != connectorwire.SyncDisabled {
					state.Stages[record.Stage][record.Subject] = record
				}
			}
			next, err := json.Marshal(state)
			return next, renderSourceSyncNotices(issued, build), err
		}); err != nil {
			return err
		}
	}
	if c := h.connectors.Get(larksyncwire.ConnectorID); c != nil && h.sourceArchiveEnabled(c.ID()) {
		if local, ok := c.(localSourceSync); ok {
			if err := local.QueueSourceSyncNotices(ctx, at, build); err != nil {
				return err
			}
		}
	}
	if len(h.statusHealthConnectors()) > 0 {
		if err := store.UpdateSettingWithPushes(ctx, connectorSyncHealthKey, at, func(raw json.RawMessage) (json.RawMessage, []assistantwire.Notification, error) {
			var state connectorSyncState
			if len(raw) > 0 {
				if err := json.Unmarshal(raw, &state); err != nil {
					return nil, nil, err
				}
			}
			beforeJSON, _ := json.Marshal(state)
			incidents := h.connectorSyncIncidents(ctx, &state, at, true)
			issued := connectorwire.SyncNotices(incidents, at, true)
			for _, incident := range incidents {
				if rec, ok := state.Connectors[incident.Source]; ok && rec.Stages != nil {
					rec.Stages[incident.Health.Stage] = incident.Health
					state.Connectors[incident.Source] = rec
				}
			}
			next, err := json.Marshal(state)
			if err != nil {
				return nil, nil, err
			}
			if len(issued) == 0 && string(next) == string(beforeJSON) {
				return nil, nil, nil
			}
			return next, renderSourceSyncNotices(issued, build), nil
		}); err != nil {
			return err
		}
	}
	return h.sources().QueueNotices(ctx, at, build)
}

type sourceSyncNoticeStore interface {
	UpdateSettingWithPushes(context.Context, string, time.Time, func(json.RawMessage) (json.RawMessage, []assistantwire.Notification, error)) error
}

func renderSourceSyncNotices(notices []connectorwire.SyncNotice, build func(connectorwire.SyncNotice) assistantwire.Notification) []assistantwire.Notification {
	out := make([]assistantwire.Notification, 0, len(notices))
	for _, n := range notices {
		out = append(out, build(n))
	}
	return out
}
