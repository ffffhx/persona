package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/feed"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	errDraftNotFound        = errors.New("task reply card not found")
	errDraftNotOutgoing     = errors.New("feed card is not a standalone outgoing draft")
	errDraftToolUnavailable = errors.New("outgoing draft send tool is unavailable")
	errDraftTextRequired    = i18n.ErrEnglish("inbox-errors.text_required")
	errDraftStale           = i18n.ErrEnglish("assistant-tasks.draft_changed")
	errDraftDismissed       = i18n.ErrEnglish("assistant-tasks.draft_dismissed")
)

// cardDismissalID belongs to this card, never to every future draft for its inbox ref.
func cardDismissalID(it FeedItem) string { return feed.CardDismissalID(it) }

func cardChangedAt(it FeedItem) *time.Time { return feed.CardChangedAt(it) }

func (s *Service) draftDecisionRoutes() {
	for _, undo := range []bool{false, true} {
		action := "dismiss"
		if undo {
			action = "undo-dismiss"
		}
		s.handle("POST /api/v1/assistant/feed/{id}/"+action, func(w http.ResponseWriter, r *http.Request) {
			if !fullRole(r) {
				apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot modify drafts"))
				return
			}
			var in struct {
				Draft       *string `json:"draft"`
				DismissalID string  `json:"dismissal_id"`
			}
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
				apierr.Write(w, http.StatusBadRequest, err)
				return
			}
			if !undo && in.Draft == nil || undo && in.DismissalID == "" {
				apierr.Write(w, http.StatusBadRequest, errors.New("draft or dismissal_id is required"))
				return
			}
			if undo {
				in.Draft = nil
			} else {
				in.DismissalID = ""
			}
			item, err := s.decideDraft(r.Context(), r.PathValue("id"), in.Draft, in.DismissalID)
			switch {
			case errors.Is(err, errDraftNotFound), errors.Is(err, db.ErrTodoNotFound):
				apierr.Write(w, http.StatusNotFound, err)
			case errors.Is(err, errDraftStale):
				apierr.WriteBody(w, http.StatusConflict, feed.StaleDraftConflictBody(i18n.T(i18n.OfWriter(w), "assistant-tasks.draft_changed"), item))
			case err != nil:
				apierr.Write(w, http.StatusServiceUnavailable, err)
			default:
				out := map[string]any{"item": item}
				if !undo {
					out["dismissal_id"] = cardDismissalID(item)
				}
				apierr.WriteJSON(w, out)
			}
		})
	}
	s.handle("POST /api/v1/assistant/feed/{id}/send", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot send drafts"))
			return
		}
		var in struct {
			Text string `json:"text"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		text := strings.TrimSpace(in.Text)
		if p := draftPlaceholder(text); p != "" {
			apierr.Write(w, http.StatusBadRequest, fmt.Errorf("draft still contains placeholder %s", p))
			return
		}
		item, already, err := s.sendOutgoingDraft(r.Context(), r.PathValue("id"), text)
		switch {
		case errors.Is(err, errDraftNotFound):
			apierr.Write(w, http.StatusNotFound, err)
		case errors.Is(err, errDraftNotOutgoing), errors.Is(err, errDraftImageInvalid), errors.Is(err, errDraftFileInvalid), errors.Is(err, errDraftTextRequired):
			apierr.Write(w, http.StatusBadRequest, err)
		case errors.Is(err, errDraftDismissed):
			apierr.WriteBody(w, http.StatusConflict, map[string]any{"code": "task_draft_dismissed", "error": i18n.T(i18n.OfWriter(w), "assistant-tasks.draft_dismissed"), "retryable": false, "delivered": "none"})
		case errors.Is(err, errDraftStale):
			apierr.WriteBody(w, http.StatusConflict, map[string]any{"code": "task_draft_stale", "error": i18n.T(i18n.OfWriter(w), "assistant-tasks.draft_changed")})
		case errors.Is(err, errDraftToolUnavailable):
			apierr.Write(w, http.StatusServiceUnavailable, err)
		case err != nil:
			apierr.WriteCode(w, http.StatusBadGateway, "outgoing_draft_send_failed", err)
		default:
			apierr.WriteJSON(w, map[string]any{"item": item, "already": already})
		}
	})
	s.draftMediaRoutes()
}

// decideDraft records only the user's decision on this immutable draft version.
// It neither files the inbox item nor sends, stops, closes or completes its task.
func (s *Service) decideDraft(ctx context.Context, id string, draft *string, undoID string) (FeedItem, error) {
	s.inbox.cardSends.acquire(id) // the same lock as Send: a dismissed card cannot send from a stale page
	defer s.inbox.cardSends.release(id)
	for range 2 { // another manager may have committed the same decision first
		card, err := s.feedItem(ctx, id)
		if err != nil {
			return FeedItem{}, err
		}
		if card == nil || card.Kind != feedMessage {
			return FeedItem{}, errDraftNotFound
		}
		var b MessageCard
		if err := json.Unmarshal(card.Body, &b); err != nil {
			return FeedItem{}, err
		}
		if b.TodoID == "" {
			if !b.IsOutgoing() {
				return FeedItem{}, errDraftNotFound
			}
			return s.decideStandaloneDraft(ctx, *card, b, draft, undoID)
		}
		if err := s.inboxReady(ctx); err != nil {
			return FeedItem{}, err
		}
		projected := feed.PresentMessageCards(ctx, []FeedItem{*card}, s.inboxCardDoneAt)[0]
		if draft != nil && *draft != b.Draft {
			return projected, errDraftStale
		}
		if feed.CardClosed(projected) {
			return projected, errDraftStale
		}
		s.inbox.Hold()
		messageVersion := ""
		if it := s.inbox.Held().Items()[card.Ref]; it != nil {
			messageVersion = it.Last
		}
		s.inbox.Release()
		var body map[string]json.RawMessage
		if err := json.Unmarshal(card.Body, &body); err != nil {
			return FeedItem{}, err
		}
		active := cardDismissalID(*card)
		if undoID == "" && active != "" {
			return *card, nil
		}
		if undoID != "" && active != undoID {
			return projected, errDraftStale
		}
		at := decisionNow()
		todo, ok, err := s.todo(ctx, b.TodoID)
		if err != nil {
			return FeedItem{}, err
		}
		if !ok {
			return FeedItem{}, db.ErrTodoNotFound
		}
		// The immutable card's generation, not current Agent activity, is what
		// the user is declining. Only legacy cards need a baseline established.
		if undoID == "" && b.ProgressVersion == "" {
			body["progress_version"], _ = json.Marshal(s.draftProgressVersion(ctx, todo))
		}
		if undoID == "" && b.MessageVersion == "" && messageVersion != "" {
			body["message_version"], _ = json.Marshal(messageVersion)
		}
		decision := db.TodoDecisionRow{ID: "dec_" + randomHex(8), TodoID: b.TodoID, Source: db.DecisionCard,
			SourceSession: card.Conversation, SourceMessage: "draft:" + id + ":" + randomHex(8), CreatedAt: at,
			Question: i18n.T(s.lang(ctx), "assistant-tasks.draft_decision_question"), Reason: decisionText(b.Draft)}
		if undoID == "" {
			body["dismissal_id"], _ = json.Marshal(decision.ID)
			body["dismissed_at"], _ = json.Marshal(at)
			decision.Choice = i18n.T(s.lang(ctx), "assistant-tasks.draft_decision_ignore")
		} else {
			delete(body, "dismissal_id")
			delete(body, "dismissed_at")
			decision.SupersedesID = undoID
			decision.Choice = i18n.T(s.lang(ctx), "assistant-tasks.draft_decision_undo")
			// Postgres compares decision timestamps at microsecond precision.
			if changed := cardChangedAt(*card); changed != nil && !at.After(*changed) {
				at = changed.Add(time.Microsecond)
				decision.CreatedAt = at
			}
		}
		body["dismissal_updated_at"], _ = json.Marshal(at)
		raw, _ := json.Marshal(body)
		changed, err := s.applyDraftDecision(ctx, *card, raw, decision, at)
		if err != nil {
			return FeedItem{}, err
		}
		if !changed {
			continue
		}
		card.Body = raw
		s.broadcastFeedItem(ctx, card.Conversation, *card)
		s.decisionsChanged(ctx, b.TodoID, at)
		return *card, nil
	}
	if latest, err := s.feedItem(ctx, id); err == nil && latest != nil && latest.Kind == feedMessage {
		return feed.PresentMessageCards(ctx, []FeedItem{*latest}, s.inboxCardDoneAt)[0], errDraftStale
	}
	return FeedItem{}, errDraftStale
}

// feedDecisionStore is optional for older test stores; a configured store lacking
// atomic audit support fails closed rather than acknowledging an unrecorded choice.
type feedDecisionStore interface {
	ApplyFeedDecision(context.Context, db.FeedRow, json.RawMessage, db.TodoDecisionRow, time.Time) (bool, error)
}

func (s *Service) applyDraftDecision(ctx context.Context, before FeedItem, body json.RawMessage, decision db.TodoDecisionRow, at time.Time) (bool, error) {
	if st := s.store(); st != nil {
		ds, ok := st.(feedDecisionStore)
		if !ok {
			return false, errNoDecisionStore
		}
		return ds.ApplyFeedDecision(ctx, db.FeedRow{ID: before.ID, Conversation: before.Conversation, At: before.At,
			Kind: before.Kind, Ref: before.Ref, Body: before.Body}, body, decision, at)
	}
	// Store-less unit tests use the same compare-and-replace rule. Only Undo
	// requires the latest card; dismissing an older card cannot change a new one.
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	if decision.SupersedesID != "" {
		for _, it := range s.tasks.feed[before.Conversation] {
			if it.Kind == feedMessage && it.Ref == before.Ref && (it.At.After(before.At) || it.At.Equal(before.At) && it.ID > before.ID) {
				return false, nil
			}
		}
	}
	for i, it := range s.tasks.feed[before.Conversation] {
		if it.ID == before.ID && string(it.Body) == string(before.Body) {
			it.Body = body
			s.tasks.feed[before.Conversation][i] = it
			return true, nil
		}
	}
	return false, nil
}

// feedBodyStore is optional for older test stores; a configured store lacking atomic body replacement fails closed.
type feedBodyStore interface {
	ReplaceFeedBody(context.Context, db.FeedRow, json.RawMessage, time.Time) (bool, error)
}

func (s *Service) applyStandaloneDraftBody(ctx context.Context, before FeedItem, body json.RawMessage, at time.Time) (bool, error) {
	if st := s.store(); st != nil {
		bs, ok := st.(feedBodyStore)
		if !ok {
			return false, errNoDecisionStore
		}
		return bs.ReplaceFeedBody(ctx, db.FeedRow{ID: before.ID, Conversation: before.Conversation, At: before.At,
			Kind: before.Kind, Ref: before.Ref, Body: before.Body}, body, at)
	}
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	for i, it := range s.tasks.feed[before.Conversation] {
		if it.ID == before.ID && string(it.Body) == string(before.Body) {
			it.Body = body
			s.tasks.feed[before.Conversation][i] = it
			return true, nil
		}
	}
	return false, nil
}

// decideStandaloneDraft handles dismiss / undo-dismiss for a standalone outgoing message draft (no linked TodoID).
// Caller holds cardSends lock for card.ID.
func (s *Service) decideStandaloneDraft(ctx context.Context, card FeedItem, b MessageCard, draft *string, undoID string) (FeedItem, error) {
	if draft != nil && *draft != b.Draft {
		return FeedItem{}, errDraftStale
	}
	if cardSentAt(card) != nil {
		return FeedItem{}, errDraftStale
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(card.Body, &body); err != nil {
		return FeedItem{}, err
	}
	active := cardDismissalID(card)
	if undoID == "" && active != "" {
		return card, nil
	}
	if undoID != "" && (active != undoID || cardWithdrawnAt(card) != nil) {
		return FeedItem{}, errDraftStale
	}
	at := decisionNow()
	if undoID == "" {
		body["dismissal_id"], _ = json.Marshal("dec_" + randomHex(8))
		body["dismissed_at"], _ = json.Marshal(at)
	} else {
		delete(body, "dismissal_id")
		delete(body, "dismissed_at")
		if changed := cardChangedAt(card); changed != nil && !at.After(*changed) {
			at = changed.Add(time.Microsecond)
		}
	}
	body["dismissal_updated_at"], _ = json.Marshal(at)
	raw, _ := json.Marshal(body)
	changed, err := s.applyStandaloneDraftBody(ctx, card, raw, at)
	if err != nil {
		return FeedItem{}, err
	}
	if !changed {
		return FeedItem{}, errDraftStale
	}
	card.Body = raw
	s.broadcastFeedItem(ctx, card.Conversation, card)
	return card, nil
}

func isLarkGroupSendTool(toolName string) bool {
	return toolName == "larkx_send" || toolName == "lark_send"
}

func isLarkDMSendTool(toolName string) bool {
	return toolName == "larkx_send_dm" || toolName == "lark_send_dm"
}

func isLarkSendTool(toolName string) bool {
	return isLarkGroupSendTool(toolName) || isLarkDMSendTool(toolName)
}

func alternateLarkTool(toolName string) string {
	switch toolName {
	case "larkx_send":
		return "lark_send"
	case "lark_send":
		return "larkx_send"
	case "larkx_send_dm":
		return "lark_send_dm"
	case "lark_send_dm":
		return "larkx_send_dm"
	default:
		return ""
	}
}

func (s *Service) resolveOutgoingLarkTool(preferred string) string {
	if s.ext == nil {
		return preferred
	}
	if s.ext.ConnectorTool(preferred) {
		return preferred
	}
	if alt := alternateLarkTool(preferred); alt != "" && s.ext.ConnectorTool(alt) {
		return alt
	}
	return preferred
}

// sendOutgoingDraft dispatches a standalone outgoing draft card after explicit user confirmation on POST
// /api/v1/assistant/feed/{id}/send. It shares cardSends with dismiss so send and discard can never race.
func (s *Service) sendOutgoingDraft(ctx context.Context, id, text string) (FeedItem, bool, error) {
	s.inbox.cardSends.acquire(id)
	defer s.inbox.cardSends.release(id)
	card, err := s.feedItem(ctx, id)
	if err != nil {
		return FeedItem{}, false, err
	}
	if card == nil || card.Kind != feedMessage {
		return FeedItem{}, false, errDraftNotFound
	}
	var b MessageCard
	if err := json.Unmarshal(card.Body, &b); err != nil {
		return FeedItem{}, false, err
	}
	if !b.IsOutgoing() {
		return FeedItem{}, false, errDraftNotOutgoing
	}
	if cardDismissalID(*card) != "" {
		return FeedItem{}, false, errDraftDismissed
	}
	if cardSentAt(*card) != nil {
		return *card, true, nil
	}
	toolName := outgoingDraftTool(b)
	if isLarkSendTool(toolName) {
		toolName = s.resolveOutgoingLarkTool(toolName)
	}
	imageEntries, err := outgoingImageEntries(b)
	if err != nil {
		return FeedItem{}, false, err
	}
	fileEntries, err := outgoingFileEntries(b)
	if err != nil {
		return FeedItem{}, false, err
	}
	allowEmptyText := (len(imageEntries) > 0 || len(fileEntries) > 0) && isLarkSendTool(toolName)
	if text == "" && !allowEmptyText {
		return FeedItem{}, false, errDraftTextRequired
	}
	imagePaths := make([]string, 0, len(imageEntries))
	for _, img := range imageEntries {
		if _, _, _, _, _, _, err := validateLocalDraftImageWithDigest(img.Path, img.SHA256); err != nil {
			return FeedItem{}, false, err
		}
		imagePaths = append(imagePaths, img.Path)
	}
	filePaths := make([]string, 0, len(fileEntries))
	for _, f := range fileEntries {
		if _, _, _, _, _, err := verifyLocalDraftFile(f.Path, f.SHA256); err != nil {
			return FeedItem{}, false, err
		}
		filePaths = append(filePaths, f.Path)
	}
	payloads, err := outgoingToolPayloadsWithFilesForTool(b, toolName, text, imagePaths, filePaths)
	if err != nil {
		return FeedItem{}, false, err
	}
	sent := false
	if s.connRun != nil && toolName != "" {
		activeTool := toolName
		for idx, argsJSON := range payloads {
			res, ok := s.connRun.RunConnectorAction(ctx, activeTool, argsJSON)
			if !ok && idx == 0 {
				if alt := alternateLarkTool(activeTool); alt != "" {
					if altRes, altOK := s.connRun.RunConnectorAction(ctx, alt, argsJSON); altOK {
						activeTool = alt
						res, ok = altRes, true
					}
				}
			}
			if !ok {
				if idx > 0 {
					return FeedItem{}, false, fmt.Errorf("sent %d of %d messages before %w: %s", idx, len(payloads), errDraftToolUnavailable, activeTool)
				}
				break
			}
			if res.IsError {
				if idx > 0 {
					return FeedItem{}, false, fmt.Errorf("sent %d of %d messages; next attachment failed: %s", idx, len(payloads), toolResultText(res))
				}
				return FeedItem{}, false, errors.New(toolResultText(res))
			}
			sent = true
		}
	}
	if !sent && len(imagePaths) == 0 && len(filePaths) == 0 && b.ChatID != "" && b.Source != "" {
		if _, err := s.connectorReply(ctx, b.Source, connector.InboxReply{Thread: "chat:" + b.ChatID, Text: text}, "draft:"+card.ID); err == nil {
			sent = true
		} else if strings.EqualFold(b.Source, "larkx") {
			if _, lerr := s.connectorReply(ctx, "lark", connector.InboxReply{Thread: "chat:" + b.ChatID, Text: text}, "draft:"+card.ID); lerr == nil {
				sent = true
			} else if toolName == "" {
				return FeedItem{}, false, err
			}
		} else if toolName == "" {
			return FeedItem{}, false, err
		}
	}
	if !sent {
		return FeedItem{}, false, fmt.Errorf("%w: %s", errDraftToolUnavailable, toolName)
	}
	now := decisionNow()
	var body map[string]json.RawMessage
	if err := json.Unmarshal(card.Body, &body); err != nil {
		body = map[string]json.RawMessage{}
	}
	body["sent_at"], _ = json.Marshal(now)
	body["sent"], _ = json.Marshal(text)
	raw, _ := json.Marshal(body)
	if changed, err := s.applyStandaloneDraftBody(ctx, *card, raw, now); err != nil || !changed {
		s.logf("outgoing draft %s: sent externally but failed to persist sent_at (changed=%v, err=%v)", card.ID, changed, err)
	}
	card.Body = raw
	s.broadcastFeedItem(ctx, card.Conversation, *card)
	return *card, false, nil
}

func outgoingDraftTool(b MessageCard) string {
	if t := strings.TrimSpace(b.Tool); t != "" {
		return t
	}
	switch strings.ToLower(strings.TrimSpace(b.Source)) {
	case "", "larkx", "lark", "feishu":
		if strings.TrimSpace(b.ChatID) != "" {
			return "larkx_send"
		}
	}
	return ""
}

func filterDraftMentions(originalDraft, finalText string, mentions []assistantwire.MessageMention) []assistantwire.MessageMention {
	if len(mentions) == 0 {
		return nil
	}
	var out []assistantwire.MessageMention
	for _, m := range mentions {
		if m.ID == "" && m.Name == "" {
			continue
		}
		// If the user explicitly deleted "@Name" while editing the draft text, drop that mention too.
		if m.Name != "" && strings.Contains(originalDraft, "@"+m.Name) && !strings.Contains(finalText, "@"+m.Name) {
			continue
		}
		out = append(out, m)
	}
	return out
}

func outgoingImageEntries(b MessageCard) ([]assistantwire.MessageImage, error) {
	var out []assistantwire.MessageImage
	seen := map[string]bool{}
	add := func(img assistantwire.MessageImage) {
		p := strings.TrimSpace(img.Path)
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		img.Path = p
		out = append(out, img)
	}
	for _, img := range b.Images {
		add(img)
	}
	if len(out) == 0 && strings.TrimSpace(b.Image) != "" {
		add(assistantwire.MessageImage{Path: b.Image})
	}
	if len(out) == 0 && len(b.ToolArgs) > 0 && string(b.ToolArgs) != "null" {
		var payload map[string]any
		if err := json.Unmarshal(b.ToolArgs, &payload); err != nil {
			return nil, fmt.Errorf("invalid draft tool_args: %w", err)
		}
		if img, _ := payload["image"].(string); strings.TrimSpace(img) != "" {
			add(assistantwire.MessageImage{Path: img})
		}
	}
	return out, nil
}

func outgoingFileEntries(b MessageCard) ([]assistantwire.MessageFile, error) {
	var out []assistantwire.MessageFile
	seen := map[string]bool{}
	add := func(f assistantwire.MessageFile) {
		p := strings.TrimSpace(f.Path)
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		f.Path = p
		out = append(out, f)
	}
	for _, f := range b.Files {
		add(f)
	}
	if len(out) == 0 && strings.TrimSpace(b.File) != "" {
		add(assistantwire.MessageFile{Path: b.File})
	}
	if len(out) == 0 && len(b.ToolArgs) > 0 && string(b.ToolArgs) != "null" {
		var payload map[string]any
		if err := json.Unmarshal(b.ToolArgs, &payload); err != nil {
			return nil, fmt.Errorf("invalid draft tool_args: %w", err)
		}
		if fp, _ := payload["file"].(string); strings.TrimSpace(fp) != "" {
			add(assistantwire.MessageFile{Path: fp})
		}
	}
	return out, nil
}

func outgoingImagePaths(b MessageCard) ([]string, error) {
	entries, err := outgoingImageEntries(b)
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(entries))
	for _, e := range entries {
		paths = append(paths, e.Path)
	}
	return paths, nil
}

func outgoingToolPayloads(b MessageCard, text string, imagePaths []string) ([]json.RawMessage, error) {
	return outgoingToolPayloadsWithFilesForTool(b, outgoingDraftTool(b), text, imagePaths, nil)
}

func outgoingToolPayloadsForTool(b MessageCard, toolName, text string, imagePaths []string) ([]json.RawMessage, error) {
	return outgoingToolPayloadsWithFilesForTool(b, toolName, text, imagePaths, nil)
}

// outgoingToolPayloadsWithFilesForTool builds the ordered connector payloads:
// 1) text + mentions (+ first image if any), 2) remaining images, 3) staged files/videos via "file".
// For Lark send tools, text and files are sent as clean separate messages when no images are attached so
// Feishu file messages never drop or conflict with text/@mentions; reply_to is preserved on every group call.
func outgoingToolPayloadsWithFilesForTool(b MessageCard, toolName, text string, imagePaths, filePaths []string) ([]json.RawMessage, error) {
	if !isLarkSendTool(toolName) {
		img := ""
		if len(imagePaths) > 0 {
			img = imagePaths[0]
		}
		fp := ""
		if len(filePaths) > 0 {
			fp = filePaths[0]
		}
		one, err := outgoingToolArgsWithAttachmentForTool(b, toolName, text, img, fp, true)
		if err != nil {
			return nil, err
		}
		return []json.RawMessage{one}, nil
	}
	if len(imagePaths) == 0 && len(filePaths) == 0 {
		one, err := outgoingToolArgsWithAttachmentForTool(b, toolName, text, "", "", true)
		if err != nil {
			return nil, err
		}
		return []json.RawMessage{one}, nil
	}
	out := make([]json.RawMessage, 0, len(imagePaths)+len(filePaths)+1)
	if len(imagePaths) > 0 {
		for i, img := range imagePaths {
			partText := ""
			if i == 0 {
				partText = text
			}
			raw, err := outgoingToolArgsWithAttachmentForTool(b, toolName, partText, img, "", i == 0)
			if err != nil {
				return nil, err
			}
			out = append(out, raw)
		}
	} else if text != "" {
		raw, err := outgoingToolArgsWithAttachmentForTool(b, toolName, text, "", "", true)
		if err != nil {
			return nil, err
		}
		out = append(out, raw)
	}
	for _, fp := range filePaths {
		raw, err := outgoingToolArgsWithAttachmentForTool(b, toolName, "", "", fp, false)
		if err != nil {
			return nil, err
		}
		out = append(out, raw)
	}
	return out, nil
}

func outgoingToolArgs(b MessageCard, text string) (json.RawMessage, error) {
	imgs, err := outgoingImagePaths(b)
	if err != nil {
		return nil, err
	}
	files, err := outgoingFileEntries(b)
	if err != nil {
		return nil, err
	}
	img := ""
	if len(imgs) > 0 {
		img = imgs[0]
	}
	fp := ""
	if len(files) > 0 && img == "" {
		fp = files[0].Path
	}
	return outgoingToolArgsWithAttachmentForTool(b, outgoingDraftTool(b), text, img, fp, true)
}

func outgoingToolArgsWithAttachmentForTool(b MessageCard, toolName, text, imagePath, filePath string, includeTextAndMentions bool) (json.RawMessage, error) {
	payload := map[string]any{}
	if len(b.ToolArgs) > 0 && string(b.ToolArgs) != "null" {
		if err := json.Unmarshal(b.ToolArgs, &payload); err != nil {
			return nil, fmt.Errorf("invalid draft tool_args: %w", err)
		}
	}
	chatID := strings.TrimSpace(b.ChatID)
	replyTo := strings.TrimSpace(b.ReplyTo)
	switch {
	case isLarkGroupSendTool(toolName):
		if includeTextAndMentions && text != "" {
			payload["text"] = text
		} else {
			delete(payload, "text")
		}
		if chatID != "" {
			payload["chat"] = chatID
		} else if existing, _ := payload["chat"].(string); strings.TrimSpace(existing) == "" {
			if legacy, _ := payload["chat_id"].(string); strings.TrimSpace(legacy) != "" {
				payload["chat"] = strings.TrimSpace(legacy)
			}
		}
		delete(payload, "chat_id")
		if replyTo != "" {
			payload["reply_to"] = replyTo
		}
		if imagePath != "" {
			payload["image"] = imagePath
		} else {
			delete(payload, "image")
		}
		if filePath != "" {
			payload["file"] = filePath
		} else {
			delete(payload, "file")
		}
		if includeTextAndMentions && len(b.Mentions) > 0 {
			mentions := filterDraftMentions(b.Draft, text, b.Mentions)
			ms := make([]map[string]string, 0, len(mentions))
			for _, m := range mentions {
				id := strings.TrimSpace(m.ID)
				name := strings.TrimSpace(m.Name)
				// larkx_send / lark_send require both numeric id and exact display name, and require @name in text.
				if id == "" || name == "" || !strings.Contains(text, "@"+name) {
					continue
				}
				ms = append(ms, map[string]string{
					"id":   id,
					"name": name,
				})
			}
			if len(ms) > 0 {
				payload["mentions"] = ms
			} else {
				delete(payload, "mentions")
			}
		} else {
			delete(payload, "mentions")
		}
	case isLarkDMSendTool(toolName):
		if includeTextAndMentions && text != "" {
			payload["text"] = text
		} else {
			delete(payload, "text")
		}
		if chatID != "" {
			payload["user"] = chatID
		} else if existing, _ := payload["user"].(string); strings.TrimSpace(existing) == "" {
			if legacy, _ := payload["chat_id"].(string); strings.TrimSpace(legacy) != "" {
				payload["user"] = strings.TrimSpace(legacy)
			} else if legacyChat, _ := payload["chat"].(string); strings.TrimSpace(legacyChat) != "" {
				payload["user"] = strings.TrimSpace(legacyChat)
			}
		}
		if imagePath != "" {
			payload["image"] = imagePath
		} else {
			delete(payload, "image")
		}
		if filePath != "" {
			payload["file"] = filePath
		} else {
			delete(payload, "file")
		}
		delete(payload, "chat_id")
		delete(payload, "chat")
		delete(payload, "reply_to")
		delete(payload, "mentions")
	case toolName == "mail_send":
		payload["text"] = text
		if replyTo != "" {
			if existing, _ := payload["in_reply_to"].(string); strings.TrimSpace(existing) == "" {
				payload["in_reply_to"] = replyTo
			}
		}
	case toolName == "github_comment" || toolName == "github_review":
		payload["body"] = text
	default:
		payload["text"] = text
		if chatID != "" {
			payload["chat_id"] = chatID
		}
		if replyTo != "" {
			payload["reply_to"] = replyTo
		}
		if imagePath != "" {
			payload["image"] = imagePath
		} else {
			delete(payload, "image")
		}
		if filePath != "" {
			payload["file"] = filePath
		} else {
			delete(payload, "file")
		}
		if mentions := filterDraftMentions(b.Draft, text, b.Mentions); len(mentions) > 0 {
			ms := make([]map[string]string, 0, len(mentions))
			for _, m := range mentions {
				entry := map[string]string{}
				if m.ID != "" {
					entry["id"] = m.ID
				}
				if m.Name != "" {
					entry["name"] = m.Name
				}
				if len(entry) > 0 {
					ms = append(ms, entry)
				}
			}
			if len(ms) > 0 {
				payload["mentions"] = ms
			}
		}
	}
	return json.Marshal(payload)
}

func toolResultText(res proto.ToolResult) string {
	var parts []string
	for _, c := range res.Content {
		if t := strings.TrimSpace(c.Text); t != "" {
			parts = append(parts, t)
		}
	}
	if len(parts) == 0 {
		return "send failed"
	}
	return strings.Join(parts, "\n")
}
