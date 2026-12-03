package upgrade_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/upgrade"
)

func hubPolicy(t *testing.T, declaration string) upgrade.HubPolicy {
	t.Helper()
	policy, err := upgrade.ParseHubPolicy([]byte(declaration))
	if err != nil {
		t.Fatal(err)
	}
	return policy
}

func TestReferenceHubChecksAreOptIn(t *testing.T) {
	policy := hubPolicy(t, "{}")
	snapshot := policy.NewSnapshot(202612011300, 1)
	snapshot.AddClient(1, 1, 500, true, true)
	if policy.ReadsClients() || policy.ReadsExtensions() || policy.ReadsHubConfig() {
		t.Fatal("empty declaration requested an inventory")
	}
	if checks := policy.Evaluate(snapshot); len(checks) != 0 {
		t.Fatalf("ordinary candidate: %v", checks)
	}
	if n := testing.AllocsPerRun(100, func() { _ = policy.Evaluate(snapshot) }); n != 0 {
		t.Fatalf("empty declaration used %g allocations", n)
	}
}

func TestReferenceInstalledExtensionConflicts(t *testing.T) {
	policy := hubPolicy(t, `{"format":1,"extensions":true,"extension_capabilities":{"feature-consumer":["future_capability"]}}`)
	snapshot := policy.NewSnapshot(202612011300, 1)
	engine := json.RawMessage(`{"engines":{"persona":"<202612010000"}}`)
	for _, ext := range []struct {
		id      string
		enabled bool
		engine  json.RawMessage
	}{
		{"active", true, engine},
		{"retained", false, engine},
		{"feature-consumer", true, nil},
		{"compatible", true, json.RawMessage(`{"engines":{"persona":">=202611010000"}}`)},
	} {
		if err := policy.ReadExtension(&snapshot, ext.id, ext.enabled, ext.engine, nil); err != nil {
			t.Fatal(err)
		}
	}
	assertHubChecks(t, policy, snapshot,
		expectedCheck{proto.HubUpgradeCodeExtensionIncompatible, proto.HubUpgradeSeverityBlocking, proto.HubUpgradeAffectedExtensions},
		expectedCheck{proto.HubUpgradeCodeExtensionIncompatible, proto.HubUpgradeSeverityWarning, proto.HubUpgradeAffectedExtensions},
		expectedCheck{proto.HubUpgradeCodeExtensionIncompatible, proto.HubUpgradeSeverityBlocking, proto.HubUpgradeAffectedExtensions})
}

func TestReferenceClientFloorsInBothDirections(t *testing.T) {
	policy := hubPolicy(t, `{"format":1,"client":{"min_app_build":10,"min_client_protocol":2}}`)
	snapshot := policy.NewSnapshot(202612011300, 1)
	snapshot.AddClient(10, 2, 2, true, true)   // the app needs a newer Hub
	snapshot.AddClient(9, 2, 1, true, false)   // the Hub needs a newer app build
	snapshot.AddClient(50, 1, 1, false, false) // an offline app speaks an older protocol
	snapshot.AddClient(10, 2, 1, true, false)  // matching floors pass
	assertHubChecks(t, policy, snapshot,
		expectedCheck{proto.HubUpgradeCodeClientIncompatible, proto.HubUpgradeSeverityBlocking, proto.HubUpgradeAffectedInitiatingClient},
		expectedCheck{proto.HubUpgradeCodeClientIncompatible, proto.HubUpgradeSeverityBlocking, proto.HubUpgradeAffectedActiveClients},
		expectedCheck{proto.HubUpgradeCodeClientIncompatible, proto.HubUpgradeSeverityWarning, proto.HubUpgradeAffectedOfflineClients})
}

func TestReferenceRetiredAPIAndMCPReferences(t *testing.T) {
	policy := hubPolicy(t, `{"format":1,"retired":[
		{"kind":"api","name":"/api/v1/sample","config_path":"integration.endpoint"},
		{"kind":"mcp","name":"sample_tool","config_path":"tools","extension":"sample","warning":true},
		{"kind":"mcp","name":"sample_tool","config_path":"tools","extension":"disabled"}]}`)
	snapshot := policy.NewSnapshot(1, 1)
	policy.ReadHubConfig(&snapshot, json.RawMessage(`{"integration":{"endpoint":"/api/v1/sample"}}`))
	for _, id := range []string{"sample", "disabled"} {
		if err := policy.ReadExtension(&snapshot, id, id == "sample", nil, json.RawMessage(`{"tools":["current_tool","sample_tool"]}`)); err != nil {
			t.Fatal(err)
		}
	}
	assertHubChecks(t, policy, snapshot,
		expectedCheck{proto.HubUpgradeCodeAPIMcpChange, proto.HubUpgradeSeverityBlocking, proto.HubUpgradeAffectedHubAPI},
		expectedCheck{proto.HubUpgradeCodeAPIMcpChange, proto.HubUpgradeSeverityWarning, proto.HubUpgradeAffectedMcpTools})
}

func TestReferenceConfigCompatibility(t *testing.T) {
	policy := hubPolicy(t, `{"format":1,"config":[{"path":"sample.version","min_version":2},
		{"path":"sample.legacy","warning":true},{"path":"sample.missing"},{"path":"compatible","min_version":2}]}`)
	snapshot := policy.NewSnapshot(1, 1)
	policy.ReadHubConfig(&snapshot, json.RawMessage(`{"sample":{"version":1,"legacy":true},"compatible":2}`))
	assertHubChecks(t, policy, snapshot,
		expectedCheck{proto.HubUpgradeCodeConfigurationIncompatible, proto.HubUpgradeSeverityBlocking, proto.HubUpgradeAffectedConfiguration},
		expectedCheck{proto.HubUpgradeCodeConfigurationIncompatible, proto.HubUpgradeSeverityWarning, proto.HubUpgradeAffectedConfiguration})
}

