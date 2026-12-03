package hub

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
)

func TestUpgradeCheckUsesExpectedStartupGenerations(t *testing.T) {
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	t.Setenv("PERSONA_DATABASE_URL", "")
	hubURL, _ := drillDatabase(t, base, db.HubSet)
	managerURL, _ := drillDatabase(t, base, db.ManagerSet)
	home := t.TempDir()
	if err := managerconf.WriteOwnDatabase(home, managerconf.OwnDatabase{Name: db.DatabaseName(managerURL), Moved: time.Now()}); err != nil {
		t.Fatal(err)
	}
	config, err := json.Marshal(map[string]string{"token": "fixture", "database_url": hubURL})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, "hub.json")
	if err := os.WriteFile(path, config, 0o644); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	check := func(declaration string, hub, manager int64, want upgradeVerdict) {
		t.Helper()
		rules := func() (json.RawMessage, error) { return json.RawMessage(declaration), nil }
		compatibility := func(track db.MigrationTrack) db.CompatibilityPolicy {
			generation := hub
			if track == db.ManagerMigrationTrack() {
				generation = manager
			}
			window := db.GenerationRange{Min: generation, Max: generation}
			return db.CompatibilityPolicy{Track: track, Read: window, Write: window}
		}
		got, err := inspectUpgrade(t.Context(), home, rules, compatibility)
		if got != want || (err == nil) != (want == directStart) {
			t.Fatalf("%s with Hub=%d Manager=%d: %s, %v, want %s", declaration, hub, manager, got.code, err, want.code)
		}
	}
	const managerCutover = `{"format":1,"manager_from_generation":1}`
	check(`{}`, 1, 1, directStart)
	check(`{"format":1}`, 1, 2, incompatibleStart) // an unselected generation-one Manager must pass
	check(managerCutover, 1, 2, controlledUpdate)
	check(managerCutover, 1, 1, incompatibleStart) // supports the live Manager generation but misses the target
	check(managerCutover, 2, 2, incompatibleStart) // selected Manager fits, unselected Hub does not
	check(`{"format":1,"hub_from_generation":1,"manager_from_generation":1}`, 2, 2, controlledUpdate)

	manager, err := db.Attach(t.Context(), managerURL, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	ledger, err := db.ReadMigrationLedger(t.Context(), manager)
	if err != nil || ledger.Generation(db.ManagerMigrationTrack()) != 1 {
		t.Fatalf("read-only check changed the Manager ledger: %v", err)
	}
	if err := manager.Transaction(t.Context(), func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `INSERT INTO schema_migrations (version, name, part) VALUES (-2, 'upgrade:fixture', 'upgrade:manager')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	check(managerCutover, 1, 2, directStart)
	check(managerCutover, 1, 1, incompatibleStart)
	if got, err := os.Stat(path); err != nil || got.Mode().Perm() != before.Mode().Perm() {
		t.Fatalf("inspection changed the config permissions: %v, %v", got, err)
	}
	if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, config) {
		t.Fatalf("inspection changed the config: %v", err)
	}
	if err := managerconf.WriteOwnDatabase(home, managerconf.OwnDatabase{URL: "postgres://localhost:1/fixture?sslmode=disable", Container: "fixture", Moved: time.Now()}); err != nil {
		t.Fatal(err)
	}
	check(managerCutover, 1, 2, unknownStart)
}

func TestUpgradeCheckLeavesFreshDatabaseEmpty(t *testing.T) {
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	url, drop, err := dbtest.Own(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)
	if url == base {
		t.Skip("requires a fresh database")
	}
	// The candidate can create a fresh generation-two layout even though an existing generation-one
	// installation would require a controlled cutover. The check itself must leave the empty database alone.
	t.Setenv("PERSONA_DATABASE_URL", url)
	declaration := func() (json.RawMessage, error) { return json.RawMessage(`{"format":1,"hub_from_generation":1}`), nil }
	compatibility := func(track db.MigrationTrack) db.CompatibilityPolicy {
		window := db.GenerationRange{Min: 2, Max: 2}
		return db.CompatibilityPolicy{Track: track, Read: window, Write: window}
	}
	verdict, err := inspectUpgrade(t.Context(), t.TempDir(), declaration, compatibility)
	if err != nil || verdict != directStart {
		t.Fatalf("first use of an empty database: %s, %v", verdict.code, err)
	}
	hub, err := db.Attach(t.Context(), url, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	if ledger, err := db.ReadMigrationLedger(t.Context(), hub); err != nil || !ledger.Fresh() {
		t.Fatalf("upgrade check initialized the database: %v", err)
	}
}

func TestOptInBaselineReleaseMustAttestDatabaseWindows(t *testing.T) {
	h := newTestHub(t)
	releaseAdmissionDatabases(t, h, db.MigrationTrack{})
	path := filepath.Join(t.TempDir(), "candidate")
	// The response is valid except for the missing write-window attestation.
	const script = `#!/bin/sh
read -r request || :
case "$request" in *'"database_generations":{"hub":1,"manager":1}'*) ;; *) exit 2 ;; esac
printf '%s\n' '{"format":1,"checks":[]}'
`
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	candidate := &update.Published{Manifest: &update.Manifest{Build: 202611021700, HubPreflight: json.RawMessage(`{"format":1}`)}}
	findings, reason, plan := h.upd.preflightCandidate(t.Context(), candidate, path)
	if !plan.Empty() || reason != "upgrade_check_unavailable" || len(findings) != 1 || findings[0].Code != proto.HubUpgradeCodeCheckRequired {
		t.Fatalf("baseline release bypassed candidate verification: %v, %q, %v", findings, reason, plan)
	}
	verified := strings.Replace(script, `"checks":[]`, `"checks":[],"checked_database_writes":true`, 1)
	if err := os.WriteFile(path, []byte(verified), 0o700); err != nil {
		t.Fatal(err)
	}
	if findings, reason, _ := h.upd.preflightCandidate(t.Context(), candidate, path); len(findings) != 0 || reason != "" {
		t.Fatalf("candidate proof at generation one: %v, %q", findings, reason)
	}
}
