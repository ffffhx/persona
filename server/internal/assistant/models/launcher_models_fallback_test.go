package models

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const testEligibilityRefusalMsg = "Eligibility check failed: Your current account is not eligible for Antigravity, because it is not currently available in your location."

func setupEligibilityFallbackTest(t *testing.T) (*Component, *serviceHost) {
	t.Helper()
	c, h, _ := modelService(t)
	h.sessions = map[string][]proto.Session{
		"peer-a":   nil,
		"target-b": nil,
	}
	h.devices = []assistantwire.Device{
		{ID: "peer-a", Name: "Peer A", Online: true, Reachable: true},
		{ID: "target-b", Name: "Target B", Online: true, Reachable: true},
	}
	scopeTeamA1 := proto.RuntimeQuotaScope("agy", "agy@team-a") + ":acct-1"
	scopeTeamB1 := proto.RuntimeQuotaScope("agy", "agy@team-b") + ":acct-2"
	h.zshrc = map[string][]proto.Launcher{
		"peer-a": {
			{Name: "agy@team-a", Agent: "agy", Source: "agy", Assistant: true, QuotaScope: scopeTeamA1},
			{Name: "agy@team-b", Agent: "agy", Source: "agy", Assistant: true, QuotaScope: scopeTeamB1},
		},
		"target-b": {
			{Name: "agy@team-a", Agent: "agy", Source: "agy", Assistant: true, QuotaScope: scopeTeamA1},
			{Name: "agy@team-b", Agent: "agy", Source: "agy", Assistant: true, QuotaScope: scopeTeamB1},
		},
	}
	return c, h
}

func getMachineLauncherModels(t *testing.T, h *serviceHost, machine, launcher string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/machines/"+machine+"/launchers/"+launcher+"/models?purpose=assistant", nil)
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)
	return rec
}

func TestEligibilityFallbackPrefersOnlinePeerSnapshotAndKeepsNormalPath(t *testing.T) {
	c, h := setupEligibilityFallbackTest(t)
	var targetCalls atomic.Int32
	var targetRecovered atomic.Bool

	h.answerNode(assistantwire.DeviceLaunchersModels, func(machine string, raw json.RawMessage) (any, error) {
		var req struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		if machine == "peer-a" && req.Name == "agy@team-a" {
			return proto.LauncherModels{
				Agent: "agy",
				Models: []proto.AgentModel{
					{ID: "gemini-pro", Name: "Gemini Pro", Default: true, Efforts: []string{"low", "high"}},
					{ID: "gemini-flash", Name: "Gemini Flash"},
				},
				LocalDefault: &proto.LocalCLIDefault{Model: "peer-local-only"},
			}, nil
		}
		if machine == "target-b" && req.Name == "agy@team-a" {
			targetCalls.Add(1)
			if targetRecovered.Load() {
				return proto.LauncherModels{
					Agent: "agy",
					Models: []proto.AgentModel{
						{ID: "gemini-live-new", Name: "Gemini Live New", Default: true},
					},
				}, nil
			}
			return nil, &rpc.Error{Code: "internal", Message: testEligibilityRefusalMsg}
		}
		return nil, &rpc.Error{Code: "internal", Message: "unexpected request"}
	})

	// 1. Warm peer-a with a verified catalog.
	if rec := getMachineLauncherModels(t, h, "peer-a", "agy@team-a"); rec.Code != http.StatusOK {
		t.Fatalf("peer-a warm status = %d %s, want 200", rec.Code, rec.Body.String())
	}

	// 2. target-b hits eligibility refusal -> falls back to peer-a's verified snapshot with identical schema.
	rec := getMachineLauncherModels(t, h, "target-b", "agy@team-a")
	if rec.Code != http.StatusOK {
		t.Fatalf("target-b fallback status = %d %s, want 200", rec.Code, rec.Body.String())
	}
	if targetCalls.Load() != 1 {
		t.Fatalf("target-b live RPC calls = %d, want 1 (must always try live RPC first)", targetCalls.Load())
	}
	var got proto.LauncherModels
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if got.Agent != "agy" || len(got.Models) != 2 || got.Models[0].ID != "gemini-pro" || got.Models[1].ID != "gemini-flash" {
		t.Fatalf("unexpected fallback catalog: %+v", got)
	}
	if got.LocalDefault != nil {
		t.Fatalf("fallback leaked peer LocalDefault: %+v", got.LocalDefault)
	}

	// 3. Once target-b recovers, normal live path wins and refreshes Hub cache.
	targetRecovered.Store(true)
	rec2 := getMachineLauncherModels(t, h, "target-b", "agy@team-a")
	if rec2.Code != http.StatusOK {
		t.Fatalf("target-b recovered status = %d %s, want 200", rec2.Code, rec2.Body.String())
	}
	var got2 proto.LauncherModels
	if err := json.Unmarshal(rec2.Body.Bytes(), &got2); err != nil {
		t.Fatalf("unmarshal recovered response: %v", err)
	}
	if len(got2.Models) != 1 || got2.Models[0].ID != "gemini-live-new" {
		t.Fatalf("recovered live catalog = %+v, want gemini-live-new", got2)
	}
	// Verify Hub cache was refreshed with target-b's newer live catalog.
	c.models.CacheMu.Lock()
	entry := c.models.verifiedModelsByLauncher[verifiedLauncherModelKey{runtime: "agy", launcher: "agy@team-a"}]
	c.models.CacheMu.Unlock()
	if len(entry.catalog.Models) != 1 || entry.catalog.Models[0].ID != "gemini-live-new" {
		t.Fatalf("hub verified snapshot not refreshed: %+v", entry.catalog.Models)
	}
}

