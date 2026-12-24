package tray

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The shared cases (spec/fixtures/entries/README.md): the web, Android and Apple replay cases.json; the web and this
// package replay the tray of both files.
const (
	entriesCases = "../../../../spec/fixtures/entries/cases.json"
	trayCases    = "../../../../spec/fixtures/entries/tray/cases.json"
)

type fixtureCase struct {
	Name     string                  `json:"name"`
	Input    assistantwire.TrayInput `json:"input"`
	Expected struct {
		NeedsYou []string                               `json:"needs_you"`
		Running  []string                               `json:"running"`
		Shelved  []string                               `json:"shelved"`
		Review   []string                               `json:"web_review"`
		Parked   []string                               `json:"web_parked"`
		Verify   []string                               `json:"web_verify"`
		Finished []string                               `json:"finished"`
		Tray     *assistantwire.ConversationTrayEntries `json:"tray"`
	} `json:"expected"`
}

func readCases(t *testing.T, path string) []fixtureCase {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Version int           `json:"version"`
		Cases   []fixtureCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	if f.Version != 1 || len(f.Cases) == 0 {
		t.Fatalf("%s: version %d, %d cases", path, f.Version, len(f.Cases))
	}
	return f.Cases
}

func keys(rows []*row) []string {
	out := []string{}
	for _, r := range rows {
		out = append(out, r.key)
	}
	return out
}

// TestTheTrayIsTheWebsTray replays every case's tray: each entry's rows, roots, uncounted and fresh rows and number.
func TestTheTrayIsTheWebsTray(t *testing.T) {
	for _, path := range []string{entriesCases, trayCases} {
		for _, c := range readCases(t, path) {
			t.Run(c.Name, func(t *testing.T) {
				if c.Expected.Tray == nil {
					t.Fatal("the case has no expected.tray")
				}
				got := Sort(c.Input, time.UTC)
				if !jsonEqual(t, got, *c.Expected.Tray) {
					g, _ := json.Marshal(got)
					w, _ := json.Marshal(c.Expected.Tray)
					t.Errorf("tray\n got  %s\n want %s", g, w)
				}
			})
		}
	}
}

// TestTheSplitIsTheWebsSplit replays the cases' entries as the web reads them: Needs you, In progress and its shelved
// rows without what the web lists under Persona reviewing, Parked and To verify, and Finished.
func TestTheSplitIsTheWebsSplit(t *testing.T) {
	for _, c := range readCases(t, entriesCases) {
		t.Run(c.Name, func(t *testing.T) {
			in := c.Input
			b := newBook(pointers(in.Sessions), in.Interactions, in.Now, in.SideFold)
			e := b.splitAnalysis(&in, time.UTC, Analyze(in.Todos, in.Now))
			web := slices.Concat(c.Expected.Review, c.Expected.Parked, c.Expected.Verify)
			shared := func(list []string) []string {
				out := []string{}
				for _, k := range list {
					if !slices.Contains(web, k) {
						out = append(out, k)
					}
				}
				return out
			}
			for _, check := range []struct {
				name      string
				got, want []string
			}{
				{"needs you", keys(e.needsYou), shared(c.Expected.NeedsYou)},
				{"running", keys(e.running), shared(c.Expected.Running)},
				{"shelved", keys(e.shelved), shared(c.Expected.Shelved)},
				{"review", keys(e.review), orEmpty(c.Expected.Review)},
				{"parked", keys(e.parked), orEmpty(c.Expected.Parked)},
				{"verify", keys(e.verify), orEmpty(c.Expected.Verify)},
				{"finished", keys(e.finished), orEmpty(c.Expected.Finished)},
			} {
				if !slices.Equal(check.got, check.want) {
					t.Errorf("%s: got %q, want %q", check.name, check.got, check.want)
				}
			}
		})
	}
}

func orEmpty(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}

// jsonEqual compares two values as the wire writes them.
func jsonEqual(t *testing.T, a, b any) bool {
	t.Helper()
	ja, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	jb, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	return string(ja) == string(jb)
}

// TestAnEntryListsAtMostItsBound keeps each list to rowsMost and counts the rest in more.
func TestAnEntryListsAtMostItsBound(t *testing.T) {
	e := &assistantwire.ConversationTrayEntry{N: 250}
	for range 250 {
		e.Rows = append(e.Rows, assistantwire.ConversationTrayRow{Key: "task:t"})
	}
	for range 210 {
		e.Shelved = append(e.Shelved, assistantwire.ConversationTrayRow{Key: "task:s"})
	}
	bound(e)
	if len(e.Rows) != rowsMost || len(e.Shelved) != rowsMost || e.More != 60 || e.N != 250 {
		t.Fatalf("rows %d, shelved %d, more %d, n %d", len(e.Rows), len(e.Shelved), e.More, e.N)
	}
}

