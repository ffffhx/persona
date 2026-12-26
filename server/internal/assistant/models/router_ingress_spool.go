package models

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	routerIngressSchemaVersion = 1
	routerIngressSpoolMaxBytes = 4 << 20 // 4 MiB per active log, rotated once to .1
	routerIngressMaxTextRunes  = 1024
	routerIngressMaxTurnRunes  = 256
	routerIngressMaxRecent     = 2
	routerIngressSeenCap       = 1024
	routerIngressRecentConvCap = 256
	routerShadowLogEnv         = "PERSONA_ROUTER_SHADOW_LOG"
)

type routerIngressTurn struct {
	Role string `json:"role"`
	Text string `json:"text"`
}

type routerIngressRecord struct {
	SchemaVersion    int                 `json:"schema_version"`
	TSMS             int64               `json:"ts_ms"`
	TurnID           string              `json:"turn_id"`
	ConversationID   string              `json:"conversation_id"`
	SpaceID          string              `json:"space_id"`
	MachineID        string              `json:"machine_id"`
	Source           string              `json:"source"`
	IsMainChat       bool                `json:"is_main_chat"`
	Launcher         string              `json:"launcher"`
	Model            string              `json:"model"`
	TextSHA256Prefix string              `json:"text_sha256_prefix"`
	Text             string              `json:"text"`
	RecentTurns      []routerIngressTurn `json:"recent_turns"`
}

var (
	routerIngressStateMu           sync.Mutex
	routerIngressFileMu            sync.Mutex
	routerIngressSpoolSeq          atomic.Uint64
	routerIngressSpoolPathOverride string
	routerIngressSpoolAllowTestEnv bool
	routerIngressSpoolOnWrite      func()
	routerIngressSpoolClock        = time.Now

	routerIngressSeenSet   = map[string]struct{}{}
	routerIngressSeenOrder []string

	routerIngressRecentMap   = map[string][]routerIngressTurn{}
	routerIngressRecentOrder []string
)

// RouterShadowLogEnabled reports whether opt-in passive router ingress spooling
// is explicitly enabled via PERSONA_ROUTER_SHADOW_LOG=1 or true.
func RouterShadowLogEnabled() bool {
	env := strings.TrimSpace(os.Getenv(routerShadowLogEnv))
	return env == "1" || strings.EqualFold(env, "true")
}

func resolveRouterIngressSpoolPath() string {
	if !RouterShadowLogEnabled() {
		return ""
	}
	if routerIngressSpoolPathOverride != "" {
		return routerIngressSpoolPathOverride
	}
	if testing.Testing() && !routerIngressSpoolAllowTestEnv {
		return ""
	}
	base := strings.TrimSpace(os.Getenv("PERSONA_HOME"))
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return ""
		}
		base = filepath.Join(home, ".persona")
	}
	return filepath.Join(base, "telemetry", "router-ingress.jsonl")
}

func isPrivateRouterSpaceName(spaceID string) bool {
	s := strings.ToLower(strings.TrimSpace(spaceID))
	if s == "" {
		return false
	}
	return s == "health" || strings.Contains(s, "private")
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || s == "" {
		return ""
	}
	if len(s) <= maxRunes && utf8.ValidString(s) {
		return s
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "\uFFFD")
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i]
		}
		count++
	}
	return s
}

func textSHA256Prefix12(trimmed string) string {
	sum := sha256.Sum256([]byte(trimmed))
	return hex.EncodeToString(sum[:])[:12]
}

func routerIngressSourceFromPlatform(clientPlatform string) string {
	p := strings.ToLower(strings.TrimSpace(clientPlatform))
	if p == "web" || strings.HasPrefix(p, "web-") || strings.HasPrefix(p, "web/") {
		return "web"
	}
	return "app"
}

func routerIngressSourceFromChannelID(clientMsgID string) string {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(clientMsgID)), "feishu-") {
		return "feishu"
	}
	return "channel"
}

func routerIngressSourceFromOrigin(origin, originRef, clientPlatform string) string {
	switch strings.TrimSpace(origin) {
	case "channel":
		if strings.EqualFold(strings.TrimSpace(originRef), "feishu") {
			return "feishu"
		}
		return "channel"
	case "lark_agent":
		return "feishu"
	default:
		return routerIngressSourceFromPlatform(clientPlatform)
	}
}