func TestEligibilityFallbackLivePeerProbeOnColdHubAndLauncherIsolation(t *testing.T) {
	_, h := setupEligibilityFallbackTest(t)
	var peerCalls atomic.Int32

	h.answerNode(assistantwire.DeviceLaunchersModels, func(machine string, raw json.RawMessage) (any, error) {
		var req struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		if machine == "peer-a" && req.Name == "agy@team-a" {
			peerCalls.Add(1)
			return proto.LauncherModels{
				Agent:  "agy",
				Models: []proto.AgentModel{{ID: "gemini-cold-peer", Name: "Gemini Cold Peer", Default: true}},
			}, nil
		}
		return nil, &rpc.Error{Code: "internal", Message: testEligibilityRefusalMsg}
	})

	// Cold Hub: peer-a has not been queried yet, but is online and advertises agy@team-a.
	rec := getMachineLauncherModels(t, h, "target-b", "agy@team-a")
	if rec.Code != http.StatusOK {
		t.Fatalf("cold hub peer fallback status = %d %s, want 200", rec.Code, rec.Body.String())
	}
	if peerCalls.Load() != 1 {
		t.Fatalf("peer-a live fallback calls = %d, want 1", peerCalls.Load())
	}
	var got proto.LauncherModels
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got.Models) != 1 || got.Models[0].ID != "gemini-cold-peer" {
		t.Fatalf("got models = %+v, want gemini-cold-peer", got.Models)
	}

	// Second call hits in-memory peer snapshot with zero extra peer RPCs.
	rec2 := getMachineLauncherModels(t, h, "target-b", "agy@team-a")
	if rec2.Code != http.StatusOK {
		t.Fatalf("warm peer snapshot fallback status = %d %s, want 200", rec2.Code, rec2.Body.String())
	}
	if peerCalls.Load() != 1 {
		t.Fatalf("peer-a live fallback calls after warm = %d, want still 1", peerCalls.Load())
	}

	// Launcher isolation: agy@team-b must NEVER borrow agy@team-a's verified catalog.
	recOther := getMachineLauncherModels(t, h, "target-b", "agy@team-b")
	if recOther.Code == http.StatusOK {
		t.Fatalf("agy@team-b unexpectedly borrowed agy@team-a catalog: %s", recOther.Body.String())
	}
}

