package upgrade

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type candidateRequest struct {
	Format   int             `json:"format"`
	Policy   hubPolicyWire   `json:"policy"`
	Snapshot hubSnapshotWire `json:"snapshot"`
}

type candidateResponse struct {
	Format                int                     `json:"format"`
	Checks                []proto.HubUpgradeCheck `json:"checks"`
	CheckedDatabaseWrites bool                    `json:"checked_database_writes,omitempty"`
}

// RunHubPreflight invokes a publisher-verified candidate with only the selected facts on stdin. Bound time and
// output even if that program hangs or violates the protocol. Candidate diagnostics never enter update status.
func RunHubPreflight(ctx context.Context, binary string, policy HubPolicy, snapshot HubSnapshot) ([]proto.HubUpgradeCheck, error) {
	payload, err := json.Marshal(candidateRequest{preflightFormat, policy.rules, snapshot.data})
	if err != nil || len(payload) > preflightLimit {
		return nil, errors.New("Hub preflight snapshot exceeds the protocol budget")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "hub", "preflight")
	cmd.Env = []string{}
	cmd.Dir = filepath.Dir(binary)
	cmd.Stdin = bytes.NewReader(payload)
	var out candidateOutput
	cmd.Stdout, cmd.WaitDelay = &out, 200*time.Millisecond
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("candidate Hub preflight did not complete")
	}
	var response candidateResponse
	if err := decodePreflight(out.buffer.Bytes(), &response); err != nil || response.Format != preflightFormat || response.Checks == nil {
		return nil, errors.New("candidate Hub preflight returned an invalid response")
	}
	if snapshot.data.DatabaseGenerations != nil && !response.CheckedDatabaseWrites {
		return nil, errors.New("candidate Hub preflight did not check database writes")
	}
	for _, check := range response.Checks {
		if !check.Category.Valid() || !check.Severity.Valid() || !check.Code.Valid() || !check.NextStep.Valid() {
			return nil, errors.New("candidate Hub preflight returned an unknown finding")
		}
		for _, kind := range check.Affected {
			if !kind.Valid() {
				return nil, errors.New("candidate Hub preflight returned an unknown affected object")
			}
		}
	}
	return response.Checks, nil
}

type candidateOutput struct{ buffer bytes.Buffer }

func (b *candidateOutput) Write(p []byte) (int, error) {
	if len(p) > preflightLimit-b.buffer.Len() {
		return 0, errors.New("candidate Hub preflight output is too large")
	}
	return b.buffer.Write(p)
}

// ServeHubPreflight is the candidate's read-only command. It opens neither configuration nor PostgreSQL.
func ServeHubPreflight(ctx context.Context, in io.Reader, out io.Writer, binaryBuild int64) error {
	return ServeHubPreflightWithRegistry(ctx, in, out, binaryBuild, HubMigrationRegistry(), db.CurrentCompatibility)
}

// ServeHubPreflightWithRegistry runs the read-only contract for the units wired into this candidate.
func ServeHubPreflightWithRegistry(ctx context.Context, in io.Reader, out io.Writer, binaryBuild int64, registry Registry,
	compatibility func(db.MigrationTrack) db.CompatibilityPolicy) error {
	payload, err := io.ReadAll(io.LimitReader(in, preflightLimit+1))
	if err != nil {
		return err
	}
	var request candidateRequest
	if err := decodePreflight(payload, &request); err != nil || request.Format != preflightFormat || request.Snapshot.Build != binaryBuild {
		return errors.New("invalid candidate Hub preflight request")
	}
	raw, err := json.Marshal(request.Policy)
	if err != nil {
		return err
	}
	policy, err := ParseHubPolicy(raw)
	if err != nil {
		return err
	}
	if err := policy.checkMigrations(registry); err != nil {
		return err
	}
	if len(request.Snapshot.References) != len(policy.rules.Retired) || len(request.Snapshot.Config) != len(policy.rules.Config) {
		return errors.New("candidate Hub preflight snapshot does not match its declaration")
	}
	request.Snapshot.Protocol = proto.Protocol
	checks := policy.Evaluate(HubSnapshot{request.Snapshot})
	generations := request.Snapshot.DatabaseGenerations
	checks = append(checks, generations.checkWrites(func(track db.MigrationTrack, generation int64) bool {
		return compatibility(track).SupportsWritesAt(generation)
	})...)
	if checks == nil {
		checks = []proto.HubUpgradeCheck{}
	}
	return json.NewEncoder(out).Encode(candidateResponse{
		Format: preflightFormat, Checks: checks, CheckedDatabaseWrites: generations != nil,
	})
}
