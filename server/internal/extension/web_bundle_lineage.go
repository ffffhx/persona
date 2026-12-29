package extension

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// webBundleLineage keeps the identity of each sealed page across manager
// restarts and changes to the rest of the package.
type webBundleLineage struct {
	InstallID extwire.WebBundleInstallID      `json:"install_id,omitempty"`
	Pages     map[string]webBundlePageLineage `json:"pages,omitempty"`
}

type webBundlePageLineage struct {
	Revision              string                   `json:"revision"`
	PriorDigest           extwire.PageDigest       `json:"prior_digest,omitempty"`
	BackendArtifactDigest extwire.PageDigest       `json:"backend_artifact_digest,omitempty"`
	Diff                  []extwire.PageFileChange `json:"diff"`
	Actions               extwire.PageActionDiff   `json:"actions,omitzero"`
	Queries               extwire.PageActionDiff   `json:"queries,omitzero"`
	RequireApproval       bool                     `json:"require_approval,omitempty"`
}

func nextWebBundleLineage(prior *Extension, signedBy string, sealed webBundleSnapshots) webBundleLineage {
	var next webBundleLineage
	if prior != nil && (len(prior.webBundles) != 0 || prior.Record.WebBundleLineage.InstallID != "") {
		next.InstallID = prior.webBundleInstallID()
	}
	if len(sealed) == 0 {
		return next
	}
	if next.InstallID == "" {
		next.InstallID = extwire.WebBundleInstallID(newID())
	}
	next.Pages = make(map[string]webBundlePageLineage, len(sealed))
	for id, after := range sealed {
		var before *WebBundleSnapshot
		if prior != nil {
			before = prior.WebBundleSnapshot(id)
		}
		if before != nil && before.Digest() == after.Digest() && prior.Record.MarketKey == signedBy {
			pageLineage := prior.webBundlePageLineage(id, before)
			if after.backend != "" && pageLineage.BackendArtifactDigest == "" {
				pageLineage.BackendArtifactDigest = extwire.PageDigest(after.backend)
			}
			next.Pages[id] = pageLineage
			continue
		}
		next.Pages[id] = describeWebBundleChange(newID(), before, after)
	}
	return next
}

func (p *Extension) webBundleInstallID() extwire.WebBundleInstallID {
	// Packages installed before page lineage tracking used the registry's installed_at lineage.
	return cmp.Or(p.Record.WebBundleLineage.InstallID, extwire.WebBundleInstallID(p.Record.InstalledAt.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)))
}

func (p *Extension) webBundlePageLineage(id string, snapshot *WebBundleSnapshot) webBundlePageLineage {
	if since, ok := p.Record.WebBundleLineage.Pages[id]; ok {
		return since
	}
	return describeWebBundleChange("", nil, snapshot)
}

func describeWebBundleChange(revision string, before, after *WebBundleSnapshot) webBundlePageLineage {
	diff := diffWebBundles(before, after)
	out := make([]extwire.PageFileChange, 0, len(diff.Added)+len(diff.Modified)+len(diff.Removed))
	for _, f := range diff.Added {
		out = append(out, extwire.PageFileChange{Path: f.Path, After: extwire.PageDigest(f.Sha256)})
	}
	for _, f := range diff.Modified {
		out = append(out, extwire.PageFileChange{Path: f.After.Path, Before: extwire.PageDigest(f.Before.Sha256), After: extwire.PageDigest(f.After.Sha256)})
	}
	for _, f := range diff.Removed {
		out = append(out, extwire.PageFileChange{Path: f.Path, Before: extwire.PageDigest(f.Sha256)})
	}
	lineage := webBundlePageLineage{Revision: revision, Diff: out,
		Actions: extwire.PageActionDiff{Added: diff.AddedActions, Removed: diff.RemovedActions},
		Queries: extwire.PageActionDiff{Added: diff.AddedQueries, Removed: diff.RemovedQueries},
	}
	if before != nil {
		lineage.PriorDigest = extwire.PageDigest(before.Digest())
	}
	if after != nil && after.backend != "" {
		lineage.BackendArtifactDigest = extwire.PageDigest(after.backend)
	}
	return lineage
}

