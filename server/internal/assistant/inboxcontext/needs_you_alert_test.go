package inboxcontext

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Which items alert the owner when they enter "Needs you": a person's direct chat and a personal mention in a group,
// and nothing else. The larkx rows are the shapes that connector's items have (no Lark block, the kind as it wrote it).
func TestNeedsYouAlertScope(t *testing.T) {
	group := func(atMe, atAll bool) *assistantwire.InboxLark {
		return &assistantwire.InboxLark{FeedID: "chat-1", IsGroup: true, AtMe: atMe, AtAll: atAll}
	}
	for name, c := range map[string]struct {
		source, kind     string
		lark             *assistantwire.InboxLark
		mail, otherBlock bool
		alert            bool
		reason           string
	}{
		"larkx direct chat":           {source: "larkx", kind: "dm", alert: true, reason: NeedsYouAlertDM},
		"larkx mention":               {source: "larkx", kind: "mention", alert: true, reason: NeedsYouAlertMention},
		"larkx group without mention": {source: "larkx", kind: "group", reason: NeedsYouAlertGroupNoMention},
		// Known limit: larkx writes every one-to-one chat as dm, a bot's too, so a bot's chat is in scope here. Only
		// the do-not-alert list keeps it quiet (TestNeedsYouAlertBlock; the inbox's TestNeedsYouAlertQuietList).
		"larkx bot chat, as it comes":   {source: "larkx", kind: "dm", alert: true, reason: NeedsYouAlertDM},
		"a connector that names bots":   {source: "larkcli", kind: "bot", reason: NeedsYouAlertBot},
		"another connector's mention":   {source: "larkcli", kind: "mention", reason: NeedsYouAlertMentionUnverified},
		"another connector's dm":        {source: "imessage", kind: "dm", alert: true, reason: NeedsYouAlertDM},
		"a connector's bot hand-off":    {source: "larkcli", kind: "bot_handoff", reason: NeedsYouAlertBot},
		"a connector's review request":  {source: "github", kind: "review", reason: NeedsYouAlertNotChat},
		"lark direct chat":              {source: "lark", kind: "dm", lark: &assistantwire.InboxLark{FeedID: "chat-2"}, alert: true, reason: NeedsYouAlertDM},
		"lark group, mentioned":         {source: "lark", kind: "mention", lark: group(true, false), alert: true, reason: NeedsYouAlertMention},
		"lark group, mentioned and all": {source: "lark", kind: "mention", lark: group(true, true), alert: true, reason: NeedsYouAlertMention},
		"lark group, at-all only":       {source: "lark", kind: "mention", lark: group(false, true), reason: NeedsYouAlertAtAll},
		"lark group, no mention":        {source: "lark", kind: "group", lark: group(false, false), reason: NeedsYouAlertGroupNoMention},
		"lark bot chat":                 {source: "lark", kind: "bot", lark: &assistantwire.InboxLark{FeedID: "chat-3"}, reason: NeedsYouAlertBot},
		"lark document comment":         {source: "lark", kind: "mention", lark: &assistantwire.InboxLark{FeedID: "chat-4"}, otherBlock: true, reason: NeedsYouAlertNotChat},
		"mail to me":                    {source: "mail", kind: "mail", mail: true, reason: NeedsYouAlertMail},
		"mail, kind only":               {source: "mail", kind: "mail", reason: NeedsYouAlertMail},
	} {
		alert, reason := NeedsYouAlertScope(c.source, c.kind, c.lark, c.mail, c.otherBlock)
		if alert != c.alert || reason != c.reason {
			t.Errorf("%s: alert %v reason %q, want %v %q", name, alert, reason, c.alert, c.reason)
		}
	}
}

