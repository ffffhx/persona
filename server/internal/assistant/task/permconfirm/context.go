package permconfirm

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

type executionModeKey struct{}
type executionRevisionKey struct{}
type verifiedExecutionKey struct{}
type verifiedScopeRevisionKey struct{}

// ErrExecutionPermissionChanged reports that a previously offered or confirmed
// execution permission no longer matches the current target, settings, or scope.
var ErrExecutionPermissionChanged = i18n.ErrEnglish("assistant-reports.execution_permission_changed")

// ExecutionMode returns the explicit execution mode selected on an owner decision card.
func ExecutionMode(ctx context.Context) string {
	mode, _ := ctx.Value(executionModeKey{}).(string)
	return mode
}

// ExecutionRevision returns the displayed execution offer revision sent by an owner decision card.
func ExecutionRevision(ctx context.Context) string {
	rev, _ := ctx.Value(executionRevisionKey{}).(string)
	return rev
}

// VerifiedOffer returns the execution permission offer validated for the current answer.
func VerifiedOffer(ctx context.Context) *assistantwire.TodoExecutionPermission {
	offer, _ := ctx.Value(verifiedExecutionKey{}).(*assistantwire.TodoExecutionPermission)
	return offer
}

// WithExecution attaches the owner-selected execution mode and offer revision to ctx.
func WithExecution(ctx context.Context, mode, revision string) context.Context {
	ctx = context.WithValue(ctx, executionModeKey{}, mode)
	return context.WithValue(ctx, executionRevisionKey{}, revision)
}

// VerifiedScopeRevision returns the brief scope revision validated alongside the current offer.
func VerifiedScopeRevision(ctx context.Context) string {
	rev, _ := ctx.Value(verifiedScopeRevisionKey{}).(string)
	return rev
}

// WithVerifiedOffer attaches the freshly verified execution permission offer to ctx.
func WithVerifiedOffer(ctx context.Context, offer *assistantwire.TodoExecutionPermission) context.Context {
	return context.WithValue(ctx, verifiedExecutionKey{}, offer)
}

// WithVerifiedScopeRevision attaches the brief scope revision active when the offer was verified.
func WithVerifiedScopeRevision(ctx context.Context, scopeRevision string) context.Context {
	return context.WithValue(ctx, verifiedScopeRevisionKey{}, scopeRevision)
}

// ParseRouteExecution validates optional execution_mode/execution_revision route inputs.
// It returns (ctx, true) to continue, or invokes writeBad and returns (ctx, false).
func ParseRouteExecution(ctx context.Context, mode, revision string, invalid bool, writeBad func()) (context.Context, bool) {
	if mode == "" && revision == "" {
		return ctx, true
	}
	if mode == "" || invalid {
		writeBad()
		return ctx, false
	}
	return WithExecution(ctx, mode, revision), true
}

// ApplyDecisionProvenance records the verified execution grant on row when applicable.
// Execution grants bind machine, mode, source, workspace, role, launcher, host, agent,
// and brief scope revision; model remains a non-binding launch preference.
func ApplyDecisionProvenance(ctx context.Context, row *db.TodoDecisionRow) {
	offer := VerifiedOffer(ctx)
	mode := ExecutionMode(ctx)
	if !row.GrantsExecute || mode == "" || offer == nil {
		return
	}
	row.ExecutionMachine, row.ExecutionMode, row.ExecutionSource, row.ExecutionWorkspace = offer.Machine, mode, offer.Source, offer.Workspace
	row.ExecutionRole = offer.RoleHandle
	row.ExecutionLauncher, row.ExecutionHost, row.ExecutionAgent = offer.Launcher, offer.Host, offer.Agent
	row.ExecutionScopeRevision = VerifiedScopeRevision(ctx)
	if mode != offer.Mode || offer.Reason == "unsupported" {
		row.ExecutionSource = "once"
	}
}

// CheckReplayExecutionMode verifies that a replayed answer asks for the same execution mode.
func CheckReplayExecutionMode(ctx context.Context, recordedMode string) error {
	if requested := ExecutionMode(ctx); requested != "" && requested != recordedMode {
		return ErrExecutionPermissionChanged
	}
	return nil
}
