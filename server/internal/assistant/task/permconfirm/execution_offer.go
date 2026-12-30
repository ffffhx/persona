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

// OfferSelectable reports whether an execution permission offer can be confirmed by the owner
// on a decision card: either directly verified in its offered mode, or via the explicit narrowed
// default fallback when a requested mode is unsupported. A nil offer requires no execution binding.
func OfferSelectable(offer *assistantwire.TodoExecutionPermission) bool {
	if offer == nil {
		return true
	}
	if len(offer.AllowedModes) == 0 {
		return false
	}
	if offer.Reason == "unsupported" && len(offer.AllowedModes) == 1 && offer.AllowedModes[0] == proto.ModeDefault {
		return true
	}
	return offer.Reason == "" && slices.Contains(offer.AllowedModes, offer.Mode)
}

// ValidateDecisionExecutionOffers refuses a needs_user decision before saving or sending its card
// when any grants_execute=true option resolves to an unselectable/blocked execution permission offer
// (such as allowed_modes=[] or reason=native_default_unpinned).
func ValidateDecisionExecutionOffers(
	options []assistantwire.TodoDecisionOption,
	resolveOffer func(index int) *assistantwire.TodoExecutionPermission,
) error {
	if resolveOffer == nil {
		return nil
	}
	var blocked []string
	var hints []string
	seenHint := map[string]bool{}
	addHint := func(h string) {
		if !seenHint[h] {
			seenHint[h] = true
			hints = append(hints, h)
		}
	}
	for i, opt := range options {
		if !opt.GrantsExecute {
			continue
		}
		offer := resolveOffer(i)
		if OfferSelectable(offer) {
			continue
		}
		reason := cmp.Or(strings.TrimSpace(offer.Reason), "unverified")
		if cause := strings.TrimSpace(string(offer.UnverifiedCause)); cause != "" && cause != reason {
			reason += " (" + cause + ")"
		}
		var target []string
		if offer.Machine != "" {
			target = append(target, "machine="+offer.Machine)
		}
		if offer.Launcher != "" {
			target = append(target, "launcher="+offer.Launcher)
		}
		if offer.RoleHandle != "" {
			target = append(target, "role="+offer.RoleHandle)
		}
		if offer.Host != "" {
			target = append(target, "host="+offer.Host)
		}
		if offer.Mode != "" {
			target = append(target, "mode="+offer.Mode)
		}
		if offer.Workspace != "" {
			target = append(target, "workspace="+offer.Workspace)
		}
		detail := fmt.Sprintf("options[%d] (%q): reason=%s, allowed_modes=[%s]", i, opt.Label, reason, strings.Join(offer.AllowedModes, ", "))
		if len(target) > 0 {
			detail += " [" + strings.Join(target, ", ") + "]"
		}
		blocked = append(blocked, detail)
		switch offer.Reason {
		case ReasonMachineUnreachable:
			addHint("choose an online/reachable execution_target.machine or wait for the target computer to reconnect")
		case ReasonWorkspaceUnverified:
			addHint("provide an absolute execution_target.workspace path on the target computer")
		case "readonly":
			addHint("specify a non-readonly execution_target role/launcher and a writable execution_target.mode")
		default:
			addHint("pass an explicit verifiable execution_target (machine, launcher, workspace, mode, role, host — e.g. mode=\"bypassPermissions\" for terminal Codex or a verified launcher) on the grants_execute option, or pin a verifiable permission_mode on the target tier/role in Settings")
		}
	}
	if len(blocked) == 0 {
		return nil
	}
	return fmt.Errorf(
		"needs_user is refused before saving or sending the decision card because grants_execute option(s) resolved to unselectable execution permissions: %s. Fix: %s (or omit grants_execute if the option does not authorize writable execution)",
		strings.Join(blocked, "; "),
		strings.Join(hints, "; "),
	)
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
