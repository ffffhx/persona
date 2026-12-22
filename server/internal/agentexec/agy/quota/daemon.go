package quota

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	maxDaemonInfoBytes = 64 << 10
	daemonRPCPerTry    = 5 * time.Second
	daemonStatusPerTry = 1500 * time.Millisecond
)

type liveDaemon struct {
	pid       int
	httpPort  int
	csrfToken string
	modTime   time.Time
}

// discoverLiveDaemons reads live language-server daemon descriptors from
// <configDir>/daemon/cli_*.json, ordered newest-mtime first. Symlinks, non-regular files,
// unowned files, dead PIDs, and malformed entries are skipped.
func discoverLiveDaemons(configDir string, alive func(int) bool, owned func(os.FileInfo) bool) []liveDaemon {
	if configDir == "" || alive == nil {
		return nil
	}
	daemonPath := filepath.Join(configDir, "daemon")
	st, err := os.Lstat(daemonPath)
	if err != nil || !st.IsDir() {
		return nil
	}
	root, err := os.OpenRoot(daemonPath)
	if err != nil {
		return nil
	}
	defer root.Close()
	entries, err := os.ReadDir(daemonPath)
	if err != nil {
		return nil
	}
	var out []liveDaemon
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "cli_") || !strings.HasSuffix(name, ".json") {
			continue
		}
		info, err := root.Lstat(name)
		if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxDaemonInfoBytes {
			continue
		}
		if owned != nil && !owned(info) {
			continue
		}
		f, err := root.Open(name)
		if err != nil {
			continue
		}
		opened, statErr := f.Stat()
		var raw []byte
		if statErr == nil && os.SameFile(info, opened) {
			raw, err = io.ReadAll(io.LimitReader(f, maxDaemonInfoBytes+1))
		} else {
			err = errors.New("changed")
		}
		_ = f.Close()
		if err != nil || len(raw) > maxDaemonInfoBytes {
			continue
		}
		var desc struct {
			PID       int    `json:"pid"`
			HTTPPort  int    `json:"httpPort"`
			CSRFToken string `json:"csrfToken"`
		}
		if json.Unmarshal(raw, &desc) != nil {
			continue
		}
		if desc.PID <= 0 || desc.HTTPPort <= 0 || desc.HTTPPort > 65535 || desc.CSRFToken == "" {
			continue
		}
		if !alive(desc.PID) {
			continue
		}
		out = append(out, liveDaemon{
			pid:       desc.PID,
			httpPort:  desc.HTTPPort,
			csrfToken: desc.CSRFToken,
			modTime:   info.ModTime(),
		})
	}
	slices.SortFunc(out, func(a, b liveDaemon) int {
		if a.modTime.After(b.modTime) {
			return -1
		}
		if b.modTime.After(a.modTime) {
			return 1
		}
		return cmp.Compare(b.pid, a.pid)
	})
	return out
}

// ProbeProfileDaemons discovers live local language-server daemons under <configDir>/daemon/cli_*.json
// and queries them in newest-first order via zero-cost RetrieveUserQuotaSummary (forceRefresh=false),
// enriching the first non-empty reading with best-effort GetUserStatus. A rate limit (429 /
// RESOURCE_EXHAUSTED) stops further daemon attempts immediately.
func ProbeProfileDaemons(
	ctx context.Context,
	client *http.Client,
	configDir string,
	alive func(int) bool,
	owned func(os.FileInfo) bool,
	now func() time.Time,
) (proto.UsageNodeAccount, FailureKind, time.Duration, bool) {
	daemons := discoverLiveDaemons(configDir, alive, owned)
	if len(daemons) == 0 {
		return proto.UsageNodeAccount{}, Transient, 0, false
	}
	return probeLiveDaemons(ctx, client, daemons, now)
}

