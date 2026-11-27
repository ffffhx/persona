package devices

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A node that drops and comes straight back (a resident node restarting on a new binary) is not news: the machine
// shows online meanwhile and nothing goes to the apps; one that stays away shows offline once the grace is over.
func TestNodeReconnectGrace(t *testing.T) {
	h := newTestDevices(t)
	m := newMachine(h, MachineConfig{ID: "box", Name: "box"})
	m.reconnectGrace = 150 * time.Millisecond // this machine's own: no package var for another test's run to read
	h.addEntry(m)
	go h.reportLoop(h.ctx)
	m.online = true
	m.sessions = []proto.Session{{SessionID: "s1", Status: proto.StatusWorking}}
	h.report(false)
	seen := 0
	// machinesSent is how many reports since the last look said the machine is offline, and whether the last is online.
	machinesSent := func() (n int, online bool) {
		f := h.host()
		f.mu.Lock()
		defer f.mu.Unlock()
		online = true
		for _, st := range f.states[seen:] {
			if len(st.Machines) == 1 {
				online = st.Machines[0].Machine.Online
				if !online {
					n++
				}
			}
		}
		seen = len(f.states)
		return n, online
	}

	machinesSent()
	m.detach(errors.New("node exited"), false)
	if !m.snapshot().Online || m.sessionList()[0].Status != proto.StatusWorking {
		t.Fatal("a node that just disconnected shows offline at once")
	}
	time.Sleep(100 * time.Millisecond)
	if n, _ := machinesSent(); n != 0 {
		t.Fatalf("the apps were told about a disconnect within the grace (%d)", n)
	}
	time.Sleep(3 * m.reconnectGrace)
	if m.snapshot().Online || m.sessionList()[0].Status != proto.StatusUnknown {
		t.Fatal("still online after the grace")
	}
	if n, online := machinesSent(); n != 1 || online {
		t.Fatalf("offline after the grace: %d broadcasts, online %v", n, online)
	}
}

type blockingWarmStore struct {
	*memStore
	started chan struct{}
	release chan struct{}
}

func (s *blockingWarmStore) TakeSetting(ctx context.Context, key string, out any) (bool, error) {
	if key == warmKey {
		close(s.started)
		select {
		case <-s.release:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	return s.memStore.TakeSetting(ctx, key, out)
}

// Configure arriving from the hub handshake while Run is still reading hub.warm_machines must not
// start the machines before loadWarm finishes; otherwise their warm Home/DataDir and sessions are lost.
func TestRunLoadsWarmBeforeConfigureStartsMachines(t *testing.T) {
	ms := newMemStore()
	if err := ms.PutSetting(context.Background(), warmKey, savedWarm{
		SavedAt: time.Now(),
		Machines: map[string]warmMachine{
			"box": {
				Info:     proto.NodeInfo{Home: "/Users/alice", DataDir: "/Users/alice/.persona"},
				Sessions: []proto.Session{{SessionID: "chat-1", Cwd: "/Users/alice/.persona/assistant", Status: proto.StatusWorking}},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	st := &blockingWarmStore{memStore: ms, started: make(chan struct{}), release: make(chan struct{})}
	d := New(Options{Hub: &fakeHost{}, Store: st, Logf: func(string, ...any) {}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	<-st.started
	raw, _ := json.Marshal(MachineConfig{ID: "box", Name: "Box", Kind: kindLink})
	d.Configure(devicewire.Config{HubID: "hub-test", HubName: "test", HubVersion: "test", Machines: []json.RawMessage{raw}})
	close(st.release)

	select {
	case <-d.ready:
	case <-time.After(5 * time.Second):
		t.Fatal("devices did not become ready")
	}
	sum, ok := d.Summary("box")
	if !ok {
		t.Fatal("box missing from summary")
	}
	if sum.Home != "/Users/alice" || sum.DataDir != "/Users/alice/.persona" || !sum.Online {
		t.Fatalf("warm info lost across startup race: %+v", sum)
	}
	sess, ok := d.Session("box", "chat-1")
	if !ok || sess.Cwd != "/Users/alice/.persona/assistant" {
		t.Fatalf("warm sessions lost across startup race: ok=%v sess=%+v", ok, sess)
	}
}
