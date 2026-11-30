package devices

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestUsageRefreshPublishesPastWarmCache(t *testing.T) {
	d := newTestDevices(t)
	var starts atomic.Int32
	finished := time.Now().UTC()
	attachUsageNode(t, d, "mac", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		switch method {
		case "usage.refresh.status":
			if starts.Load() == 0 {
				return proto.UsageRound{Status: "idle"}, nil
			}
			return proto.UsageRound{Status: "failed", FinishedAt: finished}, nil
		case "usage.refresh":
			starts.Add(1)
			return proto.UsageRound{Status: "running"}, nil
		default:
			return proto.UsageSnapshot{Enabled: true}, nil
		}
	})
	d.usageWin.extra = func(time.Time) []proto.UsageAccount {
		val := "1.00"
		if starts.Load() > 0 {
			val = "7.50"
		}
		return []proto.UsageAccount{{Provider: "claude", Name: "DeepSeek", SampledAt: finished, Balance: &proto.UsageBalance{Total: val}, Probe: &proto.UsageProbe{At: &finished, Stage: "key", Code: "EXIT_17", Reason: "key_unavailable"}}}
	}
	mux := http.NewServeMux()
	d.usageWindowRoutes(mux)
	call := func(method, path string) struct {
		Round    proto.UsageRound
		Accounts []proto.UsageAccount
	} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(method, path, nil))
		var resp struct {
			Round    proto.UsageRound
			Accounts []proto.UsageAccount
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		return resp
	}
	if call("GET", "/api/v1/usage/windows").Accounts[0].Balance.Total != "1.00" {
		t.Fatal("missing initial balance")
	}
	if call("POST", "/api/v1/usage/refresh").Round.Status != "running" {
		t.Fatal("did not start")
	}
	r := call("GET", "/api/v1/usage/refresh")
	if r.Round.Status != "failed" || len(r.Accounts) != 1 || r.Accounts[0].Balance.Total != "7.50" || r.Accounts[0].Probe.Code != "EXIT_17" || starts.Load() != 1 {
		t.Fatalf("%+v", r)
	}
}
func attachUsageNode(t *testing.T, d *Devices, id string, handle func(context.Context, string, json.RawMessage) (any, error)) {
	c, n := net.Pipe()
	t.Cleanup(func() { c.Close(); n.Close() })
	manager, worker := rpc.New("manager", c), rpc.New("node", n)
	worker.OnRequest = handle
	go manager.Serve(context.Background(), c)
	go worker.Serve(context.Background(), n)
	m := newMachine(d, MachineConfig{ID: id})
	m.online, m.peer, m.info.OS = true, manager, "darwin"
	d.addEntry(m)
}

func TestUsageRefreshJoinsScheduledRoundOnSecondMac(t *testing.T) {
	for _, terminal := range []string{"success", "failed"} {
		t.Run(terminal, func(t *testing.T) {
			d := newTestDevices(t)
			var starts atomic.Int32
			var complete atomic.Bool
			finished := time.Now().UTC()
			for _, id := range []string{"idle", "running"} {
				attachUsageNode(t, d, id, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
					if method == "usage.refresh" {
						starts.Add(1)
					}
					if method == "usage.windows" {
						return proto.UsageSnapshot{Enabled: true}, nil
					}
					if id == "running" && complete.Load() {
						return proto.UsageRound{Status: terminal, FinishedAt: finished}, nil
					}
					return proto.UsageRound{Status: id}, nil
				})
			}
			d.usageWin.extra = func(time.Time) []proto.UsageAccount {
				return []proto.UsageAccount{{Provider: "claude", Name: "DeepSeek", SampledAt: finished, Balance: &proto.UsageBalance{Total: "7.50"}}}
			}
			w := httptest.NewRecorder()
			d.usageRefresh(w, httptest.NewRequest("POST", "/api/v1/usage/refresh", nil))
			var out struct {
				Round    proto.UsageRound
				Accounts []proto.UsageAccount
				Version  string
			}
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Round.Status != "running" || starts.Load() != 0 {
				t.Fatalf("%v %+v starts %d", err, out, starts.Load())
			}
			complete.Store(true)
			w = httptest.NewRecorder()
			d.usageRefresh(w, httptest.NewRequest("GET", "/api/v1/usage/refresh", nil))
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Round.Status != terminal || !out.Round.FinishedAt.Equal(finished) || out.Version == "" || len(out.Accounts) != 1 || out.Accounts[0].Balance.Total != "7.50" || starts.Load() != 0 {
				t.Fatalf("%v %+v starts %d", err, out, starts.Load())
			}
		})
	}
}

func TestUsageRefreshDoesNotStartAnAmbiguousReporter(t *testing.T) {
	d := newTestDevices(t)
	var starts atomic.Int32
	for _, id := range []string{"mac-a", "mac-b"} {
		attachUsageNode(t, d, id, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			if method == "usage.refresh" {
				starts.Add(1)
			}
			return proto.UsageRound{Status: "idle"}, nil
		})
	}
	w := httptest.NewRecorder()
	d.usageRefresh(w, httptest.NewRequest("POST", "/api/v1/usage/refresh", nil))
	var out struct{ Round proto.UsageRound }
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || len(out.Round.Errors) != 1 || out.Round.Errors[0].Code != "MULTIPLE_REPORTERS" || starts.Load() != 0 {
		t.Fatalf("%v %+v starts %d", err, out, starts.Load())
	}
}
