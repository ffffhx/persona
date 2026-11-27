package assistant

import (
	"cmp"
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

// cardReplyTool marks an owner's web task-card / conclusion-card reply delivered back into the main conversation
// (card_reply.go); relayMsg.From is the todo id.
const cardReplyTool = "card_reply"

const cardReplySendTimeout = 15 * time.Second

// cardReplyTarget returns the assistant conversation that should receive the owner's card reply: an explicit live
// non-background conversation when provided, otherwise the main conversation, falling back to the todo's non-background
// origin. It never targets the background supervisor.
func (s *Service) cardReplyTarget(ctx context.Context, t Todo, preferred string) (string, bool) {
	here := s.settings(ctx)
	if here.MachineID == "" {
		return "", false
	}
	usable := func(conv string) bool {
		return conv != "" && !s.isBackground(ctx, conv) && !s.isLeaderRef(conv)
	}
	if usable(preferred) {
		if preferred == here.Main {
			return preferred, true
		}
		if c, ok := s.session(ctx, here.MachineID, preferred); ok && c.Assistant {
			return preferred, true
		}
	}
	if usable(here.Main) {
		return here.Main, true
	}
	if usable(t.Origin) {
		return t.Origin, true
	}
	return "", false
}

// relayCardReply delivers a task-card or conclusion-card answer as an owner message into the main conversation, bound
// strictly to todo t.ID and t.Title, so the user sees what they chose and the assistant can follow up immediately.
func (s *Service) relayCardReply(ctx context.Context, t Todo, ask acceptAsk, option, response, freeText string, undelivered error, preferredConv string) bool {
	if t.ID == "" {
		return false
	}
	to, ok := s.cardReplyTarget(ctx, t, preferredConv)
	if !ok {
		return false
	}
	// Fixed responses ("decide_yourself", "not_what_i_asked", "explain_first") already emit sigOwnerCannot to the task's
	// supervisor. When the target conversation itself receives that supervision signal (background supervisor off),
	// avoid sending a second message ahead of it.
	if response != "" {
		here := s.settings(ctx)
		if s.digestTo(here, superviseSignal{Todo: t.ID, Kind: sigOwnerCannot}) == to {
			return false
		}
	}
	l := s.requestCtxLang(ctx)
	text := renderCardReplyText(l, t, ask, option, response, freeText, undelivered)
	if text == "" {
		return false
	}
	title := clip(oneLine(cmp.Or(t.Title, t.ID)), 60)
	msg := relayMsg{
		From:      t.ID,
		FromTitle: "任务「" + title + "」", // i18n-ignore: queue label, as task notices'
		Tool:      cardReplyTool,
		Text:      text,
		At:        time.Now().UTC(),
		Owner:     true,
	}
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cardReplySendTimeout)
	defer cancel()
	s.relayOrQueue(dctx, to, msg)
	return true
}

func renderCardReplyText(l i18n.Lang, t Todo, ask acceptAsk, option, response, freeText string, undelivered error) string {
	title := clip(oneLine(cmp.Or(t.Title, t.ID)), 80)
	switch {
	case strings.TrimSpace(freeText) != "":
		return i18n.T(l, "assistant-reports.card_reply_text", i18n.Args{
			"title": title,
			"id":    t.ID,
			"text":  clip(strings.TrimSpace(freeText), 600),
		})
	case response != "":
		label := i18n.T(l, "assistant-reports.decision_response_"+response)
		return i18n.T(l, "assistant-reports.card_reply_response", i18n.Args{
			"title":    title,
			"id":       t.ID,
			"response": label,
		})
	case option != "" || decideAsk(&ask):
		chosen := strings.TrimSpace(option)
		if chosen == "" {
			chosen = strings.TrimSpace(ask.Recommend)
		}
		if chosen == "" {
			return ""
		}
		key := "assistant-reports.card_reply_option"
		if undelivered != nil {
			key = "assistant-reports.card_reply_option_undelivered"
		}
		return i18n.T(l, key, i18n.Args{
			"title":  title,
			"id":     t.ID,
			"option": clip(oneLine(chosen), 200),
		})
	case ask.Conclusion:
		return i18n.T(l, "assistant-reports.card_reply_conclusion", i18n.Args{
			"title": title,
			"id":    t.ID,
		})
	default:
		return i18n.T(l, "assistant-reports.card_reply_accept", i18n.Args{
			"title": title,
			"id":    t.ID,
		})
	}
}
