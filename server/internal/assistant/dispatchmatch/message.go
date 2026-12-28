package dispatchmatch

// MessageBinds reports whether an open to-do is the existing task of a dispatch without asking the overlap judge:
// the same Inbox item always, and the owner message the dispatch came from only together with the same title. One
// owner message often asks for several things, so another title from that message is a candidate for the judge
// (JudgeCandidate), not an identified match.
func MessageBinds(sameInbox, sameTitle, sameMessage bool) bool {
	return sameInbox || sameTitle && sameMessage
}

// JudgeCandidate reports whether a to-do goes to the overlap judge as a candidate for a dispatch. A cancelled to-do
// and one closed longer ago than the reuse window never do. Otherwise it needs a linked Agent conversation the work
// could continue in, or, while it is open, to come from the owner message the dispatch came from: such a to-do is a
// candidate even before it has an Agent, so a reworded second dispatch of the same ask is still judged.
//
// A candidate the caller declared distinct with a reason is left out before this is asked: the judge's match is a
// guess, so a declaration clears it, also at Start, where the read-only scope gate holds only for the matches the
// server identified itself (the same title, a named to-do or session, the same Inbox item, MessageBinds).
func JudgeCandidate(cancelled, closed, staleClosed, linkedAgent, sameMessage bool) bool {
	if cancelled || staleClosed {
		return false
	}
	return linkedAgent || !closed && sameMessage
}
