package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/cardreport"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// handInHub is the stale-accept hub whose machines answer session.items with the transcript a test wrote, once it
// has written one.
type handInHub struct {
	*staleAcceptHub
	pageMu sync.Mutex
	page   []proto.Item
}

func (h *handInHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == assistantwire.DeviceSessionItems {
		h.pageMu.Lock()
		page := h.page
		h.pageMu.Unlock()
		if page != nil {
			return json.Marshal(map[string]any{"items": page})
		}
	}
	return h.staleAcceptHub.DeviceCall(ctx, p)
}

// handInDevices are the machines of the service a handInHub serves: the Agent of these tests reports through its own
// tool, which only a service that has its machines answers. A call made through them is the hub's to answer, so the
// transcript a test wrote is what a read of the session gets either way.
type handInDevices struct {
	*staleAcceptDevices
	hub *handInHub
}

func newHandInDevices(hub *handInHub) handInDevices {
	return handInDevices{staleAcceptDevices: &staleAcceptDevices{Devices: devices.New(devices.Options{}), hub: hub.staleAcceptHub}, hub: hub}
}

func (d handInDevices) Call(ctx context.Context, id, method string, params any) (json.RawMessage, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	return d.hub.DeviceCall(ctx, assistant.DeviceCall{Device: id, Method: method, Params: raw})
}

// handInTranscript writes a Claude Code transcript as the runtime does, one line a minute after from, and serves the
// transcript reader's page of it as the worker's session.items answer.
type handInTranscript struct {
	t     *testing.T
	hub   *handInHub
	from  time.Time
	lines []string
}

func (w *handInTranscript) line(fields map[string]any) {
	w.t.Helper()
	fields["uuid"] = "line-" + strconv.Itoa(len(w.lines)+1)
	fields["timestamp"] = w.from.Add(time.Duration(len(w.lines)+1) * time.Minute).UTC().Format(time.RFC3339)
	raw, err := json.Marshal(fields)
	if err != nil {
		w.t.Fatal(err)
	}
	w.lines = append(w.lines, string(raw))
}

func (w *handInTranscript) message(role string, content any) {
	w.line(map[string]any{"type": role, "message": map[string]any{"role": role, "content": content}})
}

func (w *handInTranscript) say(text string) {
	w.message("assistant", []map[string]any{{"type": "text", "text": text}})
}

// call is the Agent's report call; answer is the hub's answer to it as a real session writes a successful tool
// result, an array of text blocks.
func (w *handInTranscript) call(id string, input map[string]any) {
	w.message("assistant", []map[string]any{{"type": "tool_use", "id": id, "name": "mcp__persona__report_to_supervisor", "input": input}})
}

func (w *handInTranscript) answer(id, text string) {
	w.message("user", []map[string]any{{"type": "tool_result", "tool_use_id": id, "content": []map[string]any{{"type": "text", "text": text}}}})
}

// end is the line the runtime writes when a turn is over, naming the line before it as its parent (the transcript
// reader takes a turn end without one for no end at all).
func (w *handInTranscript) end() {
	w.line(map[string]any{"type": "system", "subtype": "turn_duration", "durationMs": 1000, "parentUuid": "line-" + strconv.Itoa(len(w.lines))})
}

// serve has the hub answer session.items with the transcript so far, and gives the id its reader gave the Agent's
// message text ("" when the page has none).
func (w *handInTranscript) serve(text string) (id string) {
	w.t.Helper()
	path := filepath.Join(w.t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(w.lines, "\n")+"\n"), 0o600); err != nil {
		w.t.Fatal(err)
	}
	file := transcript.NewFile(path)
	if _, err := file.Refresh(); err != nil {
		w.t.Fatal(err)
	}
	page, _, _ := file.PageTurns(0, cardreport.ReportReadTurns, 2000)
	w.hub.pageMu.Lock()
	w.hub.page = page
	w.hub.pageMu.Unlock()
	for _, it := range page {
		if it.Role == "assistant" && it.Kind == proto.KindText && strings.TrimSpace(it.Text) == text {
			id = it.ID
		}
	}
	return id
}

