package connectorwire

import (
	"context"
	"errors"
)

// ScopeGranter is a connector that can add permission scopes to the account it is already signed in to. The manager
// asks the user before it starts anything and checks the account around it (extmgr/connector_scope_grant.go).
type ScopeGranter interface {
	// ScopeAccount reads the signed-in account past any cache; its ID is empty when nobody is signed in.
	ScopeAccount(ctx context.Context) (ScopeAccount, error)
	// StartScopeLogin starts adding scopes; ErrLoginPending while another sign-in is under way.
	StartScopeLogin(ctx context.Context, scopes []string) (ScopeLogin, error)
	Logout(ctx context.Context) error
}

// ErrLoginPending: another sign-in of the connector is under way.
var ErrLoginPending = errors.New("a sign-in is already under way")

// ScopeAccountID identifies the signed-in account at the connector's service.
type ScopeAccountID string

// ScopeAccount is who is signed in, through which app, and the scopes granted.
type ScopeAccount struct {
	ID        ScopeAccountID
	App, Name string
	Scopes    []string
}

// ScopeLogin is one authorization under way.
type ScopeLogin struct {
	URL    string          // what the user opens
	Done   <-chan struct{} // closed once it has ended
	Err    func() error    // how it ended, after Done
	Cancel func()
}