func sanitizeRecentTurns(turns [][2]string) []routerIngressTurn {
	if len(turns) == 0 {
		return nil
	}
	out := make([]routerIngressTurn, 0, min(len(turns), routerIngressMaxRecent))
	for _, pair := range turns {
		role := strings.TrimSpace(pair[0])
		text := truncateRunes(strings.TrimSpace(pair[1]), routerIngressMaxTurnRunes)
		if text == "" {
			continue
		}
		if role == "" {
			role = "user"
		}
		out = append(out, routerIngressTurn{Role: role, Text: text})
	}
	if len(out) > routerIngressMaxRecent {
		out = out[len(out)-routerIngressMaxRecent:]
	}
	return out
}

func claimRouterIngressTurn(conversationID, turnID string, stableID bool, trimmedText string, explicitRecent [][2]string) ([]routerIngressTurn, bool) {
	routerIngressStateMu.Lock()
	defer routerIngressStateMu.Unlock()

	if stableID && turnID != "" {
		key := conversationID + "\x00" + turnID
		if _, exists := routerIngressSeenSet[key]; exists {
			return nil, false
		}
		if len(routerIngressSeenOrder) >= routerIngressSeenCap {
			evict := routerIngressSeenOrder[0]
			routerIngressSeenOrder = routerIngressSeenOrder[1:]
			delete(routerIngressSeenSet, evict)
		}
		routerIngressSeenSet[key] = struct{}{}
		routerIngressSeenOrder = append(routerIngressSeenOrder, key)
	}

	recent := sanitizeRecentTurns(explicitRecent)
	if recent == nil && conversationID != "" {
		if prev := routerIngressRecentMap[conversationID]; len(prev) > 0 {
			recent = append([]routerIngressTurn(nil), prev...)
		}
	}
	if recent == nil {
		recent = []routerIngressTurn{}
	}

	if conversationID != "" {
		entry := routerIngressTurn{
			Role: "user",
			Text: truncateRunes(trimmedText, routerIngressMaxTurnRunes),
		}
		if _, exists := routerIngressRecentMap[conversationID]; !exists {
			if len(routerIngressRecentOrder) >= routerIngressRecentConvCap {
				evict := routerIngressRecentOrder[0]
				routerIngressRecentOrder = routerIngressRecentOrder[1:]
				delete(routerIngressRecentMap, evict)
			}
			routerIngressRecentOrder = append(routerIngressRecentOrder, conversationID)
		}
		hist := append(routerIngressRecentMap[conversationID], entry)
		if len(hist) > routerIngressMaxRecent {
			hist = hist[len(hist)-routerIngressMaxRecent:]
		}
		routerIngressRecentMap[conversationID] = hist
	}

	return recent, true
}

