package node

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net"

	"github.com/tailscale/go-winio"
	"golang.org/x/sys/windows"

	"github.com/nwverse/persona/server/internal/acceptloop"
)

// Node.js net.connect(path) needs a named pipe on Windows. Keep the filesystem
// path for Go clients and runtime packages. Only children get the pipe address.
func (rh *RuntimeHost) listenCompanions(ctx context.Context) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	name := `\\.\pipe\persona-runtime-` + hex.EncodeToString(nonce[:])
	ln, err := winio.ListenPipe(name, &winio.PipeConfig{
		SecurityDescriptor: "D:P(A;;GA;;;" + user.User.Sid.String() + ")",
	})
	if err != nil {
		return err
	}
	rh.companionPath = name
	context.AfterFunc(ctx, func() { _ = ln.Close() })
	go acceptloop.Run(ctx, ln, rh.logger.Printf, func(c net.Conn) { go rh.serve(ctx, c) })
	return nil
}
