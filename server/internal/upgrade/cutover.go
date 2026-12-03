package upgrade

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/operations/backup"
)

// CutoverPlan binds each predecessor generation to the identity of its active database.
// It contains no connection information and can be persisted across the process handoff.
type CutoverPlan struct{ changes []databaseChange }

type databaseChange struct {
	Part     string `json:"part"`
	Identity string `json:"identity"`
	From     int64  `json:"from_generation"`
}

func (p CutoverPlan) Empty() bool { return len(p.changes) == 0 }

// IncludesDatabase checks the identity observed by a stopped writer against the selected database.
func (p CutoverPlan) IncludesDatabase(track db.MigrationTrack, identity string) bool {
	return slices.ContainsFunc(p.changes, func(c databaseChange) bool {
		return c.Part == track.String() && c.Identity == identity
	})
}

func (p CutoverPlan) Parts() []string {
	parts := make([]string, len(p.changes))
	for i, c := range p.changes {
		parts[i] = c.Part
	}
	return parts
}

// Select adds a declared transition only when the live ledger is at its predecessor generation.
func (p *CutoverPlan) Select(ctx context.Context, active *db.DB, ledger db.MigrationLedger, track db.MigrationTrack, from int64) error {
	if from == 0 || ledger.Fresh() {
		return nil
	}
	switch generation := ledger.Generation(track); {
	case generation < from:
		return fmt.Errorf("%w: %s database is at generation %d, before required predecessor %d", db.ErrMigrationPrerequisite, track, generation, from)
	case generation > from:
		return nil
	}
	identity, err := active.Identity(ctx)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(p.changes, func(c databaseChange) bool { return c.Identity == identity || c.Part == track.String() }) {
		return errors.New("controlled migrations require one active database per track")
	}
	p.changes = append(p.changes, databaseChange{track.String(), identity, from})
	return nil
}

// StartupGeneration is the generation this candidate would open after applying the selected transitions.
func (p CutoverPlan) StartupGeneration(track db.MigrationTrack, live int64) int64 {
	for _, change := range p.changes {
		if change.Part == track.String() {
			return change.From + 1
		}
	}
	return live
}

// VerifySplitManager proves that the configured Manager is the separate database with the live Manager data.
// A fresh split has no copy in the Hub. A move from a shared database must identify both peers.
func VerifySplitManager(ctx context.Context, hub, manager *db.DB) error {
	hubID, err := hub.Identity(ctx)
	if err != nil {
		return err
	}
	managerID, err := manager.Identity(ctx)
	if err != nil {
		return err
	}
	_, out, err := hub.ManagerMovePeers(ctx)
	if err != nil {
		return err
	}
	in, _, err := manager.ManagerMovePeers(ctx)
	if err != nil {
		return err
	}
	if hubID != managerID {
		if in == hubID && out == managerID {
			return nil
		}
		if in == "fresh install" && out == "" {
			shared, err := hub.HasManagerData(ctx)
			if err != nil || !shared {
				return err
			}
		}
	}
	return errors.New("active Hub and Manager databases do not have matching move records")
}

// BackupRoot is owned by the installation journal. Operators retain it separately from Web Development backups.
func (s InstallState) BackupRoot() string { return s.path("backups") }

func (s InstallState) BackupPath(candidate CandidateID, now time.Time) string {
	return filepath.Join(s.BackupRoot(), "snapshot-"+now.UTC().Format("20060102T150405.000000000Z")+"-"+candidate.String())
}

// CutoverTargets resolves local connection information for the bound plan only.
type CutoverTargets func(part string) (backup.Target, error)

type cutoverMigration struct {
	database *db.DB
	unit     MigrationUnit
}

// CutoverStartupReserve leaves time for the candidate to serve after the cutover or report a pre-commit failure.
const CutoverStartupReserve = 30 * time.Second

const minimumCommitBudget = 30 * time.Second

