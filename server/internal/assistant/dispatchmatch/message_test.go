package dispatchmatch

import "testing"

func TestMessageBinds(t *testing.T) {
	for _, tc := range []struct {
		name                              string
		sameInbox, sameTitle, sameMessage bool
		want                              bool
	}{
		{"the same Inbox item identifies the task on its own", true, false, false, true},
		{"the same message and the same title identify it", false, true, true, true},
		{"another title from the same message is left to the judge", false, false, true, false},
		{"the same title from another message is not a message match", false, true, false, false},
		{"nothing in common", false, false, false, false},
	} {
		if got := MessageBinds(tc.sameInbox, tc.sameTitle, tc.sameMessage); got != tc.want {
			t.Errorf("%s: MessageBinds = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestJudgeCandidate(t *testing.T) {
	for _, tc := range []struct {
		name                                                     string
		cancelled, closed, staleClosed, linkedAgent, sameMessage bool
		want                                                     bool
	}{
		{"an open to-do with a linked Agent", false, false, false, true, false, true},
		{"an open to-do from the same message before it has an Agent", false, false, false, false, true, true},
		{"an open to-do with neither", false, false, false, false, false, false},
		{"a recently closed to-do with a linked Agent", false, true, false, true, false, true},
		{"a recently closed to-do from the same message without an Agent", false, true, false, false, true, false},
		{"a to-do closed before the reuse window", false, true, true, true, true, false},
		{"a cancelled to-do", true, false, false, true, true, false},
	} {
		if got := JudgeCandidate(tc.cancelled, tc.closed, tc.staleClosed, tc.linkedAgent, tc.sameMessage); got != tc.want {
			t.Errorf("%s: JudgeCandidate = %v, want %v", tc.name, got, tc.want)
		}
	}
}