func TestEligibilityFallbackUsesHubCacheWhenPeerGoesOffline(t *testing.T) {
	_, h := setupEligibilityFallbackTest(t)

	h.answerNode(assistantwire.DeviceLaunchersModels, func(machine string, raw json.RawMessage) (any, error) {
		if machine == "peer-a" {
			return proto.LauncherModels{
				Agent:  "agy",
				Models: []proto.AgentModel{{ID: "gemini-hub-cached", Name: "Gemini Hub Cached", Default: true}},
			}, nil
		}
		return nil, &rpc.Error{Code: "internal", Message: testEligibilityRefusalMsg}
	})

	// Warm via peer-a, then take peer-a offline.
	if rec := getMachineLauncherModels(t, h, "peer-a", "agy@team-a"); rec.Code != http.StatusOK {
		t.Fatalf("peer-a warm = %d %s", rec.Code, rec.Body.String())
	}
	h.mu.Lock()
	h.devices[0].Online = false
	h.devices[0].Reachable = false
	h.mu.Unlock()

	rec := getMachineLauncherModels(t, h, "target-b", "agy@team-a")
	if rec.Code != http.StatusOK {
		t.Fatalf("hub cache fallback status = %d %s, want 200", rec.Code, rec.Body.String())
	}
	var got proto.LauncherModels
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got.Models) != 1 || got.Models[0].ID != "gemini-hub-cached" {
		t.Fatalf("got models = %+v, want gemini-hub-cached", got.Models)
	}
}

func TestEligibilityFallbackNeverMasksAuthOfflineOrUnknownErrors(t *testing.T) {
	cases := []struct {
		name      string
		setup     func(t *testing.T, c *Component, h *serviceHost)
		launcher  string
		targetErr error
	}{
		{
			name:      "http_401_unauthenticated",
			launcher:  "agy@team-a",
			targetErr: &rpc.Error{Code: "internal", Message: "HTTP 401 UNAUTHENTICATED: credentials rejected"},
		},
		{
			name:      "sign_in_required",
			launcher:  "agy@team-a",
			targetErr: &rpc.Error{Code: proto.CodeAgyNotLoggedIn, Message: "Sign-in required for Antigravity"},
		},
		{
			name:      "signed_out_text",
			launcher:  "agy@team-a",
			targetErr: &rpc.Error{Code: "internal", Message: "account is signed out"},
		},
		{
			name:      "eligibility_plus_401_exclusion_wins",
			launcher:  "agy@team-a",
			targetErr: &rpc.Error{Code: "internal", Message: "Eligibility check failed: HTTP 401 UNAUTHENTICATED"},
		},
		{
			name:      "offline_error",
			launcher:  "agy@team-a",
			targetErr: apierr.ErrOffline,
		},
		{
			name:     "target_device_offline",
			launcher: "agy@team-a",
			setup: func(_ *testing.T, _ *Component, h *serviceHost) {
				h.mu.Lock()
				h.devices[1].Online = false
				h.devices[1].Reachable = false
				h.mu.Unlock()
			},
			targetErr: &rpc.Error{Code: "internal", Message: testEligibilityRefusalMsg},
		},
		{
			name:      "unknown_launcher_on_target",
			launcher:  "agy@unknown-ghost",
			targetErr: &rpc.Error{Code: "internal", Message: testEligibilityRefusalMsg},
		},
		{
			name:     "target_launcher_signed_out_health",
			launcher: "agy@team-a",
			setup: func(t *testing.T, c *Component, _ *serviceHost) {
				c.RecordHealth(t.Context(), "target-b", "agy@team-a", HealthResult{
					Ok:          false,
					NotLoggedIn: true,
					Agent:       "agy",
					Kind:        ErrKindNotLoggedIn,
					Err:         "signed out",
					Source:      HealthSourceCheck,
				})
			},
			targetErr: &rpc.Error{Code: "internal", Message: testEligibilityRefusalMsg},
		},
		{
			name:     "target_launcher_auth_failed_health",
			launcher: "agy@team-a",
			setup: func(t *testing.T, c *Component, _ *serviceHost) {
				c.RecordHealth(t.Context(), "target-b", "agy@team-a", HealthResult{
					Ok:     false,
					Agent:  "agy",
					Kind:   ErrKindAuth,
					Err:    "401 unauthorized",
					Source: HealthSourceCheck,
				})
			},
			targetErr: &rpc.Error{Code: "internal", Message: testEligibilityRefusalMsg},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, h := setupEligibilityFallbackTest(t)
			h.answerNode(assistantwire.DeviceLaunchersModels, func(machine string, raw json.RawMessage) (any, error) {
				if machine == "peer-a" {
					return proto.LauncherModels{
						Agent:  "agy",
						Models: []proto.AgentModel{{ID: "gemini-pro", Name: "Gemini Pro", Default: true}},
					}, nil
				}
				return nil, tc.targetErr
			})
			// Always warm peer-a so fallback data is ready if guards failed.
			if rec := getMachineLauncherModels(t, h, "peer-a", "agy@team-a"); rec.Code != http.StatusOK {
				t.Fatalf("peer-a warm = %d %s", rec.Code, rec.Body.String())
			}
			// Also seed verified snapshot under unknown launcher name directly to prove existence check blocks it.
			if tc.launcher == "agy@unknown-ghost" {
				c.recordVerifiedLauncherModels(t.Context(), "peer-a", tc.launcher, proto.LauncherModels{
					Agent:  "agy",
					Models: []proto.AgentModel{{ID: "should-not-leak", Name: "Should Not Leak"}},
				}, time.Now())
			}
			if tc.setup != nil {
				tc.setup(t, c, h)
			}
			rec := getMachineLauncherModels(t, h, "target-b", tc.launcher)
			if rec.Code == http.StatusOK {
				t.Fatalf("%s: unexpectedly returned HTTP 200 (%s); must NOT mask real failure", tc.name, rec.Body.String())
			}
		})
	}
}

