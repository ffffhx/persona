package kb

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
)

func TestTopTagsLexicographicOrderStableAcrossCounts(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &Engine{Store: store}

	// Initially "zeta" has count 2 and "alpha" has count 1.
	for _, c := range []*Chat{
		{ID: "c1", Name: "C1", Tagging: Tagging{Tags: []string{"zeta", "alpha"}}},
		{ID: "c2", Name: "C2", Tagging: Tagging{Tags: []string{"zeta"}}},
		{ID: "c3", Name: "C3", Tagging: Tagging{Tags: []string{"mid"}}},
	} {
		if err := store.PutChat(c); err != nil {
			t.Fatal(err)
		}
	}
	first := eng.TopTags(3)
	want := []string{"alpha", "mid", "zeta"}
	if !slices.Equal(first, want) {
		t.Fatalf("TopTags(3) before count flip = %v, want %v", first, want)
	}

	// Flip counts so "alpha" > "mid" > "zeta"; the top-3 set is unchanged so order must stay identical.
	for _, c := range []*Chat{
		{ID: "c4", Name: "C4", Tagging: Tagging{Tags: []string{"alpha", "mid"}}},
		{ID: "c5", Name: "C5", Tagging: Tagging{Tags: []string{"alpha", "mid"}}},
		{ID: "c6", Name: "C6", Tagging: Tagging{Tags: []string{"alpha"}}},
	} {
		if err := store.PutChat(c); err != nil {
			t.Fatal(err)
		}
	}
	second := eng.TopTags(3)
	if !slices.Equal(second, want) {
		t.Fatalf("TopTags(3) after count flip = %v, want %v", second, want)
	}

	// TopTags(2) still picks the top 2 by frequency ("alpha", "mid"), sorted lexicographically.
	top2 := eng.TopTags(2)
	if !slices.Equal(top2, []string{"alpha", "mid"}) {
		t.Fatalf("TopTags(2) = %v, want [alpha mid]", top2)
	}
}

func TestPinnedPeopleDeterministicOrder(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &Engine{Store: store}

	for _, p := range []*Person{
		{ID: "p3", Name: "Zoe", Pinned: "Lead"},
		{ID: "p1", Name: "Alice", Pinned: "B-note"},
		{ID: "p2", Name: "Alice", Pinned: "A-note"},
		{ID: "p4", Name: "Bob", Pinned: ""},
	} {
		if err := store.PutPerson(p); err != nil {
			t.Fatal(err)
		}
	}

	gotA := eng.pinnedPeople([]string{"p3", "p1", "p2", "p4"})
	gotB := eng.pinnedPeople([]string{"p2", "p4", "p3", "p1"})
	want := []prompts.KBPinnedPerson{
		{Name: "Alice", Pinned: "A-note"},
		{Name: "Alice", Pinned: "B-note"},
		{Name: "Zoe", Pinned: "Lead"},
	}
	if !slices.Equal(gotA, want) || !slices.Equal(gotB, want) {
		t.Fatalf("pinnedPeople mismatch:\nA=%+v\nB=%+v\nwant=%+v", gotA, gotB, want)
	}
}

func TestProjectMomentsAndInputsDeterministicOrder(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &Engine{Store: store}
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	for _, m := range []*MomentPost{
		{ID: "m_b", Text: "Post B", CommentCount: 3, At: now},
		{ID: "m_a", Text: "Post A", CommentCount: 3, At: now},
		{ID: "m_top", Text: "Post Top", CommentCount: 5, At: now},
	} {
		if err := store.PutMomentPost(m, nil); err != nil {
			t.Fatal(err)
		}
	}
	for i, cid := range []string{"chat_z", "chat_a"} {
		if err := store.PutChat(&Chat{ID: cid, Name: cid, CompressedAt: now.Add(time.Duration(i) * time.Minute)}); err != nil {
			t.Fatal(err)
		}
		if err := store.PutSummary(KindChat, cid, "summary "+cid); err != nil {
			t.Fatal(err)
		}
	}

	p1 := &Project{
		Slug:    "proj-a",
		Name:    "Project A",
		Status:  "active",
		Aliases: []string{"zeta-alias", "alpha-alias"},
		Chats:   []string{"chat_z", "chat_a"},
		Moments: []ProjectMoment{{ID: "m_b"}, {ID: "m_a"}, {ID: "m_top"}},
	}
	p2 := &Project{
		Slug:    "proj-a",
		Name:    "Project A",
		Status:  "active",
		Aliases: []string{"alpha-alias", "zeta-alias"},
		Chats:   []string{"chat_a", "chat_z"},
		Moments: []ProjectMoment{{ID: "m_a"}, {ID: "m_top"}, {ID: "m_b"}},
	}

	in1 := eng.projectInput(p1)
	in2 := eng.projectInput(p2)
	if !slices.Equal(in1.Aliases, []string{"alpha-alias", "zeta-alias"}) {
		t.Fatalf("projectInput aliases = %v", in1.Aliases)
	}
	if len(in1.Chats) != 2 || in1.Chats[0].ID != "chat_a" || in1.Chats[1].ID != "chat_z" {
		t.Fatalf("projectInput chats = %+v (want most recently summarized first)", in1.Chats)
	}
	if len(in1.Moments) != 3 || in1.Moments[0].ID != "m_top" || in1.Moments[1].ID != "m_a" || in1.Moments[2].ID != "m_b" {
		t.Fatalf("projectMomentsForPrompt order = %+v", in1.Moments)
	}
	if prompts.RenderKBProjectInput(in1.KBProjectInput) != prompts.RenderKBProjectInput(in2.KBProjectInput) {
		t.Fatalf("RenderKBProjectInput differed across input order permutations")
	}

	if err := store.PutProject(p1); err != nil {
		t.Fatal(err)
	}
	kp := eng.knownProjects("")
	if len(kp) != 1 || !slices.Equal(kp[0].Aliases, []string{"alpha-alias", "zeta-alias"}) {
		t.Fatalf("knownProjects aliases = %+v", kp)
	}
}

func TestTopicRefsDeterministicOrderAcrossPointCounts(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &Engine{Store: store}

	for _, tp := range []*Topic{
		{Slug: "t-zeta", Name: "Zeta", Points: 10, Aliases: []string{"z2", "z1"}},
		{Slug: "t-alpha", Name: "Alpha", Points: 2, Aliases: []string{"a2", "a1"}},
	} {
		if err := store.putEntity(KindTopic, tp.Slug, tp, &tp.Tagging, true); err != nil {
			t.Fatal(err)
		}
	}
	first := eng.topicRefs()
	if len(first) != 2 || first[0].Name != "Alpha" || first[1].Name != "Zeta" {
		t.Fatalf("topicRefs before count flip = %+v", first)
	}
	if !slices.Equal(first[0].Aliases, []string{"a1", "a2"}) || !slices.Equal(first[1].Aliases, []string{"z1", "z2"}) {
		t.Fatalf("topicRefs aliases not sorted: %+v", first)
	}

	// Flip point counts so Alpha has more points than Zeta; prefix order must remain Alpha then Zeta.
	tpAlpha := &Topic{Slug: "t-alpha", Name: "Alpha", Points: 50, Aliases: []string{"a1", "a2"}}
	if err := store.putEntity(KindTopic, tpAlpha.Slug, tpAlpha, &tpAlpha.Tagging, true); err != nil {
		t.Fatal(err)
	}
	second := eng.topicRefs()
	if len(second) != 2 || second[0].Name != "Alpha" || second[1].Name != "Zeta" {
		t.Fatalf("topicRefs after count flip = %+v", second)
	}
}