func cloneWebBundleLineage(prior *Extension) webBundleLineage {
	lineage := prior.Record.WebBundleLineage
	if lineage.InstallID == "" {
		lineage.InstallID = prior.webBundleInstallID()
	}
	if lineage.Pages != nil {
		lineage.Pages = maps.Clone(lineage.Pages)
	} else {
		lineage.Pages = make(map[string]webBundlePageLineage)
	}
	return lineage
}

// reconcileSealedWebBundles detects unexpected on-disk web bundle or privileged
// backend binary changes outside an explicit install, upgrade, or rollback
// (startup load, re-enable, dev restart, and runtime owner reconciliation).
// On drift it downgrades signed provenance to unsigned, rotates affected page
// revisions, records the new backend artifact digest, and sets RequireApproval
// so the Hub pauses prior consent and demands explicit owner re-approval.
// For clean legacy rows that predate persisted backend digests, it verifies
// PackageDigest and backfills BackendArtifactDigest without rotating revisions
// or requiring re-approval; if neither BackendArtifactDigest nor PackageDigest
// is present, it fails closed (downgrading any signed provenance and requiring
// explicit owner re-approval).
func reconcileSealedWebBundles(prior *Extension, sealed webBundleSnapshots) (row Record, drifted, changed bool) {
	row = prior.Record
	if len(sealed) == 0 {
		return row, false, false
	}
	driftedPages := make(map[string]bool)
	var legacyFPChecked bool
	var legacyFPDrifted bool
	needsBackfill := false
	for id, after := range sealed {
		before := prior.WebBundleSnapshot(id)
		prev, hasPrev := prior.Record.WebBundleLineage.Pages[id]
		if before != nil && (before.backend != after.backend || before.Digest() != after.Digest()) {
			driftedPages[id] = true
			continue
		}
		if after.backend != "" {
			if hasPrev && prev.BackendArtifactDigest != "" {
				if string(prev.BackendArtifactDigest) != after.backend {
					driftedPages[id] = true
				}
				continue
			}
			if before == nil && row.Source == SourceInstalled {
				if row.PackageDigest == "" || prior.Dir == "" {
					driftedPages[id] = true
					continue
				}
				if !legacyFPChecked {
					fp, err := packageFingerprint(prior.Dir, sealed)
					legacyFPDrifted = err != nil || fp != row.PackageDigest
					legacyFPChecked = true
				}
				if legacyFPDrifted {
					driftedPages[id] = true
					continue
				}
			}
			needsBackfill = true
		}
	}
	if len(driftedPages) == 0 {
		if !needsBackfill {
			return row, false, false
		}
		lineage := cloneWebBundleLineage(prior)
		for id, after := range sealed {
			if after.backend == "" {
				continue
			}
			if page, ok := lineage.Pages[id]; ok {
				if page.BackendArtifactDigest == "" {
					page.BackendArtifactDigest = extwire.PageDigest(after.backend)
					lineage.Pages[id] = page
					changed = true
				}
			} else {
				lineage.Pages[id] = describeWebBundleChange("", nil, after)
				changed = true
			}
		}
		if changed {
			row.WebBundleLineage = lineage
		}
		return row, false, changed
	}

	provenanceDowngraded := false
	if row.Source == SourceInstalled && (row.MarketKey != "" || row.PackageDigest != "") {
		provenanceDowngraded = row.MarketKey != ""
		row.MarketKey = ""
		row.PackageDigest = ""
	}
	lineage := cloneWebBundleLineage(prior)
	if lineage.InstallID == "" {
		lineage.InstallID = extwire.WebBundleInstallID(newID())
	}
	for id, after := range sealed {
		before := prior.WebBundleSnapshot(id)
		prev, hasPrev := prior.Record.WebBundleLineage.Pages[id]
		if !driftedPages[id] && !provenanceDowngraded {
			if hasPrev {
				if after.backend != "" && prev.BackendArtifactDigest == "" {
					prev.BackendArtifactDigest = extwire.PageDigest(after.backend)
				}
				lineage.Pages[id] = prev
			} else if before != nil {
				lineage.Pages[id] = prior.webBundlePageLineage(id, before)
			} else {
				lineage.Pages[id] = describeWebBundleChange(newID(), nil, after)
			}
			continue
		}
		var next webBundlePageLineage
		switch {
		case before != nil:
			next = describeWebBundleChange(newID(), before, after)
		case hasPrev && (prev.BackendArtifactDigest != "" || after.backend == ""):
			next = webBundlePageLineage{
				Revision:              newID(),
				PriorDigest:           extwire.PageDigest(digestWebBundle(after.contract, string(prev.BackendArtifactDigest))),
				BackendArtifactDigest: extwire.PageDigest(after.backend),
				Diff:                  []extwire.PageFileChange{},
			}
		default:
			next = describeWebBundleChange(newID(), nil, after)
		}
		next.RequireApproval = true
		lineage.Pages[id] = next
	}
	row.WebBundleLineage = lineage
	return row, true, true
}

