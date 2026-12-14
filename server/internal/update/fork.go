package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// Repository identifies this distribution in executable self-checks. Keep the Go module path unchanged.
const Repository = "ffffhx/persona"
const DefaultFeed = "https://github.com/" + Repository + githubLatestPath

// ReleaseURL preserves explicit private publishers and gives only numbered release builds a default.
func ReleaseURL(channel, base string) string {
	if channel == Release && strings.TrimSpace(base) == "" {
		return DefaultFeed
	}
	return ForkSource(base)
}

// Migrate a stale upstream URL from old deployment scripts or saved Hub/Node settings.
func ForkSource(base string) string {
	u, err := url.Parse(strings.TrimSpace(base))
	if err == nil && strings.EqualFold(u.Hostname(), "github.com") {
		path := strings.ToLower(strings.Trim(u.Path, "/"))
		if path == "nwverse/persona" || strings.HasPrefix(path, "nwverse/persona/") {
			return DefaultFeed
		}
	}
	return base
}

// ForkTag returns the immutable asset directory for a version of our GitHub feed.
// Custom publishers continue to use their own manifest layout.
func ForkTag(base, version string) string {
	if !strings.EqualFold(strings.TrimRight(base, "/"), DefaultFeed) || !tagVersion.MatchString(version) {
		return ""
	}
	return releaseBase(DefaultFeed, version)
}

func verifySum(ctx context.Context, client *http.Client, tag, name, digest string) error {
	const limit = 1 << 20
	data, err := get(ctx, client, tag+"/SHA256SUMS", limit+1)
	if err != nil {
		return fmt.Errorf("SHA256SUMS: %w", err)
	}
	if len(data) > limit {
		return errors.New("oversized SHA256SUMS")
	}
	matches := 0
	for _, line := range strings.Split(string(data), "\n") {
		parts := strings.Fields(line)
		if len(parts) == 2 && strings.TrimPrefix(parts[1], "*") == name {
			matches++
			if len(digest) != sha256.Size*2 || parts[0] != digest {
				return fmt.Errorf("%w: SHA256SUMS for %s", errMismatch, name)
			}
		}
	}
	if matches != 1 {
		return fmt.Errorf("%w: expected exactly one SHA256SUMS entry for %s", errMismatch, name)
	}
	return nil
}

// VerifyFeed binds the moving latest.json to its tagged release before offering it.
func VerifyFeed(ctx context.Context, client *http.Client, base string, data []byte, m *Manifest) error {
	if !strings.EqualFold(strings.TrimRight(base, "/"), DefaultFeed) {
		return nil
	}
	tag := ForkTag(base, m.Version)
	if tag == "" {
		return errors.New("invalid fork release version")
	}
	sum := sha256.Sum256(data)
	return verifySum(ctx, client, tag, "latest.json", hex.EncodeToString(sum[:]))
}
