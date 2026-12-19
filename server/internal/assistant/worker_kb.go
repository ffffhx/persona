package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

// Worker-scoped read-only knowledge base MCP tools.
//
// Coding agents / workers (!assistant on non-work, non-guest, non-room sessions) receive strictly
// read-only access to work knowledge entities (projects, topics, docs) via kb_list, kb_search, and
// kb_get. Private/personal kinds (chats, people, recordings, meetings, events), chat message
// archives, Moments posts, personal ExtraDirs, and all write operations (kb_update, kb_history_*)
// are explicitly refused or excluded.

var (
	workerKBToolNames = []string{"kb_list", "kb_search", "kb_get"}
	workerKBKinds     = []string{kb.KindProject, kb.KindTopic, kb.KindDoc}
)

func isWorkerKBTool(name string) bool {
	return slices.Contains(workerKBToolNames, name)
}

func isWorkerKBKind(kind string) bool {
	return slices.Contains(workerKBKinds, kind)
}

func workerKBKindAllowedPrefix(path string) bool {
	for _, k := range workerKBKinds {
		if strings.HasPrefix(path, k+"/") {
			return true
		}
	}
	return false
}

// workerKBTools returns the worker-scoped read-only MCP tool schemas for kb_list, kb_search, and kb_get.
// Unlike the assistant's full KB schemas, these restrict kind strictly to projects, topics, and docs,
// and omit chat message archive flags.
func workerKBTools() []proto.Tool {
	return []proto.Tool{
		{
			Name:        "kb_list",
			Description: "Read-only list of work knowledge-base entities ranked by importance, relevance, and recency. Scoped strictly to safe work kinds: projects, topics, and docs. Optional tag filter.",
			InputSchema: json.RawMessage(`{"type":"object","required":["kind"],"properties":{"kind":{"type":"string","enum":["projects","topics","docs"]},"tag":{"type":"string"},"limit":{"type":"integer","description":"default 30, max 200"}}}`),
		},
		{
			Name:        "kb_search",
			Description: "Read-only full-text search across work knowledge-base entities (projects, topics, and docs only; private chats, people, recordings, meetings, events, and message archives are excluded). All query words must match.",
			InputSchema: json.RawMessage(`{"type":"object","required":["query"],"properties":{"query":{"type":"string"},"kind":{"type":"string","enum":["projects","topics","docs"],"description":"optional: restrict search to one allowed kind (omitting searches projects, topics, and docs)"},"limit":{"type":"integer","description":"default 40, max 200"}}}`),
		},
		{
			Name:        "kb_get",
			Description: "Read-only view of one work knowledge-base entity (projects, topics, or docs): its work metadata (including project note/pinned constraints, goal, dirs, tags), compressed summary, and project timeline. Pass id from kb_list / kb_search (a project can also be looked up by name).",
			InputSchema: json.RawMessage(`{"type":"object","required":["kind","id"],"properties":{"kind":{"type":"string","enum":["projects","topics","docs"]},"id":{"type":"string"}}}`),
		},
	}
}

func workerKBKindError(kind string) error {
	return fmt.Errorf("kind %q is not allowed in worker read-only mode (allowed: projects, topics, docs)", kind)
}

// toolWorkerKB executes a worker-scoped read-only KB tool call with strict entity allowlist isolation.
func (s *Service) toolWorkerKB(ctx context.Context, name string, args json.RawMessage) proto.ToolResult {
	if !isWorkerKBTool(name) {
		return proto.TextResult("unknown tool "+name, true)
	}
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	out, err := s.runWorkerKB(ctx, name, args)
	if err != nil {
		return proto.TextResult(err.Error(), true)
	}
	return proto.TextResult(out, false)
}