func TestEligibilityFallbackRespectsPeerLogoutAndAccountSwitchInvalidation(t *testing.T) {
	t.Run("peer_signout_invalidates_cached_snapshot", func(t *testing.T) {
		c, h := setupEligibilityFallbackTest(t)
		h.answerNode(assistantwire.DeviceLaunchersModels, func(machine string, _ json.RawMessage) (any, error) {
			if machine == "peer-a" {
				return proto.LauncherModels{
					Agent:  "agy",
					Models: []proto.AgentModel{{ID: "gemini-before-logout", Name: "Gemini Before Logout", Default: true}},
				}, nil
			}
			return nil, &rpc.Error{Code: "internal", Message: testEligibilityRefusalMsg}
		})
		if rec := getMachineLauncherModels(t, h, "peer-a", "agy@team-a"); rec.Code != http.StatusOK {
			t.Fatalf("peer-a warm = %d %s", rec.Code, rec.Body.String())
		}

		// Peer signs out: health transitions to HealthNotLoggedIn and invalidates its cached catalog.
		c.RecordHealth(t.Context(), "peer-a", "agy@team-a", HealthResult{
			Ok:          false,
			NotLoggedIn: true,
			Agent:       "agy",
			Kind:        ErrKindNotLoggedIn,
			Err:         "signed out",
			Source:      HealthSourceCheck,
		})

		// target-b must not get peer-a's stale logged-out catalog (nor probe signed-out peer-a).
		rec := getMachineLauncherModels(t, h, "target-b", "agy@team-a")
		if rec.Code == http.StatusOK {
			t.Fatalf("target-b served stale catalog after peer sign-out: %s", rec.Body.String())
		}
	})

	t.Run("peer_account_switch_invalidates_cached_snapshot", func(t *testing.T) {
		c, h := setupEligibilityFallbackTest(t)
		h.answerNode(assistantwire.DeviceLaunchersModels, func(machine string, _ json.RawMessage) (any, error) {
			if machine == "peer-a" {
				return proto.LauncherModels{
					Agent:  "agy",
					Models: []proto.AgentModel{{ID: "gemini-old-acct", Name: "Gemini Old Acct", Default: true}},
				}, nil
			}
			return nil, &rpc.Error{Code: "internal", Message: testEligibilityRefusalMsg}
		})
		if rec := getMachineLauncherModels(t, h, "peer-a", "agy@team-a"); rec.Code != http.StatusOK {
			t.Fatalf("peer-a warm = %d %s", rec.Code, rec.Body.String())
		}
		// Seed account scope on peer-a's health record, then switch account scope and take peer-a offline.
		scope1 := proto.RuntimeQuotaScope("agy", "agy@team-a") + ":acct-1"
		scope2 := proto.RuntimeQuotaScope("agy", "agy@team-a") + ":acct-2"
		c.RecordHealth(t.Context(), "peer-a", "agy@team-a", HealthResult{
			Ok:     true,
			Agent:  "agy",
			Scope:  scope1,
			Source: HealthSourceCheck,
		})
		// Observe initial account scope from peer-a's listing, then switch to acct-2.
		c.forgetPreviousAgyAccountQuota(t.Context(), "peer-a", []proto.LauncherEnvelope{
			{Name: "agy@team-a", Agent: "agy", Source: "agy", QuotaScope: scope1},
		}, time.Now().UTC().Add(-time.Minute))
		c.forgetPreviousAgyAccountQuota(t.Context(), "peer-a", []proto.LauncherEnvelope{
			{Name: "agy@team-a", Agent: "agy", Source: "agy", QuotaScope: scope2},
		}, time.Now().UTC())
		h.mu.Lock()
		h.devices[0].Online = false
		h.devices[0].Reachable = false
		h.mu.Unlock()

		// Hub-wide cache sourced from peer-a's old account must be invalidated.
		rec := getMachineLauncherModels(t, h, "target-b", "agy@team-a")
		if rec.Code == http.StatusOK {
			t.Fatalf("target-b served stale catalog after peer account switch: %s", rec.Body.String())
		}
	})
}