// acceptedLinks is the links of the task's latest accepted review, as the todo API gives them.
func acceptedLinks(t *testing.T, s *assistant.Service, todoID string) []proto.TodoCardLink {
	t.Helper()
	code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos = %d: %s", code, body)
	}
	var resp struct {
		Todos []struct {
			ID          string `json:"id"`
			Audience    string `json:"audience"`
			Supervision *struct {
				Reviews []struct {
					Verdict string               `json:"verdict"`
					Links   []proto.TodoCardLink `json:"links"`
				} `json:"reviews"`
			} `json:"supervision"`
		} `json:"todos"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode todos: %v (%s)", err, body)
	}
	for _, td := range resp.Todos {
		if td.ID != todoID {
			continue
		}
		if td.Audience == "human" || td.Supervision == nil || len(td.Supervision.Reviews) == 0 {
			t.Fatalf("todo %s: audience %q, supervision %+v; want an accepted review on a task not marked for the owner", todoID, td.Audience, td.Supervision)
		}
		last := td.Supervision.Reviews[len(td.Supervision.Reviews)-1]
		if last.Verdict != "accepted" {
			t.Fatalf("todo %s: latest review %+v, want the acceptance", todoID, last)
		}
		return last.Links
	}
	t.Fatalf("todo %s not found in %s", todoID, body)
	return nil
}

// The acceptance card's link to the Agent's report, from the review tool itself. The task is not one the owner
// reads, so nothing at report time says a card will want the report: the Agent reports done with full_report, the hub
// answers with its receipt for the task, the Agent writes the report as ordinary text and the runtime ends the turn; a
// later turn reports done without the field and only confirms. The supervisor then accepts and asks for the owner's
// check only at that review: the review's links open the report, not the confirmation. Without the owner's check the
// review links nothing, and a receipt that reaches the transcript after its turn was over names no message.
func TestAcceptanceWithOwnersCheckLinksTheReportHandedIn(t *testing.T) {
	const body = "## Picnic checklist: what changed\n\n1. Food, gear and paperwork are now three groups.\n2. The duplicate sunscreen entry is gone.\n\nChecked by reading the list top to bottom twice."
	const confirmation = "已交。" // i18n-ignore: the confirmation the real task's Agent answered with
	full := map[string]any{"kind": "done", "text": "Checklist tidied: three groups, one duplicate removed.", "evidence": []string{"checklist.md"}, "full_report": true}
	plain := map[string]any{"kind": "done", "text": "Handed in.", "evidence": []string{"checklist.md"}}
	for _, tc := range []struct {
		name      string
		userCheck bool
		late      bool // the receipt reaches the transcript after another prompt began the next turn
		linked    bool
	}{
		{"the owner's check asked at the review", true, false, true},
		{"no owner's check", false, false, false},
		{"a receipt that came after its turn was over", true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub := &handInHub{staleAcceptHub: newStaleAcceptHub(t, `{"verdict":"done","reason":"tests pass"}`)}
			hub.mu.Lock()
			hub.hello.PublicURL = "https://hub.example.com"
			hub.mu.Unlock()
			s, todoID, sid := adoptSupervisedStaleTaskOn(t, hub, hub.staleAcceptHub, newHandInDevices(hub))
			ctx := t.Context()
			w := &handInTranscript{t: t, hub: hub, from: time.Now().UTC()}
			// report sends input to the hub as the Agent's report call, and gives the hub's answer.
			report := func(input map[string]any) string {
				t.Helper()
				answer, err := runAgentToolOn(t, s, "box", sid, "report_to_supervisor", input)
				if err != nil {
					t.Fatalf("report %+v: %v (%s)", input, err, answer)
				}
				return answer
			}

			s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: sid})
			w.message("user", "Tidy the picnic checklist and report back.")
			answer := report(full)
			if !strings.HasPrefix(answer, "Full report receipt: "+todoID+" ") {
				t.Fatalf("answer %q, want the hub's receipt for the task on its first line", answer)
			}
			w.call("toolu_1", full)
			if tc.late {
				w.message("user", "Is the checklist handed in?")
				w.answer("toolu_1", answer)
				w.say(confirmation)
				w.end()
			} else {
				w.answer("toolu_1", answer)
				w.say(body)
				w.end()
				w.message("user", "Is the checklist handed in?")
				if again := report(plain); strings.Contains(again, "Full report receipt") {
					t.Fatalf("answer %q to a report without the field, want no receipt", again)
				}
				w.call("toolu_2", plain)
				w.answer("toolu_2", "Reported to your supervisor.")
				w.say(confirmation)
				w.end()
			}
			reportID := w.serve(body)
			if tc.late == (reportID != "") {
				t.Fatalf("the report's message is %q in the page, late %v", reportID, tc.late)
			}

			runDoneCheck(t, s, todoID)
			if res, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
				"todo_id": todoID, "verdict": "accepted", "note": "Checked the list", "reason": "The checklist is regrouped as asked.",
				"user_check": tc.userCheck, "checks": acceptChecks(),
			}); err != nil {
				t.Fatalf("task_review accepted: %v (%s)", err, res)
			}
			links := acceptedLinks(t, s, todoID)
			if !tc.linked {
				if len(links) != 0 {
					t.Fatalf("links %+v, want none", links)
				}
				return
			}
			if len(links) != 1 || links[0].Kind != proto.TodoCardLinkKindReport || !strings.Contains(links[0].Label, "Picnic checklist: what changed") ||
				strings.Contains(links[0].Label, "sunscreen") {
				t.Fatalf("links %+v, want one link to the report, labelled with its first line only", links)
			}
			at, err := url.Parse(links[0].URL)
			if err != nil || !strings.HasPrefix(links[0].URL, "https://hub.example.com/s/box/"+sid+"?") || at.Query().Get("at") != reportID {
				t.Errorf("link %q, want it to open message %q of the Agent's conversation, not the confirmation after it", links[0].URL, reportID)
			}
		})
	}
}