// WithWebBundleExtension keeps package replacement and owner decisions in
// order. The callback receives the verified state for the exact public ID.
func (r *Registry) WithWebBundleExtension(id string, use func(*Extension) error) error {
	unlock, err := r.beginOperation()
	if err != nil {
		return err
	}
	defer unlock()
	p := r.Snapshot(id)
	if p != nil && p.Record.ID != id {
		p = nil
	}
	return use(p)
}

// WebBundleBackendMatches checks whether page's sealed privileged backend
// artifact still matches the on-disk executable for this registry's platform.
// Inactive or static pages do not bind a backend artifact and return true.
func (r *Registry) WebBundleBackendMatches(p *Extension, page string) bool {
	if p == nil {
		return true
	}
	s := p.ActiveWebBundle(page)
	if s == nil || s.Tier() != wire.WebBundleTierPrivileged {
		return true
	}
	return p.WebBundleBackendMatches(s, r.platform)
}

// ReconcileWebBundleBackend re-verifies and re-seals an enabled extension's
// web bundles when its on-disk privileged backend executable changed out of
// band. Changed pages receive a new lineage revision with RequireApproval so
// stale grants are retired and the owner must explicitly re-authorize the new
// digest. If a signed market package drifted on disk, its verified market
// provenance is dropped before re-sealing.
func (r *Registry) ReconcileWebBundleBackend(ctx context.Context, id, page string) error {
	unlock, err := r.beginOperation()
	if err != nil {
		return err
	}
	defer unlock()
	prior := r.Snapshot(id)
	if prior == nil || prior.Record.ID != id || r.WebBundleBackendMatches(prior, page) {
		return nil
	}
	var sealed webBundleSnapshots
	switch {
	case prior.Record.Source == SourceInstalled && prior.Dir != "" && prior.Record.Remote == nil:
		sealed, err = verifyWebPackageFor(ctx, prior.Full, prior.Dir, r.platform, restorePackage)
	case prior.Record.Source == SourceDev && prior.Dir != "":
		var webDirs []string
		webDirs, err = checkedWebDirs(prior.Full, prior.Dir)
		if err == nil {
			sealed, err = sealWebBundles(ctx, prior.Full, prior.Dir, r.platform, webDirs, admitPackage)
		}
	default:
		return errors.New("web bundle backend artifact changed and cannot be reconciled")
	}
	if err != nil {
		return err
	}
	if refreshed := sealed[page]; refreshed == nil || !prior.WebBundleBackendMatches(refreshed, r.platform) {
		return errors.New("reconciled web bundle backend does not match disk")
	}
	row, drifted, _ := reconcileSealedWebBundles(prior, sealed)
	if !drifted {
		return nil
	}
	mutation := r.settingsWrite(id)
	defer mutation.finish()
	if row.Source == SourceInstalled {
		row.ExpectedUpdatedAt = prior.Record.UpdatedAt
		revision, err := r.put(ctx, row)
		if err != nil {
			return err
		}
		row.UpdatedAt = revision
	} else {
		row.UpdatedAt = r.revisionAfter(prior.Record.UpdatedAt)
	}
	r.mu.Lock()
	if cur := r.extensions[id]; cur != nil {
		updated := snapshotExtension(cur)
		updated.Record.MarketKey = row.MarketKey
		updated.Record.PackageDigest = row.PackageDigest
		updated.Record.WebBundleLineage = row.WebBundleLineage
		updated.Record.UpdatedAt = row.UpdatedAt
		updated.webBundles = sealed
		r.extensions[id] = updated
	}
	r.mu.Unlock()
	unlock()
	mutation.changed(Change{ID: id, Kind: "config", Old: prior})
	return nil
}

