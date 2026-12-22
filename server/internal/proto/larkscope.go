package proto

import (
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/wireids"
)

// lark.scope_grant: an assistant conversation asks to add permission scopes to the Lark account lark-cli is already
// signed in to. The node only names the scopes; the manager asks the user on the phone, runs the authorization itself
// and gives the user its link (extmgr/connector_scope_grant.go). Signing in, signing out and switching accounts are not
// part of it.

// MethodLarkScopeGrant is the node's request to the manager. It answers once the authorization has ended.
const MethodLarkScopeGrant = "lark.scope_grant"

// LarkScopeGrantMost is how many scopes one request may name, so that the card can list every one of them.
const LarkScopeGrantMost = 20

// LarkScopeGrantRequest is what the node sends: the conversation that asks and the scopes.
type LarkScopeGrantRequest struct {
	SessionID wireids.SessionID `json:"session_id"`
	Scopes    []string          `json:"scopes"`
}

// LarkScopeGrantReply says how the request ended.
type LarkScopeGrantReply struct {
	Outcome string `json:"outcome"`
	// Scopes are the ones Outcome is about: those added, or for LarkScopePartial those still missing.
	Scopes []string `json:"scopes,omitempty"`
	// Note is what the user wrote when declining.
	Note string `json:"note,omitempty"`
}

// How a lark.scope_grant ended (LarkScopeGrantReply.Outcome).
const (
	LarkScopeGranted        = "granted"         // the user allowed it and finished the authorization
	LarkScopeAlready        = "already_granted" // the account has every scope: nobody was asked
	LarkScopeDeclined       = "declined"        // the user declined the card: nothing ran
	LarkScopeUnanswered     = "unanswered"      // the card ended without the user's answer: nothing ran
	LarkScopeNotSignedIn    = "not_signed_in"   // no account is signed in: the first sign-in is the user's
	LarkScopeBusy           = "busy"            // another authorization is under way
	LarkScopeCancelled      = "cancelled"       // the user cancelled after allowing
	LarkScopeTimedOut       = "timed_out"       // the link was not finished in time
	LarkScopePartial        = "partial"         // finished, but some scopes are still missing
	LarkScopeAccountChanged = "account_changed" // another account finished it: it was signed out again
	LarkScopeFailed         = "failed"          // lark-cli could not start or finish it
)

var larkScope = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]*(:[A-Za-z0-9_.-]+)*$`)
})

// CleanLarkScopes checks a list of scopes and drops repeats; false when it is empty, too long or holds a word that is
// no scope.
func CleanLarkScopes(scopes []string) ([]string, bool) {
	var out []string
	for _, s := range scopes {
		if len(s) > 100 || !larkScope().MatchString(s) {
			return nil, false
		}
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out, len(out) > 0 && len(out) <= LarkScopeGrantMost
}

// SplitLarkScopes reads a --scope value: scopes separated by spaces or commas.
func SplitLarkScopes(value string) ([]string, bool) {
	return CleanLarkScopes(strings.FieldsFunc(value, func(r rune) bool { return r == ' ' || r == ',' }))
}
