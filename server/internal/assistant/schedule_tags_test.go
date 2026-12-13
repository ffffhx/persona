package assistant

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestTaskTagsNormalization(t *testing.T) {
	for _, tc := range []struct {
		name     string
		in, want []string
		invalid  bool
	}{
		{"missing", nil, []string{}, false},
		{"trim and deduplicate", []string{" work ", "", "巡检", "work", "Work", "  "}, []string{"work", "巡检", "Work"}, false},
		{"unicode boundary", []string{strings.Repeat("巡", 64)}, []string{strings.Repeat("巡", 64)}, false},
		{"too long", []string{strings.Repeat("巡", 65)}, nil, true},
		{"too many", strings.Fields("a b c d e f g h i j k l m n o p q"), nil, true},
		{"count after normalization", strings.Fields("a b c d e f g h i j k l m n o p p p"), strings.Fields("a b c d e f g h i j k l m n o p"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := normalizeTaskTags(tc.in)
			if (err != nil) != tc.invalid || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v, %v; want %v (invalid %v)", got, err, tc.want, tc.invalid)
			}
		})
	}
}

func TestTaskTagsRoutesAndSparseEdit(t *testing.T) {
	store := &memStore{}
	tasks := []Task{
		{ID: "tagged", Title: "Tagged", Prompt: "Summarize", Repeat: repeatDaily, Time: "09:00", Enabled: true, Tags: []string{"work"}},
		{ID: "legacy", Title: "Legacy", Prompt: "Summarize", Repeat: repeatDaily, Time: "09:00", Enabled: true},
	}
	if err := store.PutSetting(t.Context(), tasksKey, tasks); err != nil {
		t.Fatal(err)
	}
	s := newServiceOn(t, readyHub(), store)

	for _, tc := range []struct {
		query string
		count int
	}{{"", 2}, {"?tag=work", 1}, {"?tag=missing", 0}, {"?tag=%20work%20", 1}, {"?tag=Work", 0}} {
		w := scheduleRequest(s, http.MethodGet, "tasks"+tc.query, "")
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", tc.query, w.Code, w.Body)
		}
		var body struct {
			Tasks []Task `json:"tasks"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if len(body.Tasks) != tc.count {
			t.Fatalf("%s: got %d tasks (%s)", tc.query, len(body.Tasks), w.Body)
		}
		for _, task := range body.Tasks {
			if task.Tags == nil {
				t.Fatal("legacy tags must serialize as empty array")
			}
		}
	}

	const base = `"title":"Tagged","prompt":"Summarize","repeat":"daily","time":"09:00","enabled":true`
	for _, tc := range []struct {
		body   string
		status int
		want   []string
	}{
		{`{` + base + `,"tags":[" updated ","updated"]}`, http.StatusOK, []string{"updated"}},
		// Omitting tags preserves existing tags (legacy client compatibility).
		{`{"title":"Metadata edit","prompt":"Summarize","repeat":"daily","time":"09:00","enabled":true}`, http.StatusOK, []string{"updated"}},
		{`{` + base + `,"tags":[]}`, http.StatusOK, []string{}},
		{`{` + base + `,"tags":null}`, http.StatusOK, []string{}},
		{`{` + base + `,"tags":"invalid"}`, http.StatusBadRequest, nil},
		{`{` + base + `,"tags":["` + strings.Repeat("x", 65) + `"]}`, http.StatusBadRequest, nil},
		{`{` + base + `,"tags":["final"]}`, http.StatusOK, []string{"final"}},
	} {
		w := scheduleRequest(s, http.MethodPut, "tasks/tagged", tc.body)
		if w.Code != tc.status {
			t.Fatalf("PUT %s: got %d %s, want %d", tc.body, w.Code, w.Body, tc.status)
		}
		if tc.status == http.StatusOK {
			got, ok := taskByID(s, "tagged")
			if !ok || !reflect.DeepEqual(got.Tags, tc.want) {
				t.Fatalf("PUT %s: tags = %v, want %v", tc.body, got.Tags, tc.want)
			}
		}
	}

	create := scheduleRequest(s, http.MethodPost, "tasks", `{"title":"New task","prompt":"Summarize","repeat":"daily","time":"09:00","enabled":true,"tags":[" new ","new"]}`)
	if create.Code != http.StatusOK {
		t.Fatalf("POST: %d %s", create.Code, create.Body)
	}
	var created struct {
		Task Task `json:"task"`
	}
	if err := json.Unmarshal(create.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(created.Task.Tags, []string{"new"}) {
		t.Fatalf("created tags = %v, want [new]", created.Task.Tags)
	}
}

func TestToolScheduleRoutineAndFollowupTags(t *testing.T) {
	s, _, _ := scheduleStorageFixture(t)

	out, err := s.toolScheduleRoutine(t.Context(), "m1", "chat1", json.RawMessage(`{"title":"Morning","prompt":"Check status","time":"09:00","tags":[" work ","daily","work"]}`))
	if err != nil {
		t.Fatalf("toolScheduleRoutine create: %v (%s)", err, out)
	}
	views := s.tasksView(t.Context(), nil)
	var created Task
	for _, v := range views {
		if v.Title == "Morning" {
			created = v
			break
		}
	}
	if !reflect.DeepEqual(created.Tags, []string{"work", "daily"}) {
		t.Fatalf("routine tags = %v, want [work daily]", created.Tags)
	}

	// Updating without tags preserves them; updating with [] clears them.
	if _, err := s.toolScheduleRoutine(t.Context(), "m1", "chat1", json.RawMessage(`{"id":"`+created.ID+`","title":"Morning 2"}`)); err != nil {
		t.Fatalf("toolScheduleRoutine keep tags: %v", err)
	}
	if got, _ := taskByID(s, created.ID); !reflect.DeepEqual(got.Tags, []string{"work", "daily"}) {
		t.Fatalf("tags after omit = %v, want [work daily]", got.Tags)
	}
	if _, err := s.toolScheduleRoutine(t.Context(), "m1", "chat1", json.RawMessage(`{"id":"`+created.ID+`","tags":[]}`)); err != nil {
		t.Fatalf("toolScheduleRoutine clear tags: %v", err)
	}
	if got, _ := taskByID(s, created.ID); len(got.Tags) != 0 {
		t.Fatalf("tags after clear = %v, want empty", got.Tags)
	}

	// Followup accepts tags too.
	if _, err := s.toolScheduleFollowup(t.Context(), "m1", "chat1", json.RawMessage(`{"at":"30m","title":"Check PR","prompt":"Check PR status","tags":[" pr ","ci"]}`)); err != nil {
		t.Fatalf("toolScheduleFollowup tags: %v", err)
	}
	var fu Task
	for _, v := range s.tasksView(t.Context(), nil) {
		if v.Title == "Check PR" {
			fu = v
			break
		}
	}
	if !reflect.DeepEqual(fu.Tags, []string{"pr", "ci"}) {
		t.Fatalf("followup tags = %v, want [pr ci]", fu.Tags)
	}
}