// WebBundleOwnerSnapshot projects the package verifier's sealed data for the
// Hub to bind to its enrolled owner. It never reopens bundle files.
func (p *Extension) WebBundleOwnerSnapshot(manager, page string, source VerifiedProvenance) *extwire.PageSnapshot {
	s := p.ActiveWebBundle(page)
	if s == nil || !source.Valid() {
		return nil
	}
	lineage := p.webBundlePageLineage(page, s)
	out := &extwire.PageSnapshot{
		Identity: extwire.PageSnapshotIdentity{PageSnapshotRef: extwire.PageSnapshotRef{
			Manager: manager, ExtensionID: wireids.ExtensionID(p.Record.ID), PageID: extwire.WebBundlePageID(page),
		}, InstallID: p.webBundleInstallID()},
		SourceRevision: lineage.Revision, Digest: extwire.PageDigest(s.Digest()), Tier: extwire.WebBundleTier(s.Tier()),
		ConsentDigest: extwire.PageDigest(s.ConsentDigest()), Provenance: source.kind,
		PriorDigest: lineage.PriorDigest,
		Entry:       s.Entry(), BackendArtifactDigest: extwire.PageDigest(s.backend), RequireApproval: lineage.RequireApproval, UpgradeDiff: lineage.Diff, UpgradeActions: lineage.Actions,
		Publisher:      MarketKeyID(p.Record.MarketKey),
		ActionContract: extwire.NewPageActionContract(s.contract.AllowedActions).WithMetadata(s.contract.ActionMetadata),
		AllowedQueries: s.AllowedQueries(), UpgradeQueries: lineage.Queries,
	}
	out.Files = make([]extwire.PageSnapshotFile, 0, len(s.contract.Files))
	for _, f := range s.contract.Files {
		out.Files = append(out.Files, extwire.PageSnapshotFile{Path: f.Path, SHA256: extwire.PageDigest(f.Sha256), Bytes: int(f.Bytes)})
	}
	out.StaticScanSummary.Findings = make([]string, 0, len(s.scan.Findings))
	for _, finding := range s.scan.Findings {
		out.StaticScanSummary.Findings = append(out.StaticScanSummary.Findings, finding.Kind+" ("+finding.Path+")")
	}
	return out
}

func (p *Extension) ActiveWebBundle(page string) *WebBundleSnapshot {
	if p == nil || !p.Record.Enabled || slices.Contains(p.Record.DisabledContributions, ContributionKey("ui", page)) {
		return nil
	}
	return p.verifiedWebBundle(page)
}

func (p *Extension) verifiedWebBundle(page string) *WebBundleSnapshot {
	if p.Problem != "" {
		return nil
	}
	s := p.WebBundleSnapshot(page)
	if s != nil && s.backend != "" && p.Record.Remote != nil {
		// An attached process has no verified backend artifact.
		return nil
	}
	return s
}

// WebBundleInstallation lists the package's sealed versions without establishing owner authority.
func (p *Extension) WebBundleInstallation(id string) extwire.WebBundleInstallation {
	out := extwire.WebBundleInstallation{ExtensionID: wireids.ExtensionID(id)}
	if p == nil {
		return out
	}
	out.InstallID = p.webBundleInstallID()
	out.Pages = make(map[extwire.WebBundlePageID]extwire.WebBundleSourceVersion, len(p.webBundles))
	for page := range p.webBundles {
		if s := p.verifiedWebBundle(page); s != nil {
			out.Pages[extwire.WebBundlePageID(page)] = extwire.WebBundleSourceVersion{
				Digest: extwire.PageDigest(s.Digest()), Revision: p.Record.WebBundleLineage.Pages[page].Revision,
			}
		}
	}
	return out
}

// MatchesWebBundle verifies that a use still addresses the installed
// activation, including when rollback returns to the same bytes.
func (p *Extension) MatchesWebBundle(id extwire.PageSnapshotIdentity, digest extwire.PageDigest, revision string) bool {
	page := string(id.PageID)
	s := p.ActiveWebBundle(page)
	return s != nil && string(id.ExtensionID) == p.Record.ID && id.InstallID == p.webBundleInstallID() &&
		p.Record.WebBundleLineage.Pages[page].Revision == revision && extwire.BoundWebBundleDigest(id, extwire.PageDigest(s.Digest())) == digest
}
