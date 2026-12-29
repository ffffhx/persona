package permconfirm

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Actionable refusal reasons for execution permission offers and scope validation.
const (
	ReasonNativeUnpinned      = "native_default_unpinned"
	ReasonMachineUnreachable  = "machine_unreachable"
	ReasonWorkspaceUnverified = "workspace_unverified"
	ReasonTargetUnresolved    = "target_unresolved"
	ReasonHostMismatch        = "host_mismatch"
	ReasonTargetChanged       = "target_changed"
	ReasonPredecessorChanged  = "predecessor_changed"

	ScopeReasonPredecessorMissing     = "scope_predecessor_missing"
	ScopeReasonPredecessorNotReadonly = "scope_predecessor_not_readonly"
	ScopeReasonDecisionNotFound       = "scope_decision_not_found"
	ScopeReasonDecisionNoGrant        = "scope_decision_no_grant"
	ScopeReasonDecisionNotCard        = "scope_decision_not_card"
	ScopeReasonPredecessorMismatch    = "scope_predecessor_mismatch"
	ScopeReasonDecisionStale          = "scope_decision_stale"
	ScopeReasonDecisionMissingRound   = "scope_decision_missing_round"
	ScopeReasonScopeChanged           = "scope_revision_changed"
	ReasonProviderSwitchEscalation    = "provider_switch_escalation"
)

// GrantTargetMachine returns the approved execution target machine for a decision grant,
// falling back to SourceMachine for legacy rows recorded before ExecutionMachine existed.
func GrantTargetMachine(grant db.TodoDecisionRow) string {
	return cmp.Or(grant.ExecutionMachine, grant.SourceMachine)
}

// ValidateExecutionTargetInput validates an optional reviewer-proposed writable continuation target.
// Execution targets bind machine, launcher, workspace, mode, role, and host; model is a non-binding
// launch preference and is intentionally excluded from execution permission binding.
func ValidateExecutionTargetInput(grantsExecute bool, machine, launcher, workspace, mode, role, host string, checkHost func(string) error) error {
	hasAny := machine != "" || launcher != "" || workspace != "" || mode != "" || role != "" || host != ""
	if !hasAny {
		return nil
	}
	if !grantsExecute {
		return errors.New("execution_target requires grants_execute=true")
	}
	if workspace != "" && !proto.NodeAbs(workspace) {
		return fmt.Errorf("execution_target.workspace %q must be an absolute path", workspace)
	}
	if mode != "" {
		switch mode {
		case proto.ModeDefault, "acceptEdits", "auto", proto.ModeBypass:
		default:
			return fmt.Errorf("execution_target.mode %q must be a writable permission mode (default, acceptEdits, auto, or bypassPermissions)", mode)
		}
	}
	if host != "" && checkHost != nil {
		if err := checkHost(host); err != nil {
			return fmt.Errorf("execution_target.host: %w", err)
		}
	}
	return nil
}

// BuildExecutionOfferWithTarget derives the owner decision card execution permission offer from preview,
// binding the offer revision to the resolved execution target fields (machine, launcher, agent, host,
// workspace, role, mode, source, reason, allowed_modes), canonical predecessor session, scope revision,
// and proposed target descriptor, while surfacing actionable refusal reasons instead of generic "unverified".
// Model is a launch preference (not displayed on TodoExecutionPermission or persisted on TodoDecisionRow)
// and is intentionally excluded from the offer revision.
func BuildExecutionOfferWithTarget(
	preview assistantwire.TaskPermissionPreview,
	previewDiagnostic string,
	predMachine, sessionID string,
	linkedAt time.Time,
	scope string,
	targetKey any,
) *assistantwire.TodoExecutionPermission {
	offer := &assistantwire.TodoExecutionPermission{
		Mode: cmp.Or(preview.Effective, preview.Requested, proto.ModeDefault), Source: preview.Source,
		RoleLabel: preview.RoleLabel, RoleHandle: preview.RoleHandle, Machine: preview.Machine, Launcher: preview.Launcher,
		Agent: preview.Agent, Host: preview.Host, Workspace: preview.Workspace, Reason: preview.Reason,
		AllowedModes: preview.AllowedModes, UnverifiedCause: offerCause(unverifiedCause(preview)),
	}
	switch {
	case preview.Source == "native":
		// A new writable grant always needs a verifiable explicit mode.
		offer.Reason, offer.AllowedModes = ReasonNativeUnpinned, []string{}
		offer.UnverifiedCause = cmp.Or(offerCause(preview.UnverifiedCause), assistantwire.OfferUnverifiedCauseAgentSettings)
	case offer.Mode == proto.ModePlan || offer.Reason == "readonly":
		offer.Reason, offer.AllowedModes, offer.UnverifiedCause = "readonly", []string{}, ""
	case offer.Reason == "unsupported" && slices.Contains(offer.AllowedModes, proto.ModeDefault):
		// A narrower alternative requires its own explicit selection.
		offer.AllowedModes = []string{proto.ModeDefault}
	case offer.Reason == "unverified" && previewDiagnostic != "":
		offer.Reason, offer.AllowedModes = previewDiagnostic, []string{}
	case offer.Reason != "":
		offer.AllowedModes = []string{}
	}
	if offer.AllowedModes == nil {
		offer.AllowedModes = []string{}
	}
	// Hash bound offer fields (excluding non-binding preview.Model) together with predecessor and scope provenance.
	offer.Revision = Revision([]any{
		offer.Mode, offer.Source, offer.RoleLabel, offer.RoleHandle, offer.Machine, offer.Launcher,
		offer.Agent, offer.Host, offer.Workspace, offer.Reason, offer.AllowedModes,
		preview.Requested, preview.Effective,
		predMachine, sessionID, linkedAt, scope, targetKey,
	})
	return offer
}

