package node

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// Exercise the same RPC worker and named JS entry point as the installed reporter.
// The fixture has no access to an upstream or any credential.
func TestUsageRefreshSingleWorkerAndRecovery(t *testing.T) {
	n := &Node{dir: t.TempDir()}
	bin := filepath.Join(n.dir, "bin")
	usage := filepath.Join(n.dir, "usage")
	for _, dir := range []string{bin, usage} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	script := filepath.Join(bin, "agy-quota-reporter.mjs")
	body := `import fs from 'node:fs';const dir=process.env.PERSONA_HOME+'/usage/';
 export async function manualRefresh(){fs.appendFileSync(dir+'calls','1');
 await new Promise(r=>setTimeout(r,250));fs.writeFileSync(dir+'reporter-round.json',JSON.stringify({status:'success',finished_at:new Date().toISOString()}))}`
	if err := os.WriteFile(script, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(usage, "reporter-round.json")
	if err := os.WriteFile(state, []byte(`{"status":"running"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if got := n.usageRefresh(false); got.Status != "failed" || got.Errors[0].Code != "INTERRUPTED" {
		t.Fatal(got)
	}
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			if got := n.usageRefresh(true); got.Status != "running" {
				t.Errorf("%+v", got)
			}
		})
	}
	wg.Wait()
	until := time.Now().Add(8 * time.Second)
	for n.usageRefresh(false).Status == "running" && time.Now().Before(until) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := n.usageRefresh(true); got.Status != "success" {
		t.Fatal(got)
	}
	data, err := os.ReadFile(filepath.Join(usage, "calls"))
	if err != nil || string(data) != "1" {
		t.Fatalf("calls %q: %v", data, err)
	}
	n.setUsageWindows(false)
	if got := n.usageRefresh(true); got.Status != "unavailable" {
		t.Fatal(got)
	}
}

func TestUsageRefreshScriptResolutionAndGracefulFallback(t *testing.T) {
	dir := t.TempDir()
	n := &Node{dir: dir}
	// Without an installed script or reporter config, refresh degrades to unavailable.
	t.Setenv("PERSONA_AGY_QUOTA_REPORTER", "")
	t.Setenv("AGY_QUOTA_REPORTER_CONFIG", "")
	if got := resolveQuotaReporterScript(dir); got != "" {
		t.Fatalf("expected empty script without config, got %q", got)
	}
	if got := n.usageRefresh(false); got.Status != "unavailable" {
		t.Fatalf("expected unavailable without script/config, got %+v", got)
	}

	// Configuring agy-quota-reporter.json enables automatic discovery of the repo script.
	if err := os.WriteFile(filepath.Join(dir, "agy-quota-reporter.json"), []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	found := resolveQuotaReporterScript(dir)
	if found == "" || filepath.Base(found) != "agy-quota-reporter.mjs" {
		t.Fatalf("expected repo agy-quota-reporter.mjs fallback, got %q", found)
	}
	if got := n.usageRefresh(false); got.Status != "idle" {
		t.Fatalf("expected idle when repo fallback resolves, got %+v", got)
	}

	// Explicit override takes priority.
	custom := filepath.Join(dir, "custom-reporter.mjs")
	if err := os.WriteFile(custom, []byte("export async function manualRefresh(){}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_AGY_QUOTA_REPORTER", custom)
	if got := resolveQuotaReporterScript(dir); got != custom {
		t.Fatalf("expected explicit override %q, got %q", custom, got)
	}
}