func appendRouterIngressSpool(path string, rec routerIngressRecord) error {
	if path == "" {
		return nil
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	line = append(line, '\n')

	routerIngressFileMu.Lock()
	defer routerIngressFileMu.Unlock()

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if st, err := os.Stat(path); err == nil && st.Size() >= routerIngressSpoolMaxBytes {
		_ = os.Rename(path, path+".1")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(line)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

func resetRouterIngressSpoolForTest() {
	routerIngressStateMu.Lock()
	defer routerIngressStateMu.Unlock()
	routerIngressSeenSet = map[string]struct{}{}
	routerIngressSeenOrder = nil
	routerIngressRecentMap = map[string][]routerIngressTurn{}
	routerIngressRecentOrder = nil
}

// RecordRouterIngress appends an opt-in, non-blocking passive user-ingress observation
// to $PERSONA_HOME/telemetry/router-ingress.jsonl when PERSONA_ROUTER_SHADOW_LOG=1|true.
// Private/isolated spaces are unconditionally skipped.
func (s *Component) RecordRouterIngress(
	turnID, conversationID, spaceID, machineID, source string,
	isMainChat bool,
	launcher, model, rawText string,
	recentTurns [][2]string,
	spaceBlocked bool,
) {
	if !RouterShadowLogEnabled() || spaceBlocked || isPrivateRouterSpaceName(spaceID) {
		return
	}
	path := resolveRouterIngressSpoolPath()
	if path == "" {
		return
	}
	trimmed := strings.TrimSpace(rawText)
	if trimmed == "" {
		return
	}
	now := routerIngressSpoolClock().UTC()
	turnID = strings.TrimSpace(turnID)
	stableID := turnID != ""
	if !stableID {
		turnID = fmt.Sprintf("turn:%d:%d", now.UnixNano(), routerIngressSpoolSeq.Add(1))
	}
	conversationID = strings.TrimSpace(conversationID)
	recent, ok := claimRouterIngressTurn(conversationID, turnID, stableID, trimmed, recentTurns)
	if !ok {
		return
	}
	rec := routerIngressRecord{
		SchemaVersion:    routerIngressSchemaVersion,
		TSMS:             now.UnixMilli(),
		TurnID:           turnID,
		ConversationID:   conversationID,
		SpaceID:          strings.TrimSpace(spaceID),
		MachineID:        strings.TrimSpace(cmp.Or(s.host.Canonical(machineID), machineID)),
		Source:           strings.TrimSpace(source),
		IsMainChat:       isMainChat,
		Launcher:         strings.TrimSpace(launcher),
		Model:            strings.TrimSpace(model),
		TextSHA256Prefix: textSHA256Prefix12(trimmed),
		Text:             truncateRunes(trimmed, routerIngressMaxTextRunes),
		RecentTurns:      recent,
	}
	s.host.StartEventWrite(func() {
		_ = appendRouterIngressSpool(path, rec)
		if fn := routerIngressSpoolOnWrite; fn != nil {
			fn()
		}
	})
}

// RecordRouterIngressStart records an opt-in ingress observation for a newly started user conversation.
func (s *Component) RecordRouterIngressStart(p assistantwire.StartParams, sess proto.Session, rawText, spaceID string, spaceBlocked bool) {
	if !RouterShadowLogEnabled() || spaceBlocked || isPrivateRouterSpaceName(spaceID) {
		return
	}
	if p.Origin != "" && p.Origin != "user" && p.Origin != "channel" && p.Origin != "lark_agent" {
		return
	}
	turnID := strings.TrimSpace(cmp.Or(p.ClientMsgID, p.StartOpID.String()))
	if turnID == "" && sess.SessionID != "" {
		turnID = "start:" + sess.SessionID
	}
	machineID := cmp.Or(sess.MachineID, p.MachineID)
	launcher := cmp.Or(sess.Launcher, p.Launcher)
	model := cmp.Or(sess.Model, p.Model)
	source := routerIngressSourceFromOrigin(p.Origin, p.OriginRef, p.ClientPlatform)
	s.RecordRouterIngress(turnID, sess.SessionID, spaceID, machineID, source, p.Main, launcher, model, rawText, nil, spaceBlocked)
}

// RecordRouterIngressSend records an opt-in ingress observation for an authenticated owner send to an existing conversation.
// When sessKnown is false (session lookup failed), the observation is skipped fail-closed so hidden-directory privacy cannot be bypassed.
func (s *Component) RecordRouterIngressSend(ctx context.Context, p assistantwire.SendParams, clientMsgID, rawText string, params map[string]any, sess proto.Session, sessKnown bool, spaceID string, spaceBlocked bool) {
	if !RouterShadowLogEnabled() || !sessKnown || spaceBlocked || isPrivateRouterSpaceName(spaceID) {
		return
	}
	cfg := s.host.Settings(ctx)
	isMain := cfg.main != "" && cfg.main == p.SessionID && (cfg.mainRouteMachine == "" || s.host.SameMachine(cfg.mainRouteMachine, p.MachineID))
	launcher, _ := params["launcher"].(string)
	model, _ := params["model"].(string)
	launcher = cmp.Or(launcher, sess.Launcher)
	model = cmp.Or(model, sess.Model)
	source := routerIngressSourceFromPlatform(p.ClientPlatform)
	if p.ChannelOwner {
		source = routerIngressSourceFromChannelID(clientMsgID)
	}
	s.RecordRouterIngress(clientMsgID, p.SessionID, spaceID, p.MachineID, source, isMain, launcher, model, rawText, nil, spaceBlocked)
}