// RefreshAskOptionOffersForEach re-evaluates each pending decision option's permission offer
// against live settings using its own proposed target, reporting distinct drift reasons.
func RefreshAskOptionOffersForEach(
	options []assistantwire.TodoDecisionOption,
	fetchOffer func(index int, opt assistantwire.TodoDecisionOption) *assistantwire.TodoExecutionPermission,
) []assistantwire.TodoDecisionOption {
	if !slices.ContainsFunc(options, func(o assistantwire.TodoDecisionOption) bool { return o.ExecutionPermission != nil }) {
		return options
	}
	cloned := slices.Clone(options)
	for i, o := range cloned {
		if o.ExecutionPermission == nil {
			continue
		}
		offer := fetchOffer(i, o)
		prev := o.ExecutionPermission
		switch {
		case offer == nil:
			cloned[i].ExecutionPermission = &assistantwire.TodoExecutionPermission{
				Mode: proto.ModeDefault, Source: "device", Reason: ReasonPredecessorChanged, UnverifiedCause: assistantwire.OfferUnverifiedCauseCardOutdated, AllowedModes: []string{},
			}
		case offer.Workspace != prev.Workspace || (prev.Machine != "" && offer.Machine != "" && offer.Machine != prev.Machine):
			drifted := *offer
			drifted.Mode = cmp.Or(offer.Mode, proto.ModeDefault)
			drifted.Reason = ReasonTargetChanged
			drifted.UnverifiedCause = assistantwire.OfferUnverifiedCauseCardOutdated
			drifted.AllowedModes = []string{}
			drifted.Revision = ""
			cloned[i].ExecutionPermission = &drifted
		default:
			cloned[i].ExecutionPermission = offer
		}
	}
	return cloned
}

// DiagnoseContinuationDecision validates an execute-granting decision card recorded after linkedAt
// and before scopeAt, returning the matched row or a distinct machine-readable refusal reason.
// priorScope is the brief's scope revision immediately before the work_mode=execute transition:
// when the decision recorded an approved scope revision, priorScope must match it verbatim;
// otherwise priorScope must not post-date the decision (blocking rebind after intermediate scope edits).
func DiagnoseContinuationDecision(
	decisions []db.TodoDecisionRow,
	todoID, decisionID, machineID, sessionID, askDecisionPrefix string,
	linkedAt, scopeAt, priorScope time.Time,
) (db.TodoDecisionRow, string) {
	if decisionID == "" {
		return db.TodoDecisionRow{}, ScopeReasonDecisionNotFound
	}
	if linkedAt.IsZero() {
		return db.TodoDecisionRow{}, ScopeReasonPredecessorMissing
	}
	for _, decision := range decisions {
		if decision.ID != decisionID || decision.TodoID != todoID {
			continue
		}
		if !decision.GrantsExecute {
			return db.TodoDecisionRow{}, ScopeReasonDecisionNoGrant
		}
		if decision.Source != db.DecisionCard {
			return db.TodoDecisionRow{}, ScopeReasonDecisionNotCard
		}
		if decision.SourceMachine != machineID || decision.SourceSession != sessionID {
			return db.TodoDecisionRow{}, ScopeReasonPredecessorMismatch
		}
		if !decision.CreatedAt.After(linkedAt) || decision.CreatedAt.After(scopeAt) {
			return db.TodoDecisionRow{}, ScopeReasonDecisionStale
		}
		stamp, ok := strings.CutPrefix(decision.SourceMessage, askDecisionPrefix)
		if !ok {
			return db.TodoDecisionRow{}, ScopeReasonDecisionMissingRound
		}
		asked, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil {
			return db.TodoDecisionRow{}, ScopeReasonDecisionMissingRound
		}
		if !asked.After(linkedAt) || asked.After(decision.CreatedAt) {
			return db.TodoDecisionRow{}, ScopeReasonDecisionStale
		}
		if decision.ExecutionScopeRevision != "" {
			approvedScope, err := time.Parse(time.RFC3339Nano, decision.ExecutionScopeRevision)
			if err != nil || priorScope.IsZero() || !priorScope.Equal(approvedScope) {
				return db.TodoDecisionRow{}, ScopeReasonScopeChanged
			}
		} else if !priorScope.IsZero() && priorScope.After(decision.CreatedAt) {
			return db.TodoDecisionRow{}, ScopeReasonScopeChanged
		}
		return decision, ""
	}
	return db.TodoDecisionRow{}, ScopeReasonDecisionNotFound
}
