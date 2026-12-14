package node

import (
	"cmp"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/tokenuse"
)

// AGY rewrites its transcript when a step finishes. Read changed snapshots in
// full so an in-place update near the beginning is counted too. Retain only
// the file stamp for live reads; the meter deduplicates the completed steps.
type agyTranscriptStamp struct {
	modified time.Time
	size     int64
}

type agyUsage struct{ stamps map[string]agyTranscriptStamp }

func (*agyUsage) agent() string { return tokenuse.Agy }

func agyStandardRoots(home string) []string {
	var roots []string
	cliHome := strings.TrimSpace(os.Getenv("ANTIGRAVITY_CLI_HOME"))
	if cliHome != "" {
		roots = append(roots, cliHome)
	} else if cfgDir := strings.TrimSpace(os.Getenv("ANTIGRAVITY_CLI_CONFIG_DIR")); cfgDir != "" {
		roots = append(roots, cfgDir)
	}
	if agyHome := strings.TrimSpace(os.Getenv("ANTIGRAVITY_HOME")); agyHome != "" {
		for _, cand := range []string{
			filepath.Join(agyHome, "antigravity-cli"),
			filepath.Join(agyHome, ".gemini", "antigravity-cli"),
			agyHome,
		} {
			if st, err := os.Stat(cand); err == nil && st.IsDir() {
				roots = append(roots, cand)
				break
			}
		}
	}
	if home != "" && cliHome == "" {
		roots = append(roots, filepath.Join(home, ".gemini", "antigravity-cli"))
	}
	return roots
}

func agyTranscripts(n *Node) []string {
	if n.sessionScope != nil {
		return nil
	}
	config := os.Getenv("XDG_CONFIG_HOME")
	if runtime.GOOS == "windows" {
		config = cmp.Or(config, os.Getenv("APPDATA"))
	}
	config = cmp.Or(config, filepath.Join(n.home, ".config"))
	herdr := cmp.Or(os.Getenv("HERDR_APP_HOME"), filepath.Join(config, "herdr-app"))
	profiles, _ := filepath.Glob(filepath.Join(herdr, "data", "antigravity-profiles", "*", "home", ".gemini", "antigravity-cli"))
	seenRoots := map[string]bool{}
	var files []string
	// Check Herdr profile roots before standard AGY roots so symlinked/overridden homes keep their profile prefix.
	for _, root := range append(profiles, agyStandardRoots(n.home)...) {
		key := filepath.Clean(root)
		if real, err := filepath.EvalSymlinks(root); err == nil {
			key = real
		}
		if runtime.GOOS == "windows" {
			key = strings.ToUpper(key)
		}
		if seenRoots[key] {
			continue
		}
		seenRoots[key] = true
		dirs, _ := filepath.Glob(filepath.Join(root, "brain", "*", ".system_generated", "logs"))
		for _, dir := range dirs {
			path := filepath.Join(dir, "transcript.jsonl")
			if _, err := os.Stat(path); os.IsNotExist(err) {
				path = filepath.Join(dir, "transcript_full.jsonl")
			}
			files = append(files, path)
		}
	}
	return files
}

func agyProfileFromPath(path string) string {
	parts := strings.Split(filepath.ToSlash(filepath.Clean(path)), "/")
	for i := 0; i+2 < len(parts); i++ {
		if parts[i] == "antigravity-profiles" && parts[i+1] != "" && parts[i+2] == "home" {
			return parts[i+1]
		}
	}
	return ""
}

func agySessionID(n *Node, path string) string {
	// <session>/.system_generated/logs/transcript.jsonl
	sessionDir := filepath.Clean(filepath.Join(filepath.Dir(path), "..", ".."))
	raw := filepath.Base(sessionDir)
	if profile := agyProfileFromPath(sessionDir); profile != "" {
		sid := "agy-" + profile + "-" + raw
		if n != nil && n.state != nil && profile == "pro" {
			if st, _ := n.state.get(sid); st.Launcher == "" {
				if legacy, _ := n.state.get("agy-" + raw); legacy.Launcher != "" {
					return "agy-" + raw
				}
			}
		}
		return sid
	}
	return "agy-" + raw
}

func readAgyTranscript(ctx context.Context, n *Node, path string, visit func(tokenuse.Record)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	session := agySessionID(n, path)
	parser := tokenuse.AgyParser(session)
	var pending []tokenuse.Record
	eachLineAt(f, func(line []byte, _, _ int64) bool {
		if ctx.Err() != nil {
			return false
		}
		r, ok := parser.Line(line)
		if !ok {
			return true
		}
		if r.Model == "" {
			pending = append(pending, r)
			return true
		}
		for _, p := range pending {
			p.Model = r.Model
			visit(p)
		}
		pending = nil
		visit(r)
		return true
	})
	if ctx.Err() == nil {
		for _, p := range pending {
			visit(p)
		}
	}
	return ctx.Err()
}

func (a *agyUsage) poll(ctx context.Context, n *Node, cutoff time.Time) []tokenuse.Record {
	next := make(map[string]agyTranscriptStamp)
	var out []tokenuse.Record
	for _, path := range agyTranscripts(n) {
		st, err := os.Stat(path)
		if err != nil || st.ModTime().Before(cutoff) {
			continue
		}
		stamp := agyTranscriptStamp{st.ModTime(), st.Size()}
		if a.stamps[path] != stamp {
			err := readAgyTranscript(ctx, n, path, func(r tokenuse.Record) {
				if !r.Time.Before(cutoff) {
					out = append(out, r)
				}
			})
			if err != nil {
				continue
			}
		}
		next[path] = stamp
	}
	a.stamps = next
	return out
}

func (*agyUsage) between(ctx context.Context, n *Node, start, end time.Time) ([]tokenuse.Record, error) {
	var out []tokenuse.Record
	for _, path := range agyTranscripts(n) {
		st, err := os.Stat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if st.ModTime().Before(start) {
			continue
		}
		err = readAgyTranscript(ctx, n, path, func(r tokenuse.Record) {
			if !r.Time.Before(start) && r.Time.Before(end) {
				out = append(out, r)
			}
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (*agyUsage) first(ctx context.Context, n *Node) time.Time {
	var first time.Time
	for _, path := range agyTranscripts(n) {
		if ctx.Err() != nil {
			break
		}
		_ = readAgyTranscript(ctx, n, path, func(r tokenuse.Record) {
			if first.IsZero() || r.Time.Before(first) {
				first = r.Time
			}
		})
	}
	return first
}
