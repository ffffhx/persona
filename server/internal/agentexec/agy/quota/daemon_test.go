package quota

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/usagequota"
)

func TestDiscoverLiveDaemonsFiltersAndOrdersNewestFirst(t *testing.T) {
	cfgDir := t.TempDir()
	daemonDir := filepath.Join(cfgDir, "daemon")
	if err := os.MkdirAll(daemonDir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name, content string, mtime time.Time) {
		t.Helper()
		p := filepath.Join(daemonDir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	base := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	write("cli_older.json", `{"pid":101,"httpPort":50001,"csrfToken":"tok-old"}`, base)
	write("cli_newer.json", `{"pid":102,"httpPort":50002,"csrfToken":"tok-new"}`, base.Add(time.Minute))
	write("cli_dead.json", `{"pid":999,"httpPort":50003,"csrfToken":"tok-dead"}`, base.Add(2*time.Minute))
	write("cli_nocsrf.json", `{"pid":103,"httpPort":50004,"csrfToken":""}`, base.Add(3*time.Minute))
	write("cli_badport.json", `{"pid":104,"httpPort":0,"csrfToken":"tok-bad"}`, base.Add(4*time.Minute))
	write("other_105.json", `{"pid":105,"httpPort":50005,"csrfToken":"tok-other"}`, base.Add(5*time.Minute))
	if runtime.GOOS != "windows" {
		outside := filepath.Join(t.TempDir(), "outside.json")
		if err := os.WriteFile(outside, []byte(`{"pid":106,"httpPort":50006,"csrfToken":"tok-link"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(daemonDir, "cli_symlink.json")); err != nil {
			t.Fatal(err)
		}
	}

	got := discoverLiveDaemons(cfgDir, func(pid int) bool { return pid != 999 }, nil)
	if len(got) != 2 || got[0].pid != 102 || got[0].httpPort != 50002 || got[1].pid != 101 || got[1].httpPort != 50001 {
		t.Fatalf("discoverLiveDaemons = %+v, want [pid 102, pid 101]", got)
	}
}

func TestProbeLiveDaemonsFallbackAndRateLimit(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer failing.Close()

	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Codeium-Csrf-Token") != "good-csrf" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case NativeService + "RetrieveUserQuotaSummary":
			_, _ = io.WriteString(w, `{"response":{"groups":[{"displayName":"Gemini","buckets":[{"window":"5h","remainingFraction":0.6,"resetTime":"2026-12-21T16:00:00Z"}]}]}}`)
		case NativeService + "GetUserStatus":
			_, _ = io.WriteString(w, `{"userStatus":{"email":"ultra@example.com","userTier":{"id":"g1-ultra-tier","name":"Google AI Ultra"}}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer healthy.Close()

	acct, _, _, ok := probeLiveDaemons(t.Context(), NativeHTTPClient(), []liveDaemon{
		{pid: 1, httpPort: failing.Listener.Addr().(*net.TCPAddr).Port, csrfToken: "bad-csrf"},
		{pid: 2, httpPort: healthy.Listener.Addr().(*net.TCPAddr).Port, csrfToken: "good-csrf"},
	}, func() time.Time { return now })
	wantKey := usagequota.AgyAccountKey("ultra@example.com")
	if !ok || len(acct.Windows) != 1 || acct.Windows[0].UsedPercent != 40 || acct.Plan != "Google AI Ultra" || acct.AccountLabel != "ultra@example.com" || acct.AccountKey != wantKey {
		t.Fatalf("probeLiveDaemons = (%+v, %v), want AccountKey=%q", acct, ok, wantKey)
	}

	cfgDir := t.TempDir()
	daemonDir := filepath.Join(cfgDir, "daemon")
	if err := os.MkdirAll(daemonDir, 0o700); err != nil {
		t.Fatal(err)
	}
	port := healthy.Listener.Addr().(*net.TCPAddr).Port
	desc := `{"pid":42,"httpPort":` + strconv.Itoa(port) + `,"csrfToken":"good-csrf"}`
	if err := os.WriteFile(filepath.Join(daemonDir, "cli_42.json"), []byte(desc), 0o600); err != nil {
		t.Fatal(err)
	}
	name, plan, email, statusOK := ProbeProfileDaemonUserStatus(t.Context(), NativeHTTPClient(), cfgDir, func(pid int) bool { return pid == 42 }, nil)
	if !statusOK || name != "ultra@example.com" || plan != "Google AI Ultra" || email != "ultra@example.com" {
		t.Fatalf("ProbeProfileDaemonUserStatus = (%q, %q, %q, %v)", name, plan, email, statusOK)
	}

	var secondCalled atomic.Bool
	rateLimited := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "600")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer rateLimited.Close()
	afterLimit := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secondCalled.Store(true)
		w.WriteHeader(http.StatusOK)
	}))
	defer afterLimit.Close()

	_, failure, retryAfter, ok := probeLiveDaemons(t.Context(), NativeHTTPClient(), []liveDaemon{
		{pid: 1, httpPort: rateLimited.Listener.Addr().(*net.TCPAddr).Port, csrfToken: "csrf"},
		{pid: 2, httpPort: afterLimit.Listener.Addr().(*net.TCPAddr).Port, csrfToken: "csrf"},
	}, func() time.Time { return now })
	if ok || failure != RateLimited || retryAfter != 10*time.Minute || secondCalled.Load() {
		t.Fatalf("rate-limited probeLiveDaemons = (failure=%v, retry=%v, ok=%v), secondCalled=%v", failure, retryAfter, ok, secondCalled.Load())
	}
}
