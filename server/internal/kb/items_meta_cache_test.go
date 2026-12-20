package kb

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestItemMetaCacheHitsAndDeepCopy(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	for i := range 3 {
		it := &Item{
			Kind:     KindDoc,
			Source:   "feishu",
			ID:       fmt.Sprintf("doc-%d", i),
			Title:    fmt.Sprintf("Doc %d", i),
			URL:      fmt.Sprintf("https://example.com/d/%d", i),
			At:       now.Add(time.Duration(i) * time.Minute),
			Seen:     now,
			Projects: []string{"proj-a"},
			Signals:  []string{"owned"},
			Tagging: Tagging{
				Importance: "P1",
				Relevance:  80,
				Tags:       []string{"alpha", "beta"},
				Provenance: map[string]Provenance{"title": {By: "ext:demo", Evidence: []Evidence{{Chat: "c1", Day: "2026-12-20", N: 1}}}},
				Excluded:   map[string][]string{"projects": {"proj-x"}},
			},
		}
		if err := st.PutItem(it); err != nil {
			t.Fatal(err)
		}
	}

	first := st.Items(KindDoc)
	if len(first) != 3 {
		t.Fatalf("first Items = %d, want 3", len(first))
	}
	if reads := st.itemMeta.reads.Load(); reads != 3 {
		t.Fatalf("first scan reads = %d, want 3", reads)
	}

	// Mutating returned slices/maps must not corrupt cached entries.
	first[0].Tags[0] = "mutated"
	first[0].Projects[0] = "mutated"
	first[0].Signals[0] = "mutated"
	first[0].Provenance["title"] = Provenance{By: "evil"}
	first[0].Excluded["projects"][0] = "evil"

	second := st.Items(KindDoc)
	if len(second) != 3 {
		t.Fatalf("second Items = %d, want 3", len(second))
	}
	if reads := st.itemMeta.reads.Load(); reads != 3 {
		t.Fatalf("second scan should hit cache: reads = %d, want 3", reads)
	}
	if second[0].Tags[0] != "alpha" || second[0].Projects[0] != "proj-a" ||
		second[0].Signals[0] != "owned" || second[0].Provenance["title"].By != "ext:demo" ||
		second[0].Excluded["projects"][0] != "proj-x" {
		t.Fatalf("cached entry mutated by caller: %+v", second[0])
	}
}

func TestItemMetaCacheInvalidation(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	it := &Item{Kind: KindDoc, ID: "doc-1", Title: "Title AAAA", At: now, Seen: now, Tagging: Tagging{Tags: []string{"t1"}}}
	if err := st.PutItem(it); err != nil {
		t.Fatal(err)
	}
	got := st.Items(KindDoc)
	if len(got) != 1 || got[0].Title != "Title AAAA" {
		t.Fatalf("initial read: %+v", got)
	}

	// In-process PutItem drops the cached entry.
	it.Title = "Title BBBB"
	if err := st.PutItem(it); err != nil {
		t.Fatal(err)
	}
	got = st.Items(KindDoc)
	if len(got) != 1 || got[0].Title != "Title BBBB" {
		t.Fatalf("after PutItem: %+v", got)
	}

	// External same-size atomic replacement changes inode/mtime and must be observed.
	path := st.entityPath(KindDoc, "doc-1")
	ext := *it
	ext.Title = "Title CCCC"
	raw, err := json.Marshal(ext)
	if err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(filepath.Dir(path), ".replace-tmp")
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(tmp, future, future)
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
	got = st.Items(KindDoc)
	if len(got) != 1 || got[0].Title != "Title CCCC" {
		t.Fatalf("after external replacement: %+v", got)
	}

	// Removing an expired doc drops the cache entry and removes it from Items.
	old := now.AddDate(0, 0, -40)
	it.At = old
	it.Seen = old
	if err := st.PutItem(it); err != nil {
		t.Fatal(err)
	}
	if len(st.Items(KindDoc)) != 1 {
		t.Fatal("expected doc before expiry")
	}
	if !st.removeExpiredDoc("doc-1", now, 30) {
		t.Fatal("expected removeExpiredDoc to remove doc-1")
	}
	if got := st.Items(KindDoc); len(got) != 0 {
		t.Fatalf("expired doc stayed in Items: %+v", got)
	}
}

func TestItemMetaCacheBoundsAndConcurrency(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st.SetItemMetaCacheLimits(16, 16*4096)
	now := time.Now().UTC().Truncate(time.Second)
	for i := range 32 {
		if err := st.PutItem(&Item{Kind: KindDoc, ID: fmt.Sprintf("d-%02d", i), Title: fmt.Sprintf("Doc %d", i), At: now, Seen: now}); err != nil {
			t.Fatal(err)
		}
	}

	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for step := range 10 {
				items := st.Items(KindDoc)
				if len(items) != 32 {
					t.Errorf("worker %d step %d: len=%d, want 32", worker, step, len(items))
					return
				}
				if worker == 0 && step%3 == 0 {
					_ = st.PutItem(&Item{Kind: KindDoc, ID: "d-00", Title: fmt.Sprintf("Doc 0 rev %d", step), At: now, Seen: now})
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestListContextCancellationAndTaggedFilter(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}
	now := time.Now().UTC().Truncate(time.Second)
	for i := range 4 {
		tags := []string{"common"}
		if i%2 == 0 {
			tags = append(tags, "even")
		}
		if err := st.PutItem(&Item{
			Kind: KindDoc, ID: fmt.Sprintf("doc-%d", i), Title: fmt.Sprintf("Doc %d", i),
			At: now.Add(time.Duration(i) * time.Minute), Seen: now, Tagging: Tagging{Tags: tags},
		}); err != nil {
			t.Fatal(err)
		}
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := st.ItemsContext(canceled, KindDoc); !IsCanceled(err) {
		t.Fatalf("canceled ItemsContext err = %v, want canceled", err)
	}
	if _, err := e.ListContext(canceled, KindDoc, ""); !IsCanceled(err) {
		t.Fatalf("canceled ListContext err = %v, want canceled", err)
	}
	if reads := st.itemMeta.reads.Load(); reads != 0 {
		t.Fatalf("canceled scan should not read item files: reads = %d", reads)
	}

	all, err := e.ListContext(context.Background(), KindDoc, "")
	if err != nil || len(all) != 4 {
		t.Fatalf("ListContext all = %d, err = %v", len(all), err)
	}
	even := Tagged(all, "even")
	direct := e.List(KindDoc, "even")
	if len(even) != 2 || !slices.EqualFunc(even, direct, func(a, b Entry) bool { return a.ID == b.ID }) {
		t.Fatalf("Tagged mismatch: got %+v, want %+v", even, direct)
	}
}
