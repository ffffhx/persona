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
	"strings"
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

func regularFile(path string) bool {
	if path == "" {
		return false
	}
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

func hasQuotaReporterConfig(dir string) bool {
	if cfg := strings.TrimSpace(os.Getenv("AGY_QUOTA_REPORTER_CONFIG")); cfg != "" {
		return regularFile(cfg)
	}
	return regularFile(filepath.Join(dir, "agy-quota-reporter.json"))
}

// resolveQuotaReporterScript locates agy-quota-reporter.mjs in order:
//  1. Explicit PERSONA_AGY_QUOTA_REPORTER override.
//  2. Installed script at <node dir>/bin/agy-quota-reporter.mjs.
//  3. Repo checkout fallback (integrations/antigravity/agy-quota-reporter.mjs) when
//     the machine has configured agy-quota-reporter.json (so unconfigured machines
//     stay unavailable instead of advertising a broken refresh button).
func resolveQuotaReporterScript(dir string) string {
	if override := strings.TrimSpace(os.Getenv("PERSONA_AGY_QUOTA_REPORTER")); override != "" {
		if regularFile(override) {
			return override
		}
		return ""
	}
	installed := filepath.Join(dir, "bin", "agy-quota-reporter.mjs")
	if regularFile(installed) {
		return installed
	}
	if !hasQuotaReporterConfig(dir) {
		return ""
	}
	var roots []string
	if exe, err := os.Executable(); err == nil {
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			exe = real
		}
		roots = append(roots, filepath.Dir(exe))
	}
	if wd, err := os.Getwd(); err == nil {
		roots = append(roots, wd)
	}
	seen := map[string]bool{}
	for _, start := range roots {
		cur := start
		for range 5 {
			if cur == "" || seen[cur] {
				break
			}
			seen[cur] = true
			for _, rel := range []string{
				filepath.Join("integrations", "antigravity", "agy-quota-reporter.mjs"),
				"agy-quota-reporter.mjs",
			} {
				cand := filepath.Join(cur, rel)
				if regularFile(cand) {
					return cand
				}
			}
			parent := filepath.Dir(cur)
			if parent == cur {
				break
			}
			cur = parent
		}
	}
	return ""
}

func (n *Node) usageRefresh(start bool) proto.UsageRound {
	// The reporter owns POSIX locks and uses macOS Keychain and PTYs.
	// Windows still meters transcripts without attempting these probes.
	if runtime.GOOS != "darwin" || n.usageWin.off.Load() {
		return proto.UsageRound{Status: "unavailable"}
	}
	script := resolveQuotaReporterScript(n.dir)
	if script == "" {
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