type expectedCheck struct {
	code     proto.HubUpgradeCode
	severity proto.HubUpgradeSeverity
	affected proto.HubUpgradeAffected
}

func assertHubChecks(t *testing.T, policy upgrade.HubPolicy, snapshot upgrade.HubSnapshot, want ...expectedCheck) {
	t.Helper()
	checks := policy.Evaluate(snapshot)
	if len(checks) != len(want) {
		t.Fatalf("findings = %+v", checks)
	}
	for i, check := range checks {
		if check.Code != want[i].code || check.Severity != want[i].severity || len(check.Affected) != 1 ||
			check.Affected[0] != want[i].affected || !check.NextStep.Valid() || !check.Category.Valid() {
			t.Errorf("finding %d = %+v, want %+v", i, check, want[i])
		}
	}
}

func TestCandidatePreflightProtocolIsReadOnlyAndBounded(t *testing.T) {
	payload := `{"format":1,"policy":{"format":1,"client":{"min_app_build":50}},"snapshot":{
		"build":10,"protocol":1,"clients":[{"build":2,"initiating":true}]}}`
	var output bytes.Buffer
	if err := upgrade.ServeHubPreflight(t.Context(), strings.NewReader(payload), &output, 10); err != nil ||
		!strings.Contains(output.String(), "initiating_client") {
		t.Fatalf("serve: %v %s", err, &output)
	}
	for _, invalid := range []string{payload + "{}", strings.Repeat(" ", 65<<10), strings.Replace(payload, "\"build\":10", "\"build\":11", 1)} {
		if err := upgrade.ServeHubPreflight(t.Context(), strings.NewReader(invalid), &output, 10); err == nil {
			t.Fatal("accepted invalid preflight snapshot")
		}
	}
	if runtime.GOOS == "windows" {
		t.Skip("exec fixture uses a Unix shell")
	}
	t.Setenv("PERSONA_PREFLIGHT_PRIVATE", "fixture-only")
	for _, tc := range []struct {
		name, script string
		ok, timeout  bool
	}{
		{"valid", `[ -z "$PERSONA_PREFLIGHT_PRIVATE" ] || exit 1
printf '%s' '{"format":1,"checks":[]}'`, true, false},
		{"bad output", `printf '%s' 'fixture-private-output'`, false, false},
		{"unknown format", `printf '%s' '{"format":19,"checks":[]}'`, false, false},
		{"too much output", `/usr/bin/head -c 100000 /dev/zero`, false, false},
		{"timeout", `exec /bin/sleep 20`, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "candidate")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+tc.script+"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			policy := hubPolicy(t, `{"format":1,"extensions":true}`)
			ctx := t.Context()
			if tc.timeout {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 100*time.Millisecond)
				defer cancel()
			}
			_, err := upgrade.RunHubPreflight(ctx, bin, policy, policy.NewSnapshot(1, 1))
			if (err == nil) != tc.ok || errors.Is(err, context.DeadlineExceeded) != tc.timeout ||
				err != nil && strings.Contains(err.Error(), "fixture-private-output") {
				t.Fatalf("candidate verdict: %v", err)
			}
		})
	}
}

func TestCandidatePreflightChecksActiveDatabaseWrites(t *testing.T) {
	const payload = `{"format":1,"policy":{"format":1},"snapshot":{"build":10,"protocol":1,
		"database_generations":{"hub":1,"manager":2}}}`
	var out bytes.Buffer
	if err := upgrade.ServeHubPreflight(t.Context(), strings.NewReader(payload), &out, 10); err != nil {
		t.Fatal(err)
	}
	var response struct {
		Checked bool                    `json:"checked_database_writes"`
		Checks  []proto.HubUpgradeCheck `json:"checks"`
	}
	if err := json.Unmarshal(out.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if !response.Checked || len(response.Checks) != 1 ||
		response.Checks[0].Code != proto.HubUpgradeCodeDatabaseIncompatible ||
		response.Checks[0].Severity != proto.HubUpgradeSeverityBlocking ||
		len(response.Checks[0].Affected) != 1 || response.Checks[0].Affected[0] != proto.HubUpgradeAffectedManagerDatabase {
		t.Fatalf("wrong generation verdict: %s", &out)
	}
	if runtime.GOOS == "windows" {
		return
	}
	policy := hubPolicy(t, `{"format":1}`)
	snapshot := policy.NewSnapshot(10, 1)
	snapshot.RequireDatabaseWrites(1, 2)
	for _, tc := range []struct {
		name, reply string
		accepted    bool
	}{
		{"old protocol reply", `{"format":1,"checks":[]}`, false},
		{"write compatibility verified", `{"format":1,"checks":[],"checked_database_writes":true}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "candidate")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\nprintf '%s' '"+tc.reply+"'\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			if _, err := upgrade.RunHubPreflight(t.Context(), bin, policy, snapshot); (err == nil) != tc.accepted {
				t.Fatalf("candidate accepted=%t, error=%v", err == nil, err)
			}
		})
	}
}
