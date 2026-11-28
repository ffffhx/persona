package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// A cancelled DB operation exercises the real HTTP failure path before the receipt commits.
type unavailableReceipt struct{ *db.DB }

func (s unavailableReceipt) ReadTaskResult(ctx context.Context, todo, result string) (bool, error) {
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	return s.DB.ReadTaskResult(ctx, todo, result)
}

type resultCase struct {
	ID    string
	Input struct {
		R, Ack, Historical []string
		Ops                [][]any
	}
}

// The Web matrix consumes this projection of real GET /todos replies. Only the
// random UUIDs are replaced by fixture aliases, after checking their ownership.
func TestSidebarResultMatrix(t *testing.T) {
	const fixtures = "../../../web/src/lib/"
	raw, err := os.ReadFile(fixtures + "sidebar-task-cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []resultCase
	if err = json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	d := todoTestDB(t)
	trace := map[string][]db.TaskResult{}
	for _, c := range cases {
		if len(c.Input.Historical) == 0 && (len(c.Input.Ops) == 0 || c.Input.Ops[0][0] == "partial_refresh") {
			continue
		}
		t.Run(c.ID, func(t *testing.T) {
			e := newTodoEnv(t, d)
			task := e.create(c.ID)
			ctx := t.Context()
			epoch := task.CreatedAt
			at := epoch.Add(time.Millisecond)
			ids := map[string]string{}
			publish := func(alias string) {
				t.Helper()
				if err := d.PublishTaskResult(ctx, task.ID, epoch, alias, at, db.TaskResult{Machine: "M", Session: alias[:1], Item: alias, Text: alias}); err != nil {
					t.Fatal(err)
				}
				rs, err := d.CurrentTaskResults(ctx, []string{task.ID})
				if err != nil {
					t.Fatal(err)
				}
				for _, r := range rs[task.ID] {
					if r.Item == alias {
						ids[alias] = r.ID
					}
				}
				if ids[alias] == "" {
					t.Fatalf("missing publication %s", alias)
				}
				at = at.Add(time.Millisecond)
			}
			read := func(service *todoEnv, alias string, code int) {
				t.Helper()
				w := service.do("PUT", "/api/v1/todos/"+task.ID+"/results/"+ids[alias]+"/seen", "")
				if w.Code != code {
					t.Fatalf("read %s: %d, want %d: %s", alias, w.Code, code, w.Body)
				}
			}
			snapshot := func() []db.TaskResult {
				t.Helper()
				var page todosList
				if err := json.Unmarshal(e.must("GET", "/api/v1/todos", "").Body.Bytes(), &page); err != nil {
					t.Fatal(err)
				}
				for _, row := range page.Todos {
					if row.ID != task.ID || row.TaskResults == nil {
						continue
					}
					out := []db.TaskResult{}
					for _, r := range *row.TaskResults {
						if ids[r.Item] != r.ID {
							t.Fatalf("result belongs to another publication: %+v", r)
						}
						r.ID = r.Item
						out = append(out, r)
					}
					slices.SortFunc(out, func(a, b db.TaskResult) int { return strings.Compare(a.ID, b.ID) })
					return out
				}
				t.Fatal("missing task")
				return nil
			}
			for _, alias := range append(slices.Clone(c.Input.Historical), c.Input.R...) {
				publish(alias)
			}
			for _, alias := range c.Input.Ack {
				read(e, alias, http.StatusOK)
			}
			if len(c.Input.Historical) > 0 {
				before := snapshot()
				if len(before) != len(c.Input.Historical) || !before[0].Seen {
					t.Fatal("historical result was not stored and read")
				}
				e.must("PATCH", "/api/v1/todos/"+task.ID, `{"done":true}`)
				e.must("PATCH", "/api/v1/todos/"+task.ID, `{"done":false}`)
			}
			for _, op := range c.Input.Ops {
				alias := ""
				if len(op) > 1 {
					alias, _ = op[1].(string)
				}
				switch op[0] {
				case "display":
					if ids[alias] == "" {
						t.Fatal("unknown display")
					}
				case "ack", "commit_response_lost":
					read(e, alias, http.StatusOK) // the response body is discarded
				case "publish":
					publish(alias)
				case "write_failed":
					read(newTodoEnv(t, unavailableReceipt{d}), alias, http.StatusServiceUnavailable)
					for _, r := range snapshot() {
						if r.ID == alias && r.Seen {
							t.Fatal("failed write acknowledged")
						}
					}
				case "restart":
					reopened, err := db.Open(ctx, os.Getenv("PERSONA_TEST_DATABASE_URL"), db.ManagerSet)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(reopened.Close)
					e = &todoEnv{t: t, s: newServiceOn(t, e.f, reopened), f: e.f}
				case "refresh":
					snapshot()
				default:
					t.Fatalf("unknown operation %v", op)
				}
			}
			trace[c.ID] = snapshot()
		})
	}
	if t.Failed() {
		return
	}
	got, err := json.MarshalIndent(trace, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	want, err := os.ReadFile(fixtures + "sidebar-result-snapshots.json")
	if err != nil || string(got) != string(want) {
		t.Fatalf("Web fixture differs from the PostgreSQL/HTTP trace: %v", err)
	}
}