func (s *Service) runWorkerKB(ctx context.Context, name string, args json.RawMessage) (string, error) {
	e, err := s.kbGet(ctx)
	if err != nil {
		return "", err
	}
	switch name {
	case "kb_list":
		var a struct {
			Kind  string `json:"kind"`
			Tag   string `json:"tag"`
			Limit int    `json:"limit"`
		}
		if err := json.Unmarshal(args, &a); err != nil {
			return "", err
		}
		if !isWorkerKBKind(a.Kind) {
			return "", workerKBKindError(a.Kind)
		}
		if a.Limit <= 0 {
			a.Limit = 30
		}
		limit := min(a.Limit, 200)
		items := e.List(a.Kind, a.Tag)
		if len(items) > limit {
			items = items[:limit]
		}
		if len(items) == 0 {
			return i18n.T(s.lang(ctx), "assistant-kb_tools.list_empty"), nil
		}
		return formatKBListItems(items), nil

	case "kb_search":
		var a struct {
			Query string `json:"query"`
			Kind  string `json:"kind"`
			Limit int    `json:"limit"`
		}
		if err := json.Unmarshal(args, &a); err != nil {
			return "", err
		}
		if a.Limit <= 0 {
			a.Limit = 40
		}
		limit := min(a.Limit, 200)
		var hits []kb.Hit
		switch {
		case a.Kind == "":
			for _, k := range workerKBKinds {
				if len(hits) >= limit {
					break
				}
				hits = append(hits, e.SearchKind(a.Query, k, false, limit-len(hits), profileSkip(ctx)...)...)
			}
		case isWorkerKBKind(a.Kind):
			hits = e.SearchKind(a.Query, a.Kind, false, limit, profileSkip(ctx)...)
		default:
			return "", workerKBKindError(a.Kind)
		}
		filtered := sanitizeWorkerKBSearchHits(e, a.Query, hits, limit)
		if len(filtered) == 0 {
			l := s.lang(ctx)
			if strings.TrimSpace(a.Query) == "" {
				return i18n.T(l, "assistant-kb_tools.search_empty_no_query"), nil
			}
			return i18n.T(l, "assistant-kb_tools.search_empty", i18n.Args{"query": a.Query}), nil
		}
		var b strings.Builder
		for _, hit := range filtered {
			fmt.Fprintf(&b, "%s: %s\n", hit.Path, hit.Line)
		}
		return b.String(), nil

	case "kb_get":
		var a struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		}
		if err := json.Unmarshal(args, &a); err != nil {
			return "", err
		}
		if !isWorkerKBKind(a.Kind) {
			return "", workerKBKindError(a.Kind)
		}
		id := a.ID
		if a.Kind == kb.KindProject {
			if p := e.FindProject(id); p != nil {
				id = p.Slug
			}
		}
		d, err := e.Get(a.Kind, id, 0)
		if err != nil {
			return "", fmt.Errorf("%s/%s: %w", a.Kind, a.ID, err)
		}
		meta := sanitizeWorkerKBMeta(a.Kind, []byte(d.Meta))
		var indented bytes.Buffer
		if json.Valid(meta) && json.Indent(&indented, bytes.TrimSpace(meta), "", "  ") == nil {
			meta = append(indented.Bytes(), '\n')
		}
		relPath := a.Kind + "/" + d.ID
		var b strings.Builder
		fmt.Fprintf(&b, "Entity: %s\n\nmeta.json:\n%s\n", relPath, meta)
		if d.Summary != "" {
			fmt.Fprintf(&b, "\nsummary.md:\n%s\n", d.Summary)
		}
		if len(d.Log) > 0 {
			fmt.Fprintf(&b, "\nlog.md (latest):\n%s\n", strings.Join(d.Log, "\n"))
		}
		return fitKBGet(b.String(), relPath), nil
	}
	return "", fmt.Errorf("unknown tool %s", name)
}

// sanitizeWorkerKBSearchHits keeps only hits under allowed work kinds and re-matches JSON metadata
// files against their sanitized representation so stripped fields (chats, people, moments, where,
// non-doc items) can never leak through kb_search lines.
func sanitizeWorkerKBSearchHits(e *kb.Engine, query string, hits []kb.Hit, limit int) []kb.Hit {
	words := strings.Fields(strings.ToLower(query))
	matchLine := func(line string) bool {
		if len(words) == 0 {
			return false
		}
		low := strings.ToLower(line)
		for _, w := range words {
			if !strings.Contains(low, w) {
				return false
			}
		}
		return true
	}
	var out []kb.Hit
	seenMeta := map[string]bool{}
	for _, hit := range hits {
		if len(out) >= limit {
			break
		}
		if !workerKBKindAllowedPrefix(hit.Path) {
			continue
		}
		kind, id, isMeta := workerKBMetaPath(hit.Path)
		if !isMeta {
			out = append(out, hit)
			continue
		}
		if seenMeta[hit.Path] {
			continue
		}
		seenMeta[hit.Path] = true
		d, err := e.Get(kind, id, 0)
		if err != nil {
			continue
		}
		clean := sanitizeWorkerKBMeta(kind, []byte(d.Meta))
		var indented bytes.Buffer
		if json.Valid(clean) && json.Indent(&indented, bytes.TrimSpace(clean), "", "  ") == nil {
			clean = indented.Bytes()
		}
		for _, line := range strings.Split(string(clean), "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed != "" && matchLine(trimmed) {
				out = append(out, kb.Hit{Path: hit.Path, Line: trimmed})
				if len(out) >= limit {
					break
				}
			}
		}
	}
	return out
}

func workerKBMetaPath(rel string) (kind, id string, ok bool) {
	parts := strings.Split(rel, "/")
	if len(parts) == 3 && (parts[0] == kb.KindProject || parts[0] == kb.KindTopic) && parts[2] == "meta.json" {
		return parts[0], parts[1], true
	}
	if len(parts) == 2 && parts[0] == kb.KindDoc && strings.HasSuffix(parts[1], ".json") {
		return kb.KindDoc, strings.TrimSuffix(parts[1], ".json"), true
	}
	return "", "", false
}

// sanitizeWorkerKBMeta strips private/sensitive cross-references (chats, people, moments,
// non-doc items, excluded link records, chat origin handles) from a project/topic/doc meta.json
// before handing it to a coding agent worker.
func sanitizeWorkerKBMeta(kind string, raw []byte) []byte {
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return raw
	}
	delete(obj, "chats")
	delete(obj, "people")
	delete(obj, "moments")
	delete(obj, "excluded")
	delete(obj, "merge")
	if kind == kb.KindDoc {
		if where, ok := obj["where"].(string); ok && strings.TrimSpace(where) != "" {
			delete(obj, "where")
		}
	}
	if rawItems, ok := obj["items"].([]any); ok {
		kept := make([]any, 0, len(rawItems))
		for _, item := range rawItems {
			if s, ok := item.(string); ok && strings.HasPrefix(s, kb.KindDoc+"/") {
				kept = append(kept, s)
			}
		}
		if len(kept) == 0 {
			delete(obj, "items")
		} else {
			obj["items"] = kept
		}
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return out
}
