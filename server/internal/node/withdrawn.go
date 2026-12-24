package node

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Turns Claude Code took back (#24231, docs/protocol/protocol.md "Withdrawn messages"). Esc on a turn Claude has not
// answered yet (Persona's Interrupt presses the same key) makes Claude Code take the turn back: the message's user line
// stays in the transcript with nothing under it, and its words go back into Claude's input box. Nothing else says so:
// no line, no hook (2.1.337's Interrupt hook does not say whether the words went back). The transcript alone cannot
// tell it from a turn that has just started, so the node judges it on two facts seen together, on the spot:
//
//   - the transcript: its newest message of the user's has nothing but its own attachments under it, and nothing was
//     written elsewhere since (transcript.File.Unanswered);
//   - the terminal: the host says the Claude is at rest (idle or done, no work spinner in its title), its screen has
//     no work line above the input box and no "esc to interrupt" under it, and the box holds exactly that message's
//     words as Claude puts them back (screen.WithdrawnBoxHolds, against the transcript line's own text).
//
// One of them alone is no verdict, nor are words edited in the box (someone's draft), a reply begun (the interrupt
// line grows from the message), a message queued behind it (Claude writes the interrupt line and goes on with it), a
// screen without colors (a draft and Claude's grey suggestion look the same), a pane that is not Claude, or a send of
// Persona's typing into the session (its input lock is held: its own words may be in the box). No verdict leaves the
// message as it was, sent. Nothing is judged by time: a look that finds no verdict says nothing.
//
// Who looks, and when. The status pass looks in rounds (withdrawLooks) once the host calls the Claude at rest. A round
// that decides nothing is not the last word: Claude puts the words back a moment after it stops, the host may call a
// Claude at rest a moment before its turn shows, and a send may hold the input lock for the whole round. The same turn
// is looked at again later, each round waiting longer than the last (withdrawRelook). A send that finds text in the box
// and no verdict for it looks itself, on the spot, under the input lock it holds (withdrawnNow): the words of a message
// taken back must not refuse every send until someone empties the box at the computer.
//
// A verdict tells the file (File.Withdraw: the message's items carry proto.Item.Withdrawn, the history token moves),
// pushes that to the hub, marks the send's echo record (the hub keeps the send as withdrawn, and hands the record back
// to a node that started again), and closes the turn for the session's status (claudeStatus). The words stay in the
// box: the next send empties it when it still holds exactly them (clearWithdrawnDraft), so they are neither sent twice
// nor glued to the new message, and a person at the computer who edits them keeps their draft.

// withdrawLooks: when the terminal is looked at once the host calls such a Claude at rest: at once, then again, since
// Claude puts the words back a moment after it stops.
var withdrawLooks = []time.Duration{0, 400 * time.Millisecond, 1200 * time.Millisecond, 3 * time.Second}

// withdrawnTurn is a message judged withdrawn: its transcript line, its words as the line has them, the line's time,
// and the pane it was seen in.
type withdrawnTurn struct {
	line string
	raw  string
	at   time.Time
	pane string
}

// withdrawRelook is how long after a round of looks that decided nothing the same open turn may be looked at again;
// each further round waits twice as long, up to withdrawRelookMax. It only spaces the looks out: a round costs a few
// reads of the terminal, and a turn left open for hours (a draft someone is editing in the box) is not worth one a
// second.
const (
	withdrawRelook    = 5 * time.Second
	withdrawRelookMax = 2 * time.Minute
)

// lookRound is the looking done at one open turn of a session, told by the time of its message.
type lookRound struct {
	at      time.Time     // the open turn's message
	running bool          // a round of looks is under way
	again   time.Time     // when another round may start; zero while one runs, and for good once a look decided
	wait    time.Duration // what the last undecided round waits before the next
}

// withdrawState keeps the latest verdict of each session, and the looking done at its open turn, so a turn is looked
// at one round at a time.
type withdrawState struct {
	mu     sync.Mutex
	turns  map[string]withdrawnTurn
	looked map[string]lookRound
}

// of is the session's latest verdict.
func (s *withdrawState) of(id string) (withdrawnTurn, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, ok := s.turns[id]
	return w, ok
}

// covers: the session's latest verdict is for the message that came in at `at` (the open turn's), or a later one.
func (s *withdrawState) covers(id string, at time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, ok := s.turns[id]
	return ok && !at.IsZero() && !at.After(w.at)
}

// inPane is the latest verdict whose words were seen in pane.
func (s *withdrawState) inPane(pane string) (string, withdrawnTurn, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, w := range s.turns {
		if w.pane == pane {
			return id, w, true
		}
	}
	return "", withdrawnTurn{}, false
}

func (s *withdrawState) set(id string, w withdrawnTurn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.turns == nil {
		s.turns = map[string]withdrawnTurn{}
	}
	s.turns[id] = w
}

// cleared: the words of the session's verdict left the box (a send emptied it).
func (s *withdrawState) cleared(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if w, ok := s.turns[id]; ok {
		w.pane = ""
		s.turns[id] = w
	}
}

// start says whether a round of looks at the open turn whose message came in at `at` may start now, and notes that it
// does: the turn's first round, or a later one once the round before it ended with nothing decided and its wait is
// over. Never while a round runs, nor after a look decided.
func (s *withdrawState) start(id string, at, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.looked == nil {
		s.looked = map[string]lookRound{}
	}
	r, ok := s.looked[id]
	if !ok || !r.at.Equal(at) {
		s.looked[id] = lookRound{at: at, running: true}
		return true
	}
	if r.running || r.again.IsZero() || now.Before(r.again) {
		return false
	}
	r.running, r.again = true, time.Time{}
	s.looked[id] = r
	return true
}

// ended notes that the round of looks at the turn whose message came in at `at` is over. decided: one of its looks
// left nothing more to see (a verdict, a turn Claude went on with, words the box cannot show). Otherwise the turn may
// be looked at again, after a wait twice the last one.
func (s *withdrawState) ended(id string, at time.Time, decided bool, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.looked[id]
	if !ok || !r.at.Equal(at) {
		return // a newer turn is being looked at
	}
	r.running, r.again = false, time.Time{}
	if !decided {
		r.wait *= 2
		if r.wait < withdrawRelook {
			r.wait = withdrawRelook
		}
		if r.wait > withdrawRelookMax {
			r.wait = withdrawRelookMax
		}
		r.again = now.Add(r.wait)
	}
	s.looked[id] = r
}

// atRestOpen is claudeStatus's part: a Claude its host calls done or idle whose transcript has a turn started and not
// finished. It says the turn is over because its message was taken back (a verdict covers it); otherwise it starts a
// round of looks at the terminal (one at a time, and again later while none decided: withdrawState.start), and the
// status is decided as before meanwhile.
func (n *Node) atRestOpen(id string, a host.Agent, m quickMeta) bool {
	if n.withdraws.covers(id, m.lastPromptAt) {
		return true
	}
	if a.AgentStatus != proto.StatusIdle && a.AgentStatus != proto.StatusDone || a.PaneID == "" || claudeSpinnerTitle(a.RawTitle) {
		return false
	}
	if !restingClaude(a, a.AgentStatus) || n.plainScreen(a.PaneID) || !n.withdraws.start(id, m.lastPromptAt, time.Now()) {
		return false
	}
	go n.lookForWithdrawn(id, a.PaneID, m.lastPromptAt)
	return false
}

// lookForWithdrawn is one round: it looks at the session's transcript and terminal at withdrawLooks until one look
// decides, and notes how the round ended for the turn whose message came in at `turn`.
func (n *Node) lookForWithdrawn(id, pane string, turn time.Time) {
	start := time.Now()
	decided := false
	for _, at := range withdrawLooks {
		time.Sleep(time.Until(start.Add(at)))
		if decided = n.lookOnce(id, pane); decided {
			break
		}
	}
	n.withdraws.ended(id, turn, decided, time.Now())
}

// lookOnce is one look; true when nothing more is to be seen (a verdict, or a transcript that no longer ends in an
// unanswered message).
func (n *Node) lookOnce(id, pane string) bool {
	f, err := n.file(id)
	if err != nil {
		return true
	}
	_ = n.refresh(id, f) // the lines written up to now, pushed first (it takes the push lock itself)
	line, _, at, ok := f.Unanswered()
	if !ok {
		return true // answered, interrupted after a reply began, or a message after it: Claude went on
	}
	// A verdict made before (the hub handed its record back after a restart): the file is told again, no new look.
	if r, ok := n.echoes.byLine(id, line); ok && !r.Withdrawn.IsZero() {
		n.withdrawn(id, f, line, at, "", pane, false)
		return true
	}
	unlock, free := n.execution().Writes().TryTake(id)
	if !free {
		return false // a send is typing into the session: its own words may be in the box
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !n.hostSaysAtRest(ctx, pane) {
		return false // the terminal does not say Claude is at rest
	}
	ansi, err := n.readPaneANSI(ctx, pane, "visible", 60)
	if err != nil || !claudeAtRestOnScreen(ansi) {
		return false
	}
	in := screen.ClaudeInput(ansi)
	if !in.Box || !in.Draft || in.Text == "" {
		return false // not (yet) put back; or someone emptied the box
	}
	raw, ok := withdrawnWords(n.transcriptPath(id), line)
	if !ok {
		return true // a message the box cannot show as its words (pictures pasted in the terminal): no verdict
	}
	if !screen.WithdrawnBoxHolds(in.Text, raw) {
		return false
	}
	n.withdrawn(id, f, line, at, raw, pane, true)
	return true
}

// hostSaysAtRest: the host calls the pane's agent a Claude at rest (idle or done, no work spinner in its title).
func (n *Node) hostSaysAtRest(ctx context.Context, pane string) bool {
	a, err := n.paneAgent(ctx, pane)
	return err == nil && a != nil && a.Agent == "claude" &&
		(a.AgentStatus == proto.StatusIdle || a.AgentStatus == proto.StatusDone) && !claudeSpinnerTitle(a.RawTitle)
}

// heldWords says whose words a send found in Claude's input box (withdrawnNow).
type heldWords struct {
	// withdrawn: the box holds exactly the words of the session's newest message, which nothing answered: Claude took
	// it back and put them there.
	withdrawn bool
	// sent: that message went in through Persona (a send's record names its line), not typed at the computer.
	sent bool
}

// withdrawnNow is the look a send makes itself when it finds text in Claude's box (shown, the screen it read with
// colors) and no verdict emptied it: the status pass may not have looked yet, may have looked before Claude put the
// words back, or may have been kept out by a send's input lock (which this send holds, so the box holds none of
// Persona's typing). It judges on the same two facts as lookOnce and carries a verdict out, so clearWithdrawnDraft
// empties the box next; it also says whose words the box holds, for the refusal when no verdict is possible (Claude
// not at rest: clearing would stop it).
//
// A verdict made from a record alone (after a node restart the hub hands it back: the terminal was not looked at)
// knows neither the words nor the pane. When the box holds that message's words they are learned here.
func (n *Node) withdrawnNow(ctx context.Context, id, pane, shown string) heldWords {
	f, err := n.file(id)
	if err != nil {
		return heldWords{}
	}
	_ = n.refresh(id, f) // the lines written up to now, pushed first (it takes the push lock itself)
	line, _, at, open := f.Unanswered()
	if !open {
		w, ok := n.withdraws.of(id)
		if !ok || !f.IsWithdrawn(w.line) {
			return heldWords{} // answered, or Claude went on: the box holds someone's draft
		}
		line, at = w.line, w.at
	}
	raw, ok := withdrawnWords(n.transcriptPath(id), line)
	in := screen.ClaudeInput(shown)
	if !ok || !in.Box || !in.Draft || !screen.WithdrawnBoxHolds(in.Text, raw) {
		return heldWords{}
	}
	_, sent := n.echoes.byLine(id, line)
	held := heldWords{withdrawn: true, sent: sent}
	if !claudeAtRestOnScreen(shown) || !n.hostSaysAtRest(ctx, pane) {
		return held
	}
	if open {
		n.withdrawn(id, f, line, at, raw, pane, true)
	} else {
		n.withdraws.set(id, withdrawnTurn{line: line, raw: raw, at: at, pane: pane})
	}
	return held
}

// withdrawn carries a verdict on the message on transcript line `line` (sent at `at`) out: the file, the hub (items with
// the new token, the send's record), the status. seen: the terminal showed it now (else a record from before says so).
func (n *Node) withdrawn(id string, f *transcript.File, line string, at time.Time, raw, pane string, seen bool) {
	mu := n.pushLock(id)
	mu.Lock()
	span, ok := f.Withdraw(line)
	if ok {
		n.pushItems(id, nil, span) // the token moved: the apps read the chat again, with the mark
	}
	mu.Unlock()
	if !ok {
		return
	}
	w := withdrawnTurn{line: line, raw: raw, at: at}
	if seen {
		w.pane = pane // its words are in that box now
	}
	n.withdraws.set(id, w)
	if r, ok := n.echoes.markWithdrawn(id, line, time.Now()); ok && seen {
		n.notifyEcho(r)
	}
	n.forgetMeta(n.transcriptPath(id)) // the session list's quick read: the turn is over
	if n.events != nil {
		n.events.Poke(true)
	}
	n.logf("session %s: Claude took back its newest message before answering it (%s)", id,
		map[bool]string{true: "seen in the terminal", false: "as recorded"}[seen])
}

// claudeAtRestOnScreen: no work line above Claude's input box, and no "esc to interrupt" under it.
func claudeAtRestOnScreen(ansi string) bool {
	if _, working := parseClaudeStatus(ansi); working {
		return false
	}
	lines := strings.Split(screen.Plain(ansi), "\n")
	for i := len(lines) - 1; i >= 0 && i >= len(lines)-4; i-- {
		if strings.Contains(lines[i], "esc to interrupt") {
			return false
		}
	}
	return true
}

// withdrawnLineTail: how far from the transcript's end the withdrawn message's line is looked for (it is the newest
// message, followed by its attachments only).
const withdrawnLineTail = 2 << 20

// withdrawnWords is the text of the user line uuid as Claude Code wrote it (a long paste still in <pasted_content>):
// what the box shows when Claude puts it back. False when the line is not near the end, or is not text alone (pictures
// pasted in the terminal show as chips the line does not name).
func withdrawnWords(path, uuid string) (string, bool) {
	if path == "" || uuid == "" {
		return "", false
	}
	fh, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer fh.Close()
	if st, err := fh.Stat(); err == nil && st.Size() > withdrawnLineTail {
		if _, err := fh.Seek(st.Size()-withdrawnLineTail, io.SeekStart); err != nil {
			return "", false
		}
	}
	key := []byte(`"uuid":"` + uuid + `"`)
	sc := bufio.NewScanner(fh)
	sc.Buffer(make([]byte, 0, 64<<10), withdrawnLineTail)
	for sc.Scan() {
		line := sc.Bytes()
		if !strings.Contains(string(line), string(key)) {
			continue
		}
		var l struct {
			Type    string `json:"type"`
			UUID    string `json:"uuid"`
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &l) != nil || l.Type != "user" || l.UUID != uuid {
			continue
		}
		var text string
		if json.Unmarshal(l.Message.Content, &text) == nil {
			return text, text != ""
		}
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(l.Message.Content, &blocks) == nil && len(blocks) == 1 && blocks[0].Type == "text" {
			return blocks[0].Text, blocks[0].Text != ""
		}
		return "", false
	}
	return "", false
}

// clearWithdrawnDraft empties Claude's input box before a send when it holds exactly the words of the message Claude
// took back in this pane (the words of the last verdict): Claude keeps them there, and typed after them the new
// message would be glued to them, or the two sent as one. Only a Claude at rest (no work line, no "esc to interrupt";
// ctrl+c stops a working one) whose box holds those words is cleared: a one-row box by ctrl+k ctrl+u, a taller one by
// ctrl+c, as a rewind's put-back prompt is (rewind.go). It reports whether it pressed anything.
func (n *Node) clearWithdrawnDraft(ctx context.Context, pane, shown string) bool {
	id, w, ok := n.withdraws.inPane(pane)
	if !ok || w.raw == "" || !claudeAtRestOnScreen(shown) {
		return false
	}
	in := screen.ClaudeInput(shown)
	if !in.Draft || !screen.WithdrawnBoxHolds(in.Text, w.raw) {
		return false
	}
	keys := []string{"ctrl+c"}
	if in.Clearable != "" {
		keys = screen.ClearKeys
	}
	if err := n.sendKeys(ctx, pane, keys...); err != nil {
		return false
	}
	n.withdraws.cleared(id)
	n.logf("session %s: emptied Claude's input box of the words it took back, before a send", id)
	return true
}
