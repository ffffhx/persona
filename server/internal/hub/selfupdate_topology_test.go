package hub

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/proto"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

func TestControlledTopologyFailsClosedOnlyForMatchingTransitions(t *testing.T) {
	tests := []struct {
		reason string
		code   proto.HubUpgradeCode
	}{
		{"upgrade_split_database", proto.HubUpgradeCodeTopologyUnsupported},
		{"upgrade_restart_edge", proto.HubUpgradeCodeTopologyUnsupported},
		{"upgrade_split_node", proto.HubUpgradeCodeTopologyUnsupported},
		{"upgrade_install_pg_dump", proto.HubUpgradeCodeBackupUnavailable},
		{"upgrade_restore_permission", proto.HubUpgradeCodeBackupUnavailable},
		{"upgrade_backup_space", proto.HubUpgradeCodeBackupUnavailable},
	}
	if got := checkControlledTopology(false, topologyProbes{}); got != "" {
		t.Fatalf("ordinary update attempted a topology probe: %q", got)
	}
	for i, tc := range tests {
		t.Run(tc.reason, func(t *testing.T) {
			calls := 0
			probe := func() bool { calls++; return calls != i+1 }
			p := topologyProbes{split: probe, edge: probe, exclusive: probe, dump: probe, restore: probe, space: probe}
			reason := checkControlledTopology(true, p)
			if reason != tc.reason || calls != i+1 {
				t.Fatalf("reason %q, probe calls %d", reason, calls)
			}
			finding := topologyFinding(reason)
			if finding.Code != tc.code || finding.Severity != proto.HubUpgradeSeverityBlocking || !finding.NextStep.Valid() {
				t.Fatalf("finding %+v", finding)
			}
		})
	}
}

func TestControlledTopologyRecognizesLegacyAndMissingDumpInInstallation(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("controlled topology fixture needs a Unix Hub")
	}
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip("disposable PostgreSQL is required")
	}
	hubURL, dropHub, err := dbtest.Own(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(dropHub)
	managerURL, dropManager, err := dbtest.Own(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(dropManager)
	d, err := db.Open(t.Context(), hubURL, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	h := newTestHub(t)
	h.cfg.DatabaseURL = hubURL
	h.upd.services = serviceFinder{}
	h.upd.target = func() (string, error) { return filepath.Join(h.cfg.dir, "personad"), nil }
	policy, err := installupgrade.ParseHubPolicy([]byte(`{"format":1,"hub_from_generation":1}`))
	if err != nil {
		t.Fatal(err)
	}
	active, err := db.Attach(t.Context(), hubURL, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	defer active.Close()
	inspect := func() (installupgrade.CutoverPlan, string) {
		databases, err := inspectHubDatabases(t.Context(), h.cfg, active, policy)
		if err != nil {
			t.Fatal(err)
		}
		return databases.plan, h.upd.breakingTopology(t.Context(), databases.plan, databases.split)
	}
	if plan, why := inspect(); plan.Empty() || why != "upgrade_split_database" {
		t.Fatalf("legacy installation: matched=%t reason=%q", !plan.Empty(), why)
	}
	parsed, err := url.Parse(managerURL)
	if err != nil {
		t.Fatal(err)
	}
	manager := managerconf.OwnDatabase{URL: managerURL, Name: parsed.Path[1:], Moved: time.Now()}
	if err := managerconf.WriteOwnDatabase(h.cfg.dir, manager); err != nil {
		t.Fatal(err)
	}
	d, err = db.Open(t.Context(), managerURL, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.MarkMovedIn(t.Context(), "fresh install"); err != nil {
		d.Close()
		t.Fatal(err)
	}
	d.Close()
	t.Setenv("PATH", t.TempDir())
	if plan, why := inspect(); plan.Empty() || why != "upgrade_install_pg_dump" {
		t.Fatalf("missing dump tool: matched=%t reason=%q", !plan.Empty(), why)
	}
}

func TestControlledTopologyRefusesServiceSharingHubProgram(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("Edge-supported hosts")
	}
	root := t.TempDir()
	target := filepath.Join(root, "shared program", "personad")
	find := serviceFinder{home: root, scopes: []unitScope{{dirs: []string{root}}}}
	unit := filepath.Join(root, "node.service")
	for _, test := range []struct {
		program, command string
		exclusive        bool
	}{
		{target, "node --attach", false},
		{target, "hub run", true},
		{filepath.Join(root, "persona-node"), "node --attach", true},
	} {
		if err := os.WriteFile(unit, fmt.Appendf(nil, "[Service]\nExecStart=%q %s\n", test.program, test.command), 0600); err != nil {
			t.Fatal(err)
		}
		if got := exclusiveHubProgram(t.Context(), find, target); got != test.exclusive {
			t.Fatalf("%s %s, exclusive = %t", test.program, test.command, got)
		}
	}
}
