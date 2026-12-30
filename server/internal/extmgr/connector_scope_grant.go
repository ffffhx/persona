package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/cliwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// scopeGrantTool names the two cards of a scope request: the confirmation, and the link once it was allowed.
const scopeGrantTool = "connector_scope_grant"

// How long the user has for each card. Together they stay inside the 30 minutes a command hook waits
// (nodeclient.HookTimeout). The link's ends just before the ten minutes an authorization has (modules/lark/larkcli
// loginTimeout), so that running out of time is told apart from a failure.
var (
	scopeConfirmWait = 15 * time.Minute
	scopeLinkWait    = 10*time.Minute - 15*time.Second
)

// GrantConnectorScopes answers a node's lark.scope_grant: an assistant conversation wants more scopes for the account
// a connector is signed in to (connectorwire.ScopeGranter). The user confirms on the phone first, every time and
// themselves: no "Always allow", no supervisor and no autonomous answer counts. Only then does this start the
// authorization and show its link. Declined or unanswered, nothing runs. The caller going away withdraws the card and
// stops the authorization.
func (h *Manager) GrantConnectorScopes(ctx context.Context, machineID string, raw json.RawMessage) (any, error) {
	if h.machineByID(machineID) == nil {
		return nil, &rpc.Error{Code: extension.CodePermissionDenied, Message: "scope grant: not from a computer of this manager"}
	}
	var p proto.LarkScopeGrantRequest
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpc.Error{Code: "invalid_params", Message: "scope grant: " + err.Error()}
	}
	scopes, ok := proto.CleanLarkScopes(p.Scopes)
	if !ok || p.SessionID == "" {
		return nil, &rpc.Error{Code: "invalid_params", Message: "scope grant: a conversation and a list of scopes"}
	}
	const id = cliwire.ConnectorID
	if h.connectors == nil || !h.connectors.Enabled(id) {
		return nil, errors.New("scope grant: the connector is unavailable")
	}
	granter, ok := h.connectors.Get(id).(connectorwire.ScopeGranter)
	if !ok {
		return nil, errors.New("scope grant: the connector is unavailable")
	}
	if !h.scopeGrant.TryLock() {
		return proto.LarkScopeGrantReply{Outcome: proto.LarkScopeBusy}, nil
	}
	defer h.scopeGrant.Unlock()
	reply, err := h.grantScopes(ctx, id, granter, asker{machineID, string(p.SessionID)}, scopes)
	if err != nil {
		h.logf("scope grant: %s: %v", id, err)
	}
	return reply, nil
}

// grantScopes answers how the request ended; an error with it is only for the log.
func (h *Manager) grantScopes(ctx context.Context, id string, granter connectorwire.ScopeGranter, by asker, scopes []string) (proto.LarkScopeGrantReply, error) {
	ended := func(outcome string) (proto.LarkScopeGrantReply, error) {
		return proto.LarkScopeGrantReply{Outcome: outcome}, nil
	}
	failed := func(step string, err error) (proto.LarkScopeGrantReply, error) {
		return proto.LarkScopeGrantReply{Outcome: proto.LarkScopeFailed}, fmt.Errorf("%s: %w", step, err)
	}
	before, err := granter.ScopeAccount(ctx)
	if err != nil {
		return failed("read account", err)
	}
	if before.ID == "" {
		return ended(proto.LarkScopeNotSignedIn)
	}
	missing := missingScopes(before, scopes)
	if len(missing) == 0 {
		return proto.LarkScopeGrantReply{Outcome: proto.LarkScopeAlready, Scopes: scopes}, nil
	}
	name := before.Name
	if name == "" {
		name = string(before.ID)
	}
	if r := h.confirmScopes(ctx, by, name, missing); !r.UserAllowed() || r.Remembered {
		if r.UserDenied() {
			return proto.LarkScopeGrantReply{Outcome: proto.LarkScopeDeclined, Note: r.Message}, nil
		}
		return ended(proto.LarkScopeUnanswered)
	}
	// The card named an account: what was allowed holds for that one only.
	if now, err := granter.ScopeAccount(ctx); err != nil {
		return failed("read account again", err)
	} else if now.ID != before.ID || now.App != before.App {
		return ended(proto.LarkScopeNotSignedIn)
	}
	login, err := granter.StartScopeLogin(ctx, missing)
	if errors.Is(err, connectorwire.ErrLoginPending) {
		return ended(proto.LarkScopeBusy)
	}
	if err != nil {
		return failed("start", err)
	}
	defer login.Cancel()
	h.auditConnector(ctx, id, auditConnectorLoginStart, map[string]any{"scopes": missing})
	if outcome := h.awaitScopeLink(ctx, by, login, missing); outcome != "" {
		return ended(outcome)
	}
	if err := login.Err(); err != nil {
		return failed("finish", err)
	}
	// The login is stored by now, so it is checked even when the caller has just gone away.
	checkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	after, err := granter.ScopeAccount(checkCtx)
	if err != nil {
		return failed("read account after", err)
	}
	if after.ID == "" {
		return failed("finish", errors.New("no account is signed in afterwards"))
	}
	if after.ID != before.ID {
		if err := granter.Logout(checkCtx); err != nil {
			return failed("sign out another account", err)
		}
		h.auditConnector(checkCtx, id, auditConnectorLogout, nil)
		return ended(proto.LarkScopeAccountChanged)
	}
	if left := missingScopes(after, missing); len(left) > 0 {
		return proto.LarkScopeGrantReply{Outcome: proto.LarkScopePartial, Scopes: left}, nil
	}
	h.auditConnector(checkCtx, id, auditConnectorSignedIn, map[string]any{"account": name, "scopes": missing})
	return proto.LarkScopeGrantReply{Outcome: proto.LarkScopeGranted, Scopes: missing}, nil
}

