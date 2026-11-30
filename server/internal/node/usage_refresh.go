package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// The short RPC only admits a worker. The reporter's kernel lock covers other
// node instances and scheduled launches that don't pass through this mutex.
type usageRefreshState struct {
	mu      sync.Mutex
	active  bool
	failure proto.UsageRound
}

func roundFailure(code string) proto.UsageRound {
	return proto.UsageRound{Status: "failed", FinishedAt: time.Now().UTC(),
		Errors: []proto.UsageIssue{{Source: "reporter", Stage: "start", Code: code}}}
}

func (n *Node) usageRefresh(start bool) proto.UsageRound {
	script := filepath.Join(n.dir, "bin", "agy-quota-reporter.mjs")
	if runtime.GOOS != "darwin" || n.usageWin.off.Load() {
		return proto.UsageRound{Status: "unavailable"}
	}
	if st, err := os.Stat(script); err != nil || !st.Mode().IsRegular() {
		return proto.UsageRound{Status: "unavailable"}
	}
	r := &n.usageWin.refresh
	r.mu.Lock()
	defer r.mu.Unlock()
	file := filepath.Join(n.dir, "usage", "reporter-round.json")
	state := proto.UsageRound{Status: "idle"}
	if data, err := os.ReadFile(file); err == nil {
		if json.Unmarshal(data, &state) != nil || !slices.Contains([]string{"idle", "background", "running", "failed", "success"}, state.Status) {
			state = proto.UsageRound{Status: "failed", Errors: []proto.UsageIssue{{Source: "reporter", Stage: "parse", Code: "INVALID_ROUND_STATE"}}}
		}
	}
	if state.Status == "background" {
		// Display a busy button. A POST admitted just before the heartbeat began
		// can attach a worker to complete the sources that it skipped.
		if !start && reporterLocked(file+".lock") {
			return proto.UsageRound{Status: "running", Background: !r.active}
		}
		state = proto.UsageRound{Status: "idle"}
	}
	if r.active {
		return proto.UsageRound{Status: "running"}
	}
	if state.Status == "running" {
		if reporterLocked(file + ".lock") {
			return state
		}
		// Re-read after observing the lock release. Publication precedes unlock.
		if data, err := os.ReadFile(file); err == nil {
			_ = json.Unmarshal(data, &state)
		}
		if state.Status == "running" {
			state = proto.UsageRound{Status: "failed", StartedAt: state.StartedAt,
				Errors: []proto.UsageIssue{{Source: "reporter", Stage: "sample", Code: "INTERRUPTED"}}}
		}
	}
	if r.failure.FinishedAt.After(state.FinishedAt) {
		state = r.failure
	}
	if !start || (!state.FinishedAt.IsZero() && time.Since(state.FinishedAt) < 15*time.Second) {
		return state
	}
	r.active = true
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
		defer cancel()
		err := runQuotaReporter(ctx, n.dir, script)
		r.mu.Lock()
		defer r.mu.Unlock()
		r.active = false
		if err != nil {
			code := "REPORTER_START_FAILED"
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				code = "REPORTER_TIMEOUT"
			}
			// Prefer the reporter's precise publication error when it completed.
			var done proto.UsageRound
			data, _ := os.ReadFile(file)
			if json.Unmarshal(data, &done) == nil && done.FinishedAt.After(state.FinishedAt) && done.Status == "failed" {
				return
			}
			r.failure = roundFailure(code)
		} else {
			r.failure = proto.UsageRound{}
		}
	}()
	return proto.UsageRound{Status: "running"}
}

func runQuotaReporter(ctx context.Context, dir, script string) error {
	bin, err := exec.LookPath("node")
	if err != nil {
		for _, p := range commonNodePaths() {
			if path, err := exec.LookPath(p); err == nil {
				bin = path
				break
			}
		}
	}
	if bin == "" {
		return errors.New("node unavailable")
	}
	// argv[1] deliberately isn't the script: importing an old reporter must
	// never enter its daemon/CLI main(). Only the new named export can run.
	const entry = "import {pathToFileURL} from 'node:url'; const m=await import(pathToFileURL(process.argv[2])); await m.manualRefresh()"
	cmd := exec.CommandContext(ctx, bin, "--input-type=module", "-e", entry, "usage-refresh", script)
	cmd.Env = append(os.Environ(), "PERSONA_HOME="+dir)
	return cmd.Run()
}
