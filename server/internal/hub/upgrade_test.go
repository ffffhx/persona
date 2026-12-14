package hub

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"
)

// Keep a real TLS POST outstanding until net/http has entered Shutdown.
// The handler must still have a live request context at that point.
func TestGracefulHTTPDrainCompletesInFlightRequest(t *testing.T) {
	h := newPublicTestHub(t)
	h.cfg.Public.TLSListen = "127.0.0.1:0"
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	if err := h.startPublic(ctx); err != nil {
		t.Fatal(err)
	}
	port, pin := h.tlsPin()
	draining := make(chan struct{})
	h.public.server.RegisterOnShutdown(func() { close(draining) })
	done := make(chan error, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stop()
		select {
		case <-draining:
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
			http.Error(w, "no shutdown", http.StatusRequestTimeout)
			return
		}
		if err := r.Context().Err(); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		io.WriteString(w, "drained")
	})
	go func() { done <- h.serveHTTPHandler(ctx, handler) }()
	client := pinnedTestClient(pin)
	defer client.CloseIdleConnections()
	resp, err := client.Post(fmt.Sprintf("https://127.0.0.1:%d/slow", port), "text/plain", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK || string(body) != "drained" {
		t.Fatalf("POST during drain: %s %q, %v", resp.Status, body, err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("HTTP shutdown did not finish")
	}
}