func missingScopes(a connectorwire.ScopeAccount, scopes []string) []string {
	var out []string
	for _, s := range scopes {
		if !slices.Contains(a.Scopes, s) {
			out = append(out, s)
		}
	}
	return out
}

// confirmScopes asks the user on the phone: which scopes, for which account, and that the assistant asks.
func (h *Manager) confirmScopes(ctx context.Context, by asker, account string, scopes []string) proto.Resolution {
	ctx, cancel := context.WithTimeout(ctx, scopeConfirmWait)
	defer cancel()
	ix := h.scopeCard(by, proto.IxPermission, scopeConfirmWait)
	lang := h.userLang()
	ix.ToolTitle = i18n.T(lang, "hub-connectors.scope_grant_title")
	ix.Summary = i18n.T(lang, "hub-connectors.scope_grant_summary", i18n.Args{
		"account": account, "scopes": "• " + strings.Join(scopes, "\n• ")})
	ix.ToolInput, _ = json.Marshal(map[string]any{"scopes": scopes})
	r, _ := h.waitInteraction(ctx, ix)
	return r
}

// awaitScopeLink shows the authorization's link and waits until it has ended; "" says it has. The card goes away by
// itself then, and stops the authorization when the user cancels it there.
func (h *Manager) awaitScopeLink(ctx context.Context, by asker, login connectorwire.ScopeLogin, scopes []string) string {
	ctx, cancel := context.WithTimeout(ctx, scopeLinkWait)
	defer cancel()
	lang := h.userLang()
	stop := i18n.T(lang, "hub-connectors.scope_grant_cancel")
	question := i18n.T(lang, "hub-connectors.scope_grant_link_question")
	ix := h.scopeCard(by, proto.IxQuestion, scopeLinkWait)
	ix.CanCancel = true
	ix.Questions = []proto.Question{{
		Question: question, Header: i18n.T(lang, "hub-connectors.scope_grant_title"),
		Body: i18n.T(lang, "hub-connectors.scope_grant_link_body", i18n.Args{
			"url": login.URL, "scopes": "- `" + strings.Join(scopes, "`\n- `") + "`"}),
		BodyFormat: "markdown", Options: []proto.QuestionOption{{Label: stop}},
	}}
	cancelled := make(chan struct{})
	go func() {
		// Putting the card away or writing something else on it does not stop a link that may already be open.
		if r, err := h.waitInteraction(ctx, ix); err == nil && r.AnsweredBy == "" && !r.Late && (r.Cancel || r.Answers[question] == stop) {
			close(cancelled)
		}
	}()
	select {
	case <-login.Done:
		return ""
	case <-cancelled:
		return proto.LarkScopeCancelled
	case <-ctx.Done():
		return proto.LarkScopeTimedOut
	}
}

// scopeCard is what both cards share. Only the owner may answer them (proto.DecisionInPerson).
func (h *Manager) scopeCard(by asker, kind string, wait time.Duration) proto.Interaction {
	now := time.Now().UTC()
	return proto.Interaction{ID: "ix_" + randomHex(6), MachineID: by.machine, SessionID: by.session, SessionTitle: "Persona",
		Cwd: h.askerCwd(by), Kind: kind, ToolName: scopeGrantTool, DecisionClass: proto.DecisionInPerson,
		CreatedAt: now, ExpiresAt: now.Add(wait)}
}
