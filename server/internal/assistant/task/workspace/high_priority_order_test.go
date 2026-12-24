package workspace

import (
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestProjectLeadsEachSectionWithHighPriority(t *testing.T) {
	at := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	in := rows(
		// In progress: the high-priority to-do is the oldest and has the later sub-order, and still leads.
		&fakeRow{id: "p_new", section: assistantwire.TodoBoardSectionKeyInProgress, direction: "d1", createdAt: at.Add(2 * time.Hour)},
		&fakeRow{id: "p_high", section: assistantwire.TodoBoardSectionKeyInProgress, direction: "d1", createdAt: at, subOrder: 3, highPriority: true},
		&fakeRow{id: "p_mid", section: assistantwire.TodoBoardSectionKeyInProgress, direction: "d1", createdAt: at.Add(time.Hour)},
		// To do: two high-priority to-dos keep the newest-first order between themselves.
		&fakeRow{id: "t_new", section: assistantwire.TodoBoardSectionKeyTodo, direction: "d1", createdAt: at.Add(3 * time.Hour)},
		&fakeRow{id: "t_high_old", section: assistantwire.TodoBoardSectionKeyTodo, direction: "d1", createdAt: at, highPriority: true},
		&fakeRow{id: "t_high_new", section: assistantwire.TodoBoardSectionKeyTodo, direction: "d1", createdAt: at.Add(time.Hour), highPriority: true},
	)
	board := Project(in, map[string]string{"d1": "One"}, false, false, nil)

	// A high priority never lifts a to-do out of its section: all of In progress still comes before To do.
	want := ids("p_high", "p_new", "p_mid", "t_high_new", "t_high_old", "t_new")
	var tree []wireids.TodoID
	for _, n := range board.SidebarTree {
		tree = append(tree, n.TodoID)
	}
	if !reflect.DeepEqual(tree, want) {
		t.Fatalf("sidebar tree = %v, want %v", tree, want)
	}
	if len(board.DirectionGroups) != 1 || !reflect.DeepEqual(board.DirectionGroups[0].TodoIds, want) {
		t.Fatalf("direction groups = %+v, want one group ordered %v", board.DirectionGroups, want)
	}
}
