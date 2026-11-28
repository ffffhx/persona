package assistant

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgyHubSaveDispatchAndManualCheck(t *testing.T) {
	for _, name := range []string{"agy", "agy-pro", "agy-ultra"} {
		t.Run(name, func(t *testing.T) {
			s, f, _ := modelService(t)
			f.launcherList = []proto.Launcher{{Name: name, Agent: "agy", Source: "agy", Assistant: true}}
			putLaunchers(t, s, storedLauncher{ManagedLauncher: proto.ManagedLauncher{Name: name, Kind: "api", API: "responses"}, Share: shareSelected, ScopeMachines: []string{"other"}})
			if s.launcherEverywhere(t.Context(), name) {
				t.Fatal("canonical launcher inherited managed scope")
			}
			if !slices.Contains(pickerNames(t, s, "assistant"), name) {
				t.Fatal("missing from picker")
			}
			w := modelRequest(s, "PUT", "assistant", fmt.Sprintf(`{"revision":0,"provider":"launcher.%s"}`, name))
			if w.Code != 200 {
				t.Fatalf("save: %d %s", w.Code, w.Body)
			}
			b, err := s.resolveModel(t.Context(), "assistant")
			if err != nil || b.Provider != launcherProvider(name) {
				t.Fatalf("read back saved binding: %+v %v", b, err)
			}
			if err := s.call(t.Context(), "server", DeviceAssistantSend, map[string]any{"launcher": strings.TrimPrefix(b.Provider, "launcher."), "text": "fixture"}, nil); err != nil {
				t.Fatal(err)
			}
			w = request(s, "POST", "/api/v1/launchers/"+name+"/check?machine=server&purpose=assistant", "")
			var result struct {
				Machine string
				Check   proto.LauncherCheck
			}
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Machine != "server" || len(f.checkParams) != 1 {
				t.Fatalf("manual check bypassed node: %s", w.Body)
			}
		})
	}
}

func TestAgyHealthFollowsProfileAcrossRebind(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := t.Context()
	method, route := "POST", "/api/v1/launchers"
	bind := func(profile string) {
		t.Helper()
		body := fmt.Sprintf(`{"name":"team","agent":"agy","base_url":"https://fixture.invalid","model":"fixture","env":"export HOME='~/.config/herdr-app/data/antigravity-profiles/%s/home'"}`, profile)
		if w := request(s, method, route, body); w.Code != 200 {
			t.Fatalf("bind %s: %d %s", profile, w.Code, w.Body)
		}
		method, route = "PUT", "/api/v1/launchers/team"
	}
	bind("pro")
	reset := time.Now().Add(time.Hour)
	s.recordHealth(ctx, "limited", "team", healthResult{err: "usage limit reached", source: healthSourceCheck, resetsAt: &reset})
	s.recordHealth(ctx, "failing", "team", healthResult{err: "Pro failure", source: healthSourceCheck})
	ok := s.recordHealth(ctx, "healthy", "team", healthResult{ok: true, source: healthSourceCheck})
	late, _ := s.launcherHealth(ctx, "new", "team")
	bind("ultra")
	f.checks = map[string]proto.LauncherCheck{"server/team": {OK: true, Profile: "pro"}}
	if _, got := s.probeLauncherHealth(ctx, "server", "team"); got || len(f.checkParams) != 1 {
		t.Fatal("accepted old node catalog's Pro response for Ultra")
	}
	s.recordHealth(ctx, "new", "team", healthResult{ok: true, source: healthSourceCheck, observed: &late})
	for _, machine := range []string{"healthy", "limited", "new"} {
		if r, found := s.launcherHealth(ctx, machine, "team"); found || r.Profile != "ultra" {
			t.Fatalf("wrong account: %+v", r)
		}
		list := s.withHealth(ctx, machine, []ConfiguredLauncher{{Launcher: proto.Launcher{Name: "team"}}}, "")
		if len(list) != 1 || list[0].Health != nil {
			t.Fatalf("stale picker evidence: %+v", list)
		}
	}
	if got := s.healthRecords(ctx, "", ""); len(got) != 0 {
		t.Fatalf("stale records: %+v", got)
	}
	s.recordHealth(ctx, "healthy", "team", healthResult{err: "ultra failed", source: healthSourceCheck})
	s.health.loaded = false // reload the serialized records as after a restart
	bind("pro")
	if r, _ := s.launcherHealth(ctx, "healthy", "team"); r.State != healthOK || r.Profile != ok.Profile {
		t.Fatalf("lost Pro result: %+v", r)
	}
	if r, ok := s.launcherHealth(ctx, "failing", "team"); !ok || r.Error != "Pro failure" {
		t.Fatalf("lost independent failure: %+v", r)
	}
	if _, bad := s.launcherUnusable(ctx, "limited", "team"); !bad {
		t.Fatal("lost Pro quota")
	}
}

func TestAgyLateStartFailureRetainsOriginalProfile(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := t.Context()
	bind := func(method, route, profile string) {
		body := fmt.Sprintf(`{"name":"team","agent":"agy","base_url":"https://fixture.invalid","model":"fixture","env":"HOME=~/.config/herdr-app/data/antigravity-profiles/%s/home"}`, profile)
		if w := request(s, method, route, body); w.Code != 200 {
			t.Fatal(w.Body.String())
		}
	}
	bind("POST", "/api/v1/launchers", "ultra")
	bind("PUT", "/api/v1/launchers/team", "pro")
	s.StartEnded(ctx, StartEnded{MachineID: "server", Launcher: "team", Code: proto.CodeLauncherMissing, Error: "fixture", Data: json.RawMessage(`{"where":"terminal","agy_profile":"ultra"}`)})
	if r, ok := s.launcherHealth(ctx, "server", "team"); ok {
		t.Fatalf("late Ultra failure charged to %s", r.Profile)
	}
	s.StartEnded(ctx, StartEnded{MachineID: "other", Launcher: "team", Error: "Ultra quota exhausted", Data: json.RawMessage(`{"agy_profile":"ultra"}`)})
	s.health.mu.Lock()
	rc := s.health.recheck[profileHealthKey("other", "team", "ultra")]
	s.health.mu.Unlock()
	if rc != nil {
		select {
		case <-rc.done:
		case <-time.After(3 * time.Second):
			t.Fatal("follow-up check did not finish")
		}
	}
	if r, found := s.launcherHealth(ctx, "other", "team"); found || len(f.checkParams) != 0 {
		t.Fatalf("stale failure probed new account: %+v, checks=%d", r, len(f.checkParams))
	}
	bind("PUT", "/api/v1/launchers/team", "ultra")
	if r, ok := s.launcherHealth(ctx, "server", "team"); !ok || r.Profile != "ultra" || r.Error != "fixture" {
		t.Fatalf("missing original failure: %+v", r)
	}
	if r, ok := s.launcherHealth(ctx, "other", "team"); !ok || r.Profile != "ultra" || r.Error != "Ultra quota exhausted" {
		t.Fatalf("lost Ultra failure: %+v", r)
	}

}
