package cardreport

import (
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// ReplyFirstLine is the first line of an Agent's reply as a card label quotes it: its Markdown heading, quote and
// list marks dropped. "" for a blank reply.
func ReplyFirstLine(reply string) string {
	first, _, _ := strings.Cut(strings.TrimSpace(reply), "\n")
	first = strings.TrimSpace(first)
	if stripped := strings.TrimSpace(strings.TrimLeft(first, "#>*- ")); stripped != "" {
		return stripped
	}
	return first
}

// WithReplyLink adds the Agent's final reply to an accepted review's card links, as one more link labelled label (the
// reply's first line; the card carries the way to the reply, never its text). links comes back as it was when there is
// no reply address, when the review already links it (in links or as its legacy link), or when the supervisor's own
// links, the legacy one counted once, already fill the card (MaxLinks): what the supervisor attached is never pushed
// off the card.
func WithReplyLink(legacy string, links []Link, label, replyURL string) []Link {
	replyURL, legacy = strings.TrimSpace(replyURL), strings.TrimSpace(legacy)
	if replyURL == "" || legacy == replyURL {
		return links
	}
	count, legacyListed := len(links), legacy == ""
	for _, lk := range links {
		switch strings.TrimSpace(lk.URL) {
		case replyURL:
			return links
		case legacy:
			legacyListed = true
		}
	}
	if !legacyListed {
		count++
	}
	if count >= MaxLinks {
		return links
	}
	return append(append([]Link(nil), links...), Link{Label: clipLabel(label), URL: replyURL, Kind: proto.TodoCardLinkKindReport})
}