// The first state that keeps an in-scope item quiet names the reason; none lets it alert.
func TestNeedsYouAlertBlock(t *testing.T) {
	type in struct{ excluded, own, replied, external, listed, old, read, muted, autoAgent, recent bool }
	for name, c := range map[string]struct {
		in   in
		want string
	}{
		"nothing":            {in{}, ""},
		"excluded":           {in{excluded: true, own: true, listed: true}, NeedsYouAlertExcluded},
		"own":                {in{own: true, replied: true, listed: true, read: true}, NeedsYouAlertOwn},
		"answered already":   {in{replied: true, external: true, listed: true, old: true}, NeedsYouAlertReplied},
		"an outside sender":  {in{external: true, listed: true, old: true, read: true}, NeedsYouAlertExternal},
		"on the quiet list":  {in{listed: true, old: true, read: true, muted: true}, NeedsYouAlertListed},
		"old":                {in{old: true, read: true}, NeedsYouAlertOld},
		"read":               {in{read: true, muted: true}, NeedsYouAlertRead},
		"muted":              {in{muted: true, autoAgent: true}, NeedsYouAlertMuted},
		"auto agent":         {in{autoAgent: true, recent: true}, NeedsYouAlertAutoAgent},
		"alerted just now":   {in{recent: true}, NeedsYouAlertRecent},
		"everything at once": {in{true, true, true, true, true, true, true, true, true, true}, NeedsYouAlertExcluded},
	} {
		got := NeedsYouAlertBlock(c.in.excluded, c.in.own, c.in.replied, c.in.external, c.in.listed, c.in.old, c.in.read, c.in.muted, c.in.autoAgent, c.in.recent)
		if got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// Only a direct chat is judged by the connector's word on the newest sender, and only when it says the sender is
// outside the owner's organization: a connector that does not say (nil, which a missing field and a JSON null both
// read as) leaves the sender not known, and that still alerts. A group mention is never kept quiet by it: its newest
// sender is whoever spoke last, who need not be the one who mentioned the owner.
func TestNeedsYouAlertSenderExternal(t *testing.T) {
	yes, no := true, false
	for name, c := range map[string]struct {
		reason string
		in     *bool
		want   bool
	}{
		"direct chat, not known":                 {NeedsYouAlertDM, nil, false},
		"direct chat, a colleague":               {NeedsYouAlertDM, &no, false},
		"direct chat, outside contact":           {NeedsYouAlertDM, &yes, true},
		"mention, last speaker not known":        {NeedsYouAlertMention, nil, false},
		"mention, last speaker a colleague":      {NeedsYouAlertMention, &no, false},
		"mention, last speaker outside":          {NeedsYouAlertMention, &yes, false},
		"out of scope, whatever the sender":      {NeedsYouAlertGroupNoMention, &yes, false},
		"no scope reason, whatever the sender":   {"", &yes, false},
		"a bot's chat, named so by a connector":  {NeedsYouAlertBot, &yes, false},
		"a mention not attested, outside sender": {NeedsYouAlertMentionUnverified, &yes, false},
	} {
		if got := NeedsYouAlertSenderExternal(c.reason, c.in); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

// A direct chat is judged by the kind the connector confirmed of whoever wrote its newest message. A bot's and an
// outside contact's stay quiet in every source. A Feishu direct chat (the larkx connector, a built-in Lark source or
// an item with a Lark block) alerts only for a confirmed colleague: a sender without a kind is not known there, and
// remains eligible in another source's direct chat. A group mention and everything out of scope are not judged,
// whatever is known of the sender.
func TestNeedsYouAlertDirectSender(t *testing.T) {
	for name, c := range map[string]struct {
		reason, source string
		larkBlock      bool
		kind, want     string
	}{
		"larkx direct chat, no kind":                {NeedsYouAlertDM, "larkx", false, "", NeedsYouAlertSenderUnknown},
		"larkx direct chat, a colleague":            {NeedsYouAlertDM, "larkx", false, "colleague", ""},
		"larkx direct chat, outside contact":        {NeedsYouAlertDM, "larkx", false, "external", NeedsYouAlertExternal},
		"larkx direct chat, a bot":                  {NeedsYouAlertDM, "larkx", false, "bot", NeedsYouAlertBot},
		"larkx direct chat, a kind nobody defined":  {NeedsYouAlertDM, "larkx", false, "member", NeedsYouAlertSenderUnknown},
		"built-in CLI source, no kind":              {NeedsYouAlertDM, "larkcli", false, "", NeedsYouAlertSenderUnknown},
		"built-in reader, no kind":                  {NeedsYouAlertDM, "lark", false, "", NeedsYouAlertSenderUnknown},
		"a Lark block under another name, no kind":  {NeedsYouAlertDM, "", true, "", NeedsYouAlertSenderUnknown},
		"a Lark block, a colleague":                 {NeedsYouAlertDM, "", true, "colleague", ""},
		"another source's direct chat, no kind":     {NeedsYouAlertDM, "chatx", false, "", ""},
		"another source's direct chat, a bot":       {NeedsYouAlertDM, "chatx", false, "bot", NeedsYouAlertBot},
		"another source's direct chat, outside":     {NeedsYouAlertDM, "chatx", false, "external", NeedsYouAlertExternal},
		"no source, no Lark block, no kind":         {NeedsYouAlertDM, "", false, "", ""},
		"larkx mention, newest sender a bot":        {NeedsYouAlertMention, "larkx", false, "bot", ""},
		"larkx group without a mention, no kind":    {NeedsYouAlertGroupNoMention, "larkx", false, "", ""},
		"a bot's chat, named so by larkx, no kind":  {NeedsYouAlertBot, "larkx", false, "", ""},
		"no scope reason, a Lark block and no kind": {"", "larkx", true, "", ""},
	} {
		if got := NeedsYouAlertDirectSender(c.reason, c.source, c.larkBlock, c.kind); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// What a connector's thing says of its messages reaches the alert as it was said. Every message keeps its place, so
// the newest one is the last whatever it lacks: a colleague's message followed by one without an id, from a sender
// with no kind or from a bot, leaves a Feishu direct chat quiet, and never borrows the colleague before it. A mention
// is decided by its message's id, so a mentioning message without one is none, and an at-all (not Mentioned) is not
// a mention. A thing that names no message leaves the item without a report. Every id here is made up.
func TestNeedsYouAlertSendersKeepEveryMessageInItsPlace(t *testing.T) {
	colleague := connectorwire.ThingMessage{ID: "m1", SenderID: "sender-a", SenderKind: connectorwire.ThingSenderColleague}
	view := func(messages ...connectorwire.ThingMessage) NeedsYouAlertItem {
		_, kept := NeedsYouAlertSenders(nil, messages)
		return NeedsYouAlertItem{source: "larkx"}.Messages(kept)
	}
	for name, c := range map[string]struct {
		newest connectorwire.ThingMessage
		want   string
	}{
		"the colleague alone":                  {colleague, ""},
		"then a message without id or kind":    {connectorwire.ThingMessage{SenderID: "sender-b"}, NeedsYouAlertSenderUnknown},
		"then a bot's message without an id":   {connectorwire.ThingMessage{SenderID: "sender-c", SenderKind: connectorwire.ThingSenderBot}, NeedsYouAlertBot},
		"then an outside contact's with an id": {connectorwire.ThingMessage{ID: "m2", SenderKind: connectorwire.ThingSenderExternal}, NeedsYouAlertExternal},
		"then a kind the hub does not know":    {connectorwire.ThingMessage{ID: "m2", SenderKind: "member"}, NeedsYouAlertSenderUnknown},
	} {
		messages := []connectorwire.ThingMessage{colleague}
		if c.newest != colleague {
			messages = append(messages, c.newest)
		}
		v := view(messages...)
		if got := NeedsYouAlertDirectSender(NeedsYouAlertDM, v.source, false, v.newestKind); got != c.want {
			t.Errorf("%s: a larkx direct chat is kept quiet with %q, want %q", name, got, c.want)
		}
	}

	mentions := view(
		connectorwire.ThingMessage{ID: "m1", Mentioned: true, SenderID: "sender-a", SenderKind: connectorwire.ThingSenderColleague},
		connectorwire.ThingMessage{ID: "m2", SenderID: "sender-b"},                  // an at-all, or no mention at all
		connectorwire.ThingMessage{Mentioned: true, SenderID: "sender-c"},           // a mention that cannot be told from another
		connectorwire.ThingMessage{ID: "m4", Mentioned: true, SenderID: "sender-d"}, // nobody confirmed this sender
	).mentions
	if mentions == nil || len(mentions.list) != 2 || mentions.list[0] != (needsYouMention{"m1", "sender-a", needsYouSenderColleague}) ||
		mentions.list[1] != (needsYouMention{"m4", "sender-d", ""}) {
		t.Errorf("mentions %+v, want the colleague's m1 and m4 without a kind, each with its own sender", mentions)
	}
	if v := view(); v.mentions != nil || v.newestKind != "" {
		t.Errorf("a thing that names no message: mentions %+v, kind %q, want no report", v.mentions, v.newestKind)
	}
	word := false
	if got, kept := NeedsYouAlertSenders(&word, nil); got == nil || got == &word || *got || kept != nil {
		t.Errorf("the word on the newest sender: %v with messages %v, want the item's own copy of false and no messages", got, kept)
	}
}

// The reason has wording of its own in the three languages, and it is not the wording of an outside sender.
func TestNeedsYouAlertSenderUnknownCopy(t *testing.T) {
	for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		got := needsYouAlertWhy(l, NeedsYouAlertSenderUnknown)
		if got == "" || got == needsYouAlertWhy(l, NeedsYouAlertExternal) || got == needsYouAlertWhy(l, NeedsYouAlertDM) ||
			got == "assistant-inbox_chain.alert_why_sender_unknown" {
			t.Errorf("%s: %q, want wording of its own", l, got)
		}
	}
}

// An item outside "Needs you" is decided for its newest message only while it is open, a processing conversation
// takes its new messages, and it is a direct message or a mention of the owner.
func TestNeedsYouAlertForConversation(t *testing.T) {
	for name, c := range map[string]struct {
		open, conversation, inScope bool
		want                        bool
	}{
		"a mention handed to the conversation": {true, true, true, true},
		"filed":                                {false, true, true, false},
		"no conversation takes new messages":   {true, false, true, false},
		"group talk without a mention":         {true, true, false, false},
	} {
		if got := NeedsYouAlertForConversation(c.open, c.conversation, c.inScope); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

// An alert keeps its item quiet for NeedsYouAlertCooldown while the owner has not dealt with it, and no longer.
func TestNeedsYouAlertIsRecent(t *testing.T) {
	now := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		alertedAt time.Time
		handled   bool
		want      bool
	}{
		"never alerted":                {time.Time{}, false, false},
		"alerted a minute ago":         {now.Add(-time.Minute), false, true},
		"just inside the quiet time":   {now.Add(-NeedsYouAlertCooldown + time.Second), false, true},
		"at the end of the quiet time": {now.Add(-NeedsYouAlertCooldown), false, false},
		"long after":                   {now.Add(-time.Hour), false, false},
		"a minute ago, but dealt with": {now.Add(-time.Minute), true, false},
		"never alerted, dealt with":    {time.Time{}, true, false},
	} {
		if got := NeedsYouAlertIsRecent(now, c.alertedAt, c.handled); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

// The owner's do-not-alert list is a list of ids: split on commas and white space, matched exactly, and empty when
// nothing is configured.
func TestNeedsYouAlertQuietList(t *testing.T) {
	if got := ParseNeedsYouAlertQuietList("  "); got != nil {
		t.Fatalf("an empty list parsed to %v", got)
	}
	if NeedsYouAlertOnQuietList(nil, "sender-1", "chat-1") {
		t.Fatal("an empty list matched")
	}
	list := ParseNeedsYouAlertQuietList("sender-1, chat-9\nsender-2;sender-3")
	if len(list) != 4 {
		t.Fatalf("parsed %v, want 4 ids", list)
	}
	for name, c := range map[string]struct {
		ids  []string
		want bool
	}{
		"the sender is listed":    {[]string{"sender-2", "chat-1"}, true},
		"the chat is listed":      {[]string{"sender-7", " chat-9 "}, true},
		"neither is listed":       {[]string{"sender-7", "chat-1"}, false},
		"a prefix is not a match": {[]string{"sender-", "chat"}, false},
		"no ids":                  {nil, false},
		"empty ids":               {[]string{"", " "}, false},
	} {
		if got := NeedsYouAlertOnQuietList(list, c.ids...); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

func TestParseNeedsYouAlertMode(t *testing.T) {
	for raw, want := range map[string]string{
		"": NeedsYouAlertModeOff, "off": NeedsYouAlertModeOff, "anything": NeedsYouAlertModeOff,
		"record": NeedsYouAlertModeRecord, " Record ": NeedsYouAlertModeRecord,
		"on": NeedsYouAlertModeOn, "ON": NeedsYouAlertModeOn, "1": NeedsYouAlertModeOn, "true": NeedsYouAlertModeOn,
	} {
		if got := ParseNeedsYouAlertMode(raw); got != want {
			t.Errorf("%q: %q, want %q", raw, got, want)
		}
	}
}

// The same item and messages always give the same notification id; other messages or another item give another.
func TestNeedsYouAlertID(t *testing.T) {
	id := NeedsYouAlertID("larkx:0123456789abcdef", "100")
	if id != NeedsYouAlertID("larkx:0123456789abcdef", "100") {
		t.Fatal("the id is not stable")
	}
	if !strings.HasPrefix(id, "inbox-needs-you-larkx:0123456789abcdef-") {
		t.Fatalf("id %q does not name its item", id)
	}
	if id == NeedsYouAlertID("larkx:0123456789abcdef", "101") || id == NeedsYouAlertID("larkx:fedcba9876543210", "100") {
		t.Fatal("different messages or items share an id")
	}
}

// Every outcome and reason has its own words in every language, and the detail carries what the hub said and the
// notification's id so the chain entry leads to the notifications log.
func TestNeedsYouAlertChainCopy(t *testing.T) {
	outcomes := []string{NeedsYouAlertSkipped, NeedsYouAlertRecorded, NeedsYouAlertSent, NeedsYouAlertHeld, NeedsYouAlertFailed}
	reasons := []string{NeedsYouAlertDM, NeedsYouAlertMention, NeedsYouAlertBot, NeedsYouAlertMail, NeedsYouAlertNotChat,
		NeedsYouAlertAtAll, NeedsYouAlertGroupNoMention, NeedsYouAlertMentionUnverified, NeedsYouAlertExcluded,
		NeedsYouAlertListed, NeedsYouAlertOwn, NeedsYouAlertOld, NeedsYouAlertRead, NeedsYouAlertMuted,
		NeedsYouAlertAutoAgent, NeedsYouAlertRecent, NeedsYouAlertDuplicate}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		texts, whys := map[string]bool{}, map[string]bool{}
		for _, outcome := range outcomes {
			text, _ := NeedsYouAlertChainCopy(lang, outcome, NeedsYouAlertDM, "", "")
			if text == "" || strings.Contains(text, "assistant-inbox_chain.") {
				t.Errorf("%v %s: no text (%q)", lang, outcome, text)
			}
			texts[text] = true
		}
		for _, reason := range reasons {
			_, detail := NeedsYouAlertChainCopy(lang, NeedsYouAlertSkipped, reason, "", "")
			if detail == "" || strings.Contains(detail, "assistant-inbox_chain.") {
				t.Errorf("%v %s: no detail (%q)", lang, reason, detail)
			}
			whys[detail] = true
		}
		if len(texts) != len(outcomes) || len(whys) != len(reasons) {
			t.Errorf("%v: %d texts for %d outcomes, %d details for %d reasons", lang, len(texts), len(outcomes), len(whys), len(reasons))
		}
	}
	_, detail := NeedsYouAlertChainCopy(i18n.En, NeedsYouAlertHeld, NeedsYouAlertDM, "ln_p1", "inbox-needs-you-x-1")
	if !strings.HasSuffix(detail, " · ln_p1 · inbox-needs-you-x-1") {
		t.Fatalf("detail %q does not carry the hub's reason and the notification id", detail)
	}
}