func TestEligibilityFallbackSupportsProjectSwitchSpecOnColdTarget(t *testing.T) {
	c, h := setupEligibilityFallbackTest(t)
	h.answerNode(assistantwire.DeviceLaunchersModels, func(machine string, _ json.RawMessage) (any, error) {
		if machine == "peer-a" {
			return proto.LauncherModels{
				Agent: "agy",
				Models: []proto.AgentModel{
					{
						ID:      "gemini-neon-high",
						Name:    "Gemini Neon (High)",
						Default: true,
					},
					{
						ID:   "gemini-neon-low",
						Name: "Gemini Neon (Low)",
					},
				},
			}, nil
		}
		return nil, &rpc.Error{Code: "internal", Message: testEligibilityRefusalMsg}
	})

	// Warm peer-a, then run ProjectSwitchSpec (called by POST /api/v1/assistant/conversations/{id}/switch)
	// against cold target-b hitting eligibility refusal.
	if _, err := c.AskLauncherModels(WithLauncherPurpose(t.Context(), "assistant"), "peer-a", "agy@team-a", false); err != nil {
		t.Fatalf("peer-a AskLauncherModels: %v", err)
	}
	launcher, spec, err := c.ProjectSwitchSpec(t.Context(), "target-b", "agy@team-a", proto.ExecutionSpec{
		Model:  "gemini-neon-high",
		Effort: "low",
	})
	if err != nil {
		t.Fatalf("ProjectSwitchSpec on cold target-b: %v", err)
	}
	if launcher != "agy@team-a" || spec.Model != "gemini-neon-low" || spec.Effort != "" {
		t.Fatalf("ProjectSwitchSpec = (%q, %+v), want agy@team-a / gemini-neon-low", launcher, spec)
	}
}

func TestEligibilityFallbackConcurrentAccess(t *testing.T) {
	c, h := setupEligibilityFallbackTest(t)
	h.answerNode(assistantwire.DeviceLaunchersModels, func(machine string, _ json.RawMessage) (any, error) {
		if machine == "peer-a" {
			return proto.LauncherModels{
				Agent:  "agy",
				Models: []proto.AgentModel{{ID: "gemini-concurrent", Name: "Gemini Concurrent", Default: true, Efforts: []string{"low", "high"}}},
			}, nil
		}
		return nil, &rpc.Error{Code: "internal", Message: testEligibilityRefusalMsg}
	})

	const workers = 12
	const iters = 25
	var wg sync.WaitGroup
	ctx := WithLauncherPurpose(t.Context(), "assistant")
	for i := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := range iters {
				switch (id + j) % 4 {
				case 0:
					_, _ = c.AskLauncherModels(ctx, "peer-a", "agy@team-a", false)
				case 1:
					rec := getMachineLauncherModels(t, h, "target-b", "agy@team-a")
					if rec.Code == http.StatusOK {
						var res proto.LauncherModels
						if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || len(res.Models) == 0 {
							t.Errorf("invalid fallback JSON: %v %s", err, rec.Body.String())
						}
					}
				case 2:
					c.invalidateGatewayModelRows("agy@team-a")
				case 3:
					c.invalidateVerifiedLauncherModels("peer-a", "agy@team-a")
				}
			}
		}(i)
	}
	wg.Wait()
}
