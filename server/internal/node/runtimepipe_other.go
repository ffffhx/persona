//go:build !windows

package node

import "context"

// On Unix the JavaScript companions dial the host socket directly.
func (rh *RuntimeHost) listenCompanions(context.Context) error {
	rh.companionPath = rh.path
	return nil
}