// ProbeProfileDaemonUserStatus queries live local language-server daemons under
// <configDir>/daemon/cli_*.json for GetUserStatus only (no quota RPC), returning the first
// valid identity (name, plan, email).
func ProbeProfileDaemonUserStatus(
	ctx context.Context,
	client *http.Client,
	configDir string,
	alive func(int) bool,
	owned func(os.FileInfo) bool,
) (name, plan, email string, ok bool) {
	daemons := discoverLiveDaemons(configDir, alive, owned)
	if len(daemons) == 0 {
		return "", "", "", false
	}
	if client == nil {
		client = NativeHTTPClient()
	}
	for _, d := range daemons {
		if ctx.Err() != nil {
			return "", "", "", false
		}
		statusCtx, statusCancel := context.WithTimeout(ctx, daemonStatusPerTry)
		statusRaw, statusErr := ReadNativeJSON(statusCtx, client, d.httpPort, d.csrfToken, "GetUserStatus", `{"metadata":{}}`, 64<<10)
		statusCancel()
		if statusErr != nil {
			continue
		}
		if us, parsed := ParseUserStatusJSON(statusRaw); parsed {
			return us.Name, us.Plan, us.Email, true
		}
	}
	return "", "", "", false
}

func probeLiveDaemons(
	ctx context.Context,
	client *http.Client,
	daemons []liveDaemon,
	now func() time.Time,
) (proto.UsageNodeAccount, FailureKind, time.Duration, bool) {
	if client == nil {
		client = NativeHTTPClient()
	}
	if now == nil {
		now = time.Now
	}
	var lastFailure FailureKind
	var lastRetry time.Duration
	for _, d := range daemons {
		if ctx.Err() != nil {
			return proto.UsageNodeAccount{}, Transient, 0, false
		}
		reqCtx, cancel := context.WithTimeout(ctx, daemonRPCPerTry)
		raw, err := ReadNativeJSON(reqCtx, client, d.httpPort, d.csrfToken, "RetrieveUserQuotaSummary", `{"request":{"forceRefresh":false}}`, 1<<20)
		cancel()
		if err != nil {
			var status *NativeStatusError
			if errors.As(err, &status) {
				switch {
				case status.StatusCode == http.StatusTooManyRequests || status.DetailKind == RateLimited:
					return proto.UsageNodeAccount{}, RateLimited, status.RetryAfter, false
				case status.StatusCode == http.StatusUnauthorized || status.StatusCode == http.StatusForbidden || status.DetailKind == Refused:
					lastFailure = Refused
				}
			}
			continue
		}
		sampledAt := now().UTC()
		windows := ParseQuotaWindows(raw, sampledAt)
		if len(windows) == 0 {
			var reply struct {
				Error json.RawMessage `json:"error"`
			}
			if json.Unmarshal(raw, &reply) == nil {
				switch ClassifyFailureText(reply.Error) {
				case RateLimited:
					return proto.UsageNodeAccount{}, RateLimited, 0, false
				case Refused:
					lastFailure = Refused
				}
			}
			continue
		}
		var plan, name, accountKey string
		statusCtx, statusCancel := context.WithTimeout(ctx, daemonStatusPerTry)
		statusRaw, statusErr := ReadNativeJSON(statusCtx, client, d.httpPort, d.csrfToken, "GetUserStatus", `{"metadata":{}}`, 64<<10)
		statusCancel()
		if statusErr == nil {
			if us, ok := ParseUserStatusJSON(statusRaw); ok {
				name = us.Name
				plan = us.Plan
				accountKey = agyEmailAccountKey(us.Email)
			}
		}
		return proto.UsageNodeAccount{
			UsageAccount: proto.UsageAccount{
				Provider:     "agy",
				Name:         cmp.Or(plan, "Antigravity"),
				Plan:         plan,
				AccountLabel: name,
				SampledAt:    sampledAt,
				Windows:      windows,
			},
			AccountKey: accountKey,
		}, Transient, 0, true
	}
	return proto.UsageNodeAccount{}, lastFailure, lastRetry, false
}

// agyEmailAccountKey matches usagequota.AgyAccountKey without importing usagequota
// (whose whitebox tests import this package).
func agyEmailAccountKey(cleanEmail string) string {
	if cleanEmail == "" {
		return ""
	}
	digest := sha256.Sum256([]byte("agy:" + strings.ToLower(cleanEmail)))
	return hex.EncodeToString(digest[:])
}