// TestLocaleCompareIsTheWebsOrder pins the ASCII order the web's localeCompare gives the ids it breaks ties with: the
// list as Node (en-US) sorts it.
func TestLocaleCompareIsTheWebsOrder(t *testing.T) {
	ordered := []string{"a b", "a_b", "a-b", "a:1", "a.b", "a/b", "a#b", "a~b", "a$b", "a1", "ab", "aB", "Ab", "b", "plan:p:0", "task:t"}
	for i := range ordered {
		for j := range ordered {
			if got := sign(int64(localeCompare(ordered[i], ordered[j]))); got != sign(int64(i-j)) {
				t.Errorf("localeCompare(%q, %q) = %d, want %d", ordered[i], ordered[j], got, sign(int64(i-j)))
			}
		}
	}
}

// TestCancelledTaskLingeringWorkingAgentExcludedFromProgress guards against cancelled tasks' lingering working Agents
// leaking into dockAgents and inflating the Progress badge count, while keeping fresh manual turns started strictly
// after cancellation visible.
func TestCancelledTaskLingeringWorkingAgentExcludedFromProgress(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	yesterday := now.Add(-20 * time.Hour)
	beforeCancel := yesterday.Add(-time.Hour)
	afterCancel := now.Add(-5 * time.Minute)

	agedCancelled := proto.Session{
		MachineID: "mac", SessionID: "w-aged-cancelled", Title: "Old cancelled worker",
		State: stateWorking, Status: "working", BackgroundWorking: true, UpdatedAt: beforeCancel, StateSince: beforeCancel,
	}
	agedCancelled.SetCompletedTodo(&proto.TodoRef{ID: "t-pruned", Title: "Pruned cancelled task", Cancelled: true, ClosedAt: yesterday})

	// Hub restarted after cancellation, resetting volatile StateSince to afterCancel while session UpdatedAt stayed pre-cancel.
	restartedZombie := proto.Session{
		MachineID: "mac", SessionID: "w-restarted-zombie", Title: "Hub-restarted zombie",
		State: stateWorking, Status: "working", BackgroundWorking: true, UpdatedAt: beforeCancel, StateSince: afterCancel,
	}
	restartedZombie.SetCompletedTodo(&proto.TodoRef{ID: "t-cancelled", Title: "Cancelled task", Cancelled: true, ClosedAt: yesterday})

	reboundManual := proto.Session{
		MachineID: "mac", SessionID: "w-rebound", Title: "Rebound worker",
		State: stateWorking, Status: "working", UpdatedAt: now, StateSince: now,
		Todo: &proto.TodoRef{ID: "t-manual", Title: "Manual follow-up"},
	}

	// Owner later sent a fresh manual turn directly to a session whose prior task was cancelled (todo still in list).
	freshManualInList := proto.Session{
		MachineID: "mac", SessionID: "w-fresh-manual", Title: "Fresh manual turn on cancelled session",
		State: stateWorking, Status: "working", UpdatedAt: afterCancel, StateSince: afterCancel,
	}
	freshManualInList.SetCompletedTodo(&proto.TodoRef{ID: "t-cancelled-manual", Title: "Cancelled task", Cancelled: true, ClosedAt: yesterday})

	// Owner later sent a fresh manual turn directly to a pruned cancelled-task session (only CompletedTodo present).
	freshManualPruned := proto.Session{
		MachineID: "mac", SessionID: "w-fresh-pruned", Title: "Fresh manual turn on pruned cancelled session",
		State: stateWorking, Status: "working", UpdatedAt: afterCancel, StateSince: afterCancel,
	}
	freshManualPruned.SetCompletedTodo(&proto.TodoRef{ID: "t-pruned-old", Title: "Old cancelled task", Cancelled: true, ClosedAt: yesterday})

	baseInput := assistantwire.TrayInput{
		Conversation: "main-chat",
		Main:         "main-chat",
		Now:          now,
		Todos: []assistantwire.TrayTodo{
			{
				ID: "t-active", Title: "Active task", Origin: "main-chat", CreatedAt: now.Add(-time.Hour), UpdatedAt: now,
				Agents: []assistantwire.TrayAgent{{MachineID: "mac", SessionID: "w-active"}},
			},
			{
				ID: "t-cancelled", Title: "Cancelled task", Origin: "main-chat",
				CreatedAt: beforeCancel, UpdatedAt: yesterday, DoneAt: yesterday, CancelledAt: yesterday, DoneBy: "cancelled",
				Agents: []assistantwire.TrayAgent{
					{MachineID: "mac", SessionID: "w-zombie"},
					{MachineID: "mac", SessionID: "w-restarted-zombie"},
				},
			},
			{
				ID: "t-legacy-cancelled", Title: "Legacy review-cancelled task", Origin: "main-chat",
				CreatedAt: beforeCancel, UpdatedAt: yesterday, DoneAt: yesterday,
				Supervision: &assistantwire.TraySupervision{Supervisor: "main-chat", State: reviewCancelled},
				Agents:      []assistantwire.TrayAgent{{MachineID: "mac", SessionID: "w-legacy-zombie"}},
			},
		},
		Sessions: []proto.Session{
			{MachineID: "mac", SessionID: "w-active", Title: "Active worker", State: stateWorking, Status: "working", UpdatedAt: now, StateSince: now, Todo: &proto.TodoRef{ID: "t-active", Title: "Active task"}},
			{MachineID: "mac", SessionID: "w-zombie", Title: "Zombie worker", State: stateWorking, Status: "working", BackgroundWorking: true, UpdatedAt: now, StateSince: beforeCancel},
			{MachineID: "mac", SessionID: "w-legacy-zombie", Title: "Legacy zombie", State: stateWorking, Status: "working", UpdatedAt: yesterday, StateSince: beforeCancel},
			agedCancelled,
			restartedZombie,
		},
	}

	got := Sort(baseInput, time.UTC)
	if got.Running == nil {
		t.Fatal("expected running entry")
	}
	if got.Running.N != 1 || len(got.Running.Rows) != 1 || got.Running.Rows[0].Key != "task:t-active" {
		t.Fatalf("cancelled task lingering agents inflated Progress: n=%d rows=%+v", got.Running.N, got.Running.Rows)
	}

	// Fresh post-cancellation manual turns (both in-list and pruned), standalone hand-opened agents, and agents
	// actively rebound to an open manual todo must all stay visible and counted.
	withManual := baseInput
	withManual.Todos = append(slices.Clone(baseInput.Todos),
		assistantwire.TrayTodo{ID: "t-manual", Title: "Manual follow-up", CreatedAt: now, UpdatedAt: now},
		assistantwire.TrayTodo{
			ID: "t-cancelled-rebound", Title: "Old cancelled", Origin: "main-chat",
			CreatedAt: beforeCancel, UpdatedAt: yesterday, DoneAt: yesterday, CancelledAt: yesterday, DoneBy: "cancelled",
			Agents: []assistantwire.TrayAgent{{MachineID: "mac", SessionID: "w-rebound"}},
		},
		assistantwire.TrayTodo{
			ID: "t-cancelled-manual", Title: "Cancelled task", Origin: "main-chat",
			CreatedAt: beforeCancel, UpdatedAt: yesterday, DoneAt: yesterday, CancelledAt: yesterday, DoneBy: "cancelled",
			Agents: []assistantwire.TrayAgent{{MachineID: "mac", SessionID: "w-fresh-manual"}},
		},
	)
	withManual.Sessions = append(slices.Clone(baseInput.Sessions),
		proto.Session{MachineID: "mac", SessionID: "w-standalone", Title: "Manual agent", State: stateWorking, Status: "working", UpdatedAt: now, StateSince: now},
		reboundManual,
		freshManualInList,
		freshManualPruned,
	)
	gotManual := Sort(withManual, time.UTC)
	if gotManual.Running == nil || gotManual.Running.N != 5 {
		t.Fatalf("expected active + standalone + rebound + 2 fresh manual turns = 5, got n=%d rows=%+v", gotManual.Running.N, gotManual.Running.Rows)
	}
	var countedKeys []assistantwire.ConversationTrayRowKey
	for _, r := range gotManual.Running.Rows {
		if !r.Uncounted {
			countedKeys = append(countedKeys, r.Key)
		}
	}
	wantCounted := []assistantwire.ConversationTrayRowKey{
		"task:t-active",
		"agent:mac/w-rebound",
		"agent:mac/w-standalone",
		"agent:mac/w-fresh-manual",
		"agent:mac/w-fresh-pruned",
	}
	if !slices.Equal(countedKeys, wantCounted) {
		t.Fatalf("counted rows = %v, want %v (all rows=%+v)", countedKeys, wantCounted, gotManual.Running.Rows)
	}
}