// ExecuteCutover backs up the stopped databases and crosses the durable commit boundary once. All validation and
// backup failures before MarkMayCommit leave rollback available. A transaction error after that marker preserves
// the fence and recovery material, including when more than one database participates in the cutover.
func (s InstallState) ExecuteCutover(ctx context.Context, id AttemptID, registry Registry,
	compatibility func(db.MigrationTrack) db.CompatibilityPolicy, targets CutoverTargets,
	archive backup.ControlledBackup, progress func(int), mayCommit func(), logf func(string, ...any)) error {
	// Use a separate lock from the journal: a rolling-back supervisor must be able to claim the attempt while
	// a backup is in flight, and a second candidate must never publish or commit the same attempt concurrently.
	if err := backup.PrepareControlledBackupRoot(s.BackupRoot()); err != nil {
		return err
	}
	unlock, err := managerconf.LockDir(s.BackupRoot())
	if err != nil {
		return err
	}
	defer unlock()
	status, err := s.Inspect()
	if err != nil {
		return err
	}
	if status.AttemptID() != id || status.Phase() != Quiesced() || status.Intent().Cutover().Empty() {
		return ErrInstallTransition
	}
	plan := status.Intent().Cutover()
	var destinations []backup.Target
	var databases []backup.ControlledDatabase
	for _, change := range plan.changes {
		target, err := targets(change.Part)
		if err != nil {
			return err
		}
		migration, err := change.open(ctx, target, registry)
		if err != nil {
			return err
		}
		migration.database.Close()
		destinations = append(destinations, target)
		databases = append(databases, backup.NewControlledDatabase(target, change.Identity, change.From, change.From+1))
	}
	destination, _, previous := status.Intent().RecoveryMaterial()
	if filepath.Dir(destination) != s.BackupRoot() {
		return ErrInstallState
	}
	if err := archive.Save(ctx, destination, previous, databases, progress); err != nil {
		return err
	}
	if err := backup.RotateControlledBackups(s.BackupRoot()); err != nil && logf != nil {
		logf("rotate controlled upgrade backups: %v", err)
	}
	var migrations []cutoverMigration
	for i, change := range plan.changes {
		migration, err := change.open(ctx, destinations[i], registry)
		if err != nil {
			return err
		}
		defer migration.database.Close()
		track := migration.unit.migration.Track
		generation := plan.StartupGeneration(track, change.From)
		if !compatibility(track).SupportsWritesAt(generation) {
			return fmt.Errorf("%w: candidate cannot read and write the %s database at generation %d", db.ErrUnsupportedGeneration, track, generation)
		}
		migrations = append(migrations, migration)
	}
	// A completed backup can leave almost no time for SQL. Keep rollback available in that case.
	if err := ctx.Err(); err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < minimumCommitBudget {
		return fmt.Errorf("controlled migration needs at least %s to commit: %w", minimumCommitBudget, context.DeadlineExceeded)
	}
	if err := s.markCutoverMayCommit(id); err != nil {
		return err
	}
	if mayCommit != nil {
		mayCommit()
	}
	for _, m := range migrations {
		if _, err := m.unit.Apply(ctx, m.database, AuthorizeMigration(m.database, m.unit, true)); err != nil {
			return errors.Join(err, s.RecordCommitUnknown(id))
		}
	}
	return s.RecordCommitted(id)
}

func (c databaseChange) open(ctx context.Context, target backup.Target, registry Registry) (cutoverMigration, error) {
	var track db.MigrationTrack
	var sets db.Sets
	switch c.Part {
	case db.HubMigrationTrack().String():
		track, sets = db.HubMigrationTrack(), db.HubSet
	case db.ManagerMigrationTrack().String():
		track, sets = db.ManagerMigrationTrack(), db.ManagerSet
	default:
		return cutoverMigration{}, ErrInstallState
	}
	d, err := db.Attach(ctx, target.URL, sets)
	if err != nil {
		return cutoverMigration{}, err
	}
	unit, err := c.match(ctx, d, track, registry)
	if err != nil {
		d.Close()
		return cutoverMigration{}, err
	}
	return cutoverMigration{d, unit}, nil
}

func (c databaseChange) match(ctx context.Context, d *db.DB, track db.MigrationTrack, registry Registry) (MigrationUnit, error) {
	identity, err := d.Identity(ctx)
	if err != nil {
		return MigrationUnit{}, err
	}
	if identity != c.Identity {
		return MigrationUnit{}, errors.New("configured database no longer matches the database admitted for cutover")
	}
	ledger, err := db.ReadMigrationLedger(ctx, d)
	if err != nil {
		return MigrationUnit{}, err
	}
	unit, found := registry.MatchMigration(track, ledger)
	if !found || !unit.RequiresStoppedBackup() || unit.migration.FromGeneration != c.From {
		return MigrationUnit{}, fmt.Errorf("candidate has no applicable controlled migration for %s generation %d", track, c.From)
	}
	return unit, nil
}
