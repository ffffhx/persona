package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/managerconf"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

type upgradeVerdict struct{ code string }

const upgradeCheckLimit = 15 * time.Second

var (
	directStart       = upgradeVerdict{"direct_start"}
	controlledUpdate  = upgradeVerdict{"requires_controlled_update"}
	incompatibleStart = upgradeVerdict{"incompatible"}
	blockedRecovery   = upgradeVerdict{"recovery_blocked"}
	unknownStart      = upgradeVerdict{"unknown"}
)

// UpgradeCheck reports whether this executable can start against the installation's current databases.
// It reads the journal, configuration and ledgers without using any startup or installer entry point.
func UpgradeCheck(ctx context.Context, out io.Writer) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, upgradeCheckLimit)
	defer cancel()
	verdict, reason := inspectUpgrade(ctx, identity.HomeDir(), installupgrade.PublishedHubPolicy, db.CurrentCompatibility)
	line := verdict.code
	if reason != nil {
		line += ": " + i18n.Localize(reason, i18n.Terminal())
	}
	_, err := fmt.Fprintln(out, line)
	return verdict == directStart, err
}

func inspectUpgrade(ctx context.Context, home string, declaration func() (json.RawMessage, error),
	compatibility func(db.MigrationTrack) db.CompatibilityPolicy) (upgradeVerdict, error) {
	state := installupgrade.InstallStateAt(home)
	if status, err := state.Inspect(); err != nil || status.Phase() != installupgrade.NoAttempt() {
		return blockedRecovery, i18n.Err("upgrade-recovery.check_journal", i18n.Args{"path": state.DiagnosticPath()})
	}
	var cfg Config
	raw, err := managerconf.ReadFile(filepath.Join(home, "hub.json"))
	if err != nil || raw != nil && json.Unmarshal(raw, &cfg) != nil {
		return unknownStart, i18n.Err("upgrade-recovery.check_config")
	}
	cfg.dir = home
	cfg.applyEnv()
	if cfg.DatabaseURL == "" {
		if cfg.Token != "" {
			return unknownStart, i18n.Err("upgrade-recovery.check_database_address")
		}
		// A first install has no database to inspect. Provisioning remains the caller's responsibility.
		return directStart, nil
	}
	rules, err := declaration()
	if err != nil {
		return unknownStart, i18n.Err("upgrade-recovery.check_declaration")
	}
	policy, err := installupgrade.ParseHubPolicy(rules)
	if err != nil {
		return unknownStart, i18n.Err("upgrade-recovery.check_declaration")
	}
	hub, err := db.Attach(ctx, cfg.DatabaseURL, db.HubSet)
	if err != nil {
		return unknownStart, i18n.Err("upgrade-recovery.check_hub_database")
	}
	defer hub.Close()
	databases, err := inspectHubDatabases(ctx, &cfg, hub, policy)
	if err != nil {
		switch {
		case errors.Is(err, db.ErrMigrationPrerequisite):
			return incompatibleStart, i18n.Err("upgrade-recovery.check_predecessor")
		case errors.Is(err, errReadManagerDatabase):
			return unknownStart, i18n.Err("upgrade-recovery.check_manager_database")
		default:
			return unknownStart, i18n.Err("upgrade-recovery.check_hub_database")
		}
	}
	hubGen, managerGen := databases.startupGenerations()
	for _, active := range []struct {
		track      db.MigrationTrack
		ledger     db.MigrationLedger
		generation int64
		unreadable string
	}{
		{db.HubMigrationTrack(), databases.hub, hubGen, "upgrade-recovery.check_hub_database"},
		{db.ManagerMigrationTrack(), databases.manager, managerGen, "upgrade-recovery.check_manager_database"},
	} {
		if active.generation == 0 {
			continue
		}
		p := compatibility(active.track)
		writable := p.SupportsWritesAt(active.generation)
		if active.generation == active.ledger.Generation(active.track) {
			result, err := active.ledger.Classify(p)
			if err != nil {
				return unknownStart, i18n.Err("upgrade-recovery.check_declaration")
			}
			writable = result.Writable
			if !writable && active.track == db.ManagerMigrationTrack() && databases.managerShared && result.Status.String() == "untracked" {
				// The built-in Manager can initialize its own database if no shared Manager data exists.
				hasData, err := hub.HasManagerData(ctx)
				if err != nil {
					return unknownStart, i18n.Err(active.unreadable)
				}
				writable = !hasData
			}
		}
		if !writable {
			return incompatibleStart, i18n.Err("upgrade-recovery.check_write_window", i18n.Args{
				"track": active.track.String(), "generation": active.generation,
			})
		}
	}
	if !databases.plan.Empty() {
		return controlledUpdate, i18n.Err("upgrade-recovery.check_controlled")
	}
	return directStart, nil
}
