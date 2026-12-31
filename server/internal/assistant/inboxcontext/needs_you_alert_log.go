package inboxcontext

import (
	"strconv"
	"time"
)

// The needs-you alert's decisions are kept beside the item's handling chain, not in it. The chain is what the inbox
// reads to decide things: a batch that follows another received batch joins it, a done item is summed up by its
// newest entry, and an Agent's stop is recognized by the entry it left last. A decision written between those
// entries changed all three, in record mode too. So the decisions live in the item's marker (needsYouAlertMark.Log)
// and are put among the chain's entries only where the item is listed (NeedsYouAlertShown): the owner reads them
// in the handling chain as before, and the stored chain is the one an inbox without the alert would have.
//
// Entries of NeedsYouAlertChain that an earlier version wrote into a stored chain stay where they are. What reads a
// chain's newest entry looks past them (ChainTail).

// NeedsYouAlertLogMax is how many decisions an item keeps: the newest ones. An older one is no longer found on the
// item; an alert that was pushed is still in the notifications log under its id.
const NeedsYouAlertLogMax = 20

// needsYouAlertDecision is the stored form of one decision: the messages it was made for (Of, the item's newest
// message then), when, what became of it and why, the id of its push and its record in the notifications log, and
// the entry's copy as the owner reads it. ID is the entry's id where the item is listed: "a" and the decision's
// number on the item, a series of its own beside the chain's "c" ids. PushID is the id the decision's push was asked
// for under, whatever is known of its record, "" when none was asked for: it is how a later answer to a push kept
// for later finds the decision (needs_you_alert_later.go). It is kept with the marker only: no entry shows it, where
// NotificationID is the id an entry shows, and only for a record a store took. stored and tried are what this process
// knows of the save of an entry a later answer left: that the item's row was written with it, and when a pass last
// set out to save it. Neither is kept with the item: after a restart an entry read from the store is saved once more
// before its answer is dropped.
type needsYouAlertDecision struct {
	ID             string    `json:"id"`
	Of             string    `json:"of"`
	At             time.Time `json:"at"`
	Outcome        string    `json:"outcome"`
	Reason         string    `json:"reason"`
	NotificationID string    `json:"notification_id,omitempty"`
	PushID         string    `json:"push_id,omitempty"`
	Text           string    `json:"text"`
	Detail         string    `json:"detail,omitempty"`
	stored         bool
	tried          time.Time
}

// logDecision adds one decision to the marker's log, numbered after the ones before it, and keeps the newest
// NeedsYouAlertLogMax.
func (m *NeedsYouAlertMark) logDecision(d needsYouAlertDecision) {
	m.state.LogSeq++
	d.ID = "a" + strconv.Itoa(m.state.LogSeq)
	m.state.Log = append(m.state.Log, d)
	if over := len(m.state.Log) - NeedsYouAlertLogMax; over > 0 {
		m.state.Log = append([]needsYouAlertDecision(nil), m.state.Log[over:]...)
	}
}

// NeedsYouAlertShown is chain as an item is listed: with the decisions its marker keeps put in as entries of
// NeedsYouAlertChain, by time. The chain's own entries keep their order. A decision comes after the last entry that
// is not later than it, so at the same time the chain's entry is first; decisions that fall in one place keep the
// order they were made in. entry makes a chain entry of a decision. The chain is returned as it is when the item
// keeps no decision.
func NeedsYouAlertShown[E any](chain []E, mark *NeedsYouAlertMark, stepOf func(E) ChainStep, entry func(id string, at time.Time, text, detail string) E) []E {
	if mark == nil || len(mark.state.Log) == 0 {
		return chain
	}
	after := make([][]E, len(chain)+1) // after[i]: the decisions shown before chain[i], after[len(chain)] the ones at the end
	for _, d := range mark.state.Log {
		at := len(chain)
		for at > 0 && stepOf(chain[at-1]).at.After(d.At) {
			at--
		}
		after[at] = append(after[at], entry(d.ID, d.At, d.Text, d.Detail))
	}
	out := make([]E, 0, len(chain)+len(mark.state.Log))
	for i, e := range chain {
		out = append(append(out, after[i]...), e)
	}
	return append(out, after[len(chain)]...)
}

// ChainTail is the index of the chain's newest entry that is not an alert decision: what the inbox reads as the
// chain's last entry. A decision is never one of the inbox's own steps, wherever it is: an earlier version wrote
// them into the stored chain, and a listed chain shows them (NeedsYouAlertShown). When every entry is a decision it
// is the newest of them; -1 for an empty chain.
func ChainTail[E any](chain []E, stepOf func(E) ChainStep) int {
	for i := len(chain) - 1; i >= 0; i-- {
		if stepOf(chain[i]).kind != NeedsYouAlertChain {
			return i
		}
	}
	return len(chain) - 1
}

// ChainTailIs says whether the chain's newest entry that is not an alert decision (ChainTail) is of kind.
func ChainTailIs[E any](chain []E, stepOf func(E) ChainStep, kind string) bool {
	i := ChainTail(chain, stepOf)
	return i >= 0 && stepOf(chain[i]).kind == kind
}
