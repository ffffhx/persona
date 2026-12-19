package kb

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// TestProjectPromptStablePrefixOrder checks that kb.project places stable, large context
// (header, pinned facts, sorted related chats, moments) before per-call volatile sections
// (existing summary and sliding timeline), and that the entire prefix before "# 已有档案"
// stays byte-for-byte identical when summary, timeline, or global tag counts change.
func TestProjectPromptStablePrefixOrder(t *testing.T) {
	m := &captureModel{reply: `{}`}
	e := testEngine(t, m)
	st := e.Store
	at := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

	// Chats linked in non-alphabetical order, with tags whose counts will flip later.
	for _, c := range []*Chat{
		{ID: "lark-z", Kind: "group", Name: "Z群", Tagging: Tagging{Tags: []string{"后端", "测试"}}},
		{ID: "lark-a", Kind: "group", Name: "A群", Tagging: Tagging{Tags: []string{"前端", "测试"}}},
		{ID: "lark-m", Kind: "group", Name: "M群", Tagging: Tagging{Tags: []string{"测试"}}},
	} {
		if err := st.PutChat(c); err != nil {
			t.Fatal(err)
		}
		if err := st.PutSummary(KindChat, c.ID, "# "+c.Name+"\n\n稳定上下文"); err != nil {
			t.Fatal(err)
		}
	}
	_ = st.PutMomentPost(&MomentPost{ID: "m1", Author: "张三", Text: "讨论贴", CommentCount: 5, At: at}, nil)

	p := &Project{
		Slug:    "alpha",
		Name:    "Alpha 项目",
		Kind:    "long",
		Status:  "active",
		Aliases: []string{"别名Z", "别名A"},
		Chats:   []string{"lark-z", "lark-a", "lark-m"},
		Moments: []ProjectMoment{{ID: "m1", Note: "相关讨论", At: at}},
		Dirty:   true,
		Tagging: Tagging{Pinned: "这是只读的已确认事实", Tags: []string{"后端"}},
	}
	if err := st.PutProject(p); err != nil {
		t.Fatal(err)
	}
	_ = st.PutSummary(KindProject, "alpha", "# Alpha 项目\n\n第一版档案")
	_ = st.AppendLog("alpha", at, "Agent", "日志 1")

	if err := e.RefreshProjectNow(context.Background(), "alpha"); err != nil {
		t.Fatal(err)
	}
	first := m.calls[0][1]

	// Verify section order: header -> pinned -> related chats -> moments -> summary -> timeline.
	sections := []string{
		"已有标签：前端、后端、测试",
		"# 已确认的事实（只读，以此为准，不得改写）",
		"# 相关会话",
		"## lark-a",
		"## lark-m",
		"## lark-z",
		"# 相关公司圈",
		"# 已有档案",
		"# 最近的时间线",
	}
	prev := -1
	for _, sec := range sections {
		idx := strings.Index(first, sec)
		if idx < 0 {
			t.Fatalf("missing %q in prompt:\n%s", sec, first)
		}
		if idx <= prev {
			t.Fatalf("section %q at %d is not after previous section at %d:\n%s", sec, idx, prev, first)
		}
		prev = idx
	}
	if !strings.Contains(first, "别称：别名A、别名Z") {
		t.Fatalf("aliases not sorted:\n%s", first)
	}

	// Now mutate volatile fields (summary, timeline) AND flip global tag frequencies
	// (前端 now outnumbers 后端, while keeping the same top tag set).
	_ = st.PutSummary(KindProject, "alpha", "# Alpha 项目\n\n完全重写的第二版档案")
	_ = st.AppendLog("alpha", at.Add(time.Minute), "Agent", "日志 2")
	_ = st.PutChat(&Chat{ID: "lark-extra-1", Kind: "group", Name: "E1", Tagging: Tagging{Tags: []string{"前端"}}})
	_ = st.PutChat(&Chat{ID: "lark-extra-2", Kind: "group", Name: "E2", Tagging: Tagging{Tags: []string{"前端"}}})

	if err := e.RefreshProjectNow(context.Background(), "alpha"); err != nil {
		t.Fatal(err)
	}
	second := m.calls[1][1]

	prefix1, _, ok1 := strings.Cut(first, "# 已有档案")
	prefix2, _, ok2 := strings.Cut(second, "# 已有档案")
	if !ok1 || !ok2 {
		t.Fatal("missing # 已有档案 marker")
	}
	if prefix1 != prefix2 {
		t.Fatalf("stable prefix changed across project rewrites:\n--- first ---\n%s\n--- second ---\n%s", prefix1, prefix2)
	}
}

// TestTopicDistillPromptStablePrefixAcrossSources checks that kb.topics distill places the
// shared "# 已有主题" list at the start in deterministic name order so different sources share
// the exact same prefix even when topic point counts change.
func TestTopicDistillPromptStablePrefixAcrossSources(t *testing.T) {
	m := &topicModel{replies: []string{`{"points":[]}`}}
	e := testEngine(t, m)

	putTopic(t, e, &Topic{Slug: "t-b", Name: "Beta 主题", Aliases: []string{"B2", "B1"}, Note: "说明 B"}, topicFile{
		Points: []TopicPoint{{ID: "p1", Kind: "fact", Text: "1"}, {ID: "p2", Kind: "fact", Text: "2"}},
	})
	putTopic(t, e, &Topic{Slug: "t-a", Name: "Alpha 主题", Note: "说明 A"}, topicFile{
		Points: []TopicPoint{{ID: "p1", Kind: "fact", Text: "1"}},
	})
	quietProject(t, e, "p1", "第一条进展")
	quietProject(t, e, "p2", "第二条进展")

	if n := e.DistillTopics(context.Background(), 1); n != 1 {
		t.Fatalf("distilled %d, want 1", n)
	}
	// Flip point counts so Alpha now has more points than Beta.
	putTopic(t, e, &Topic{Slug: "t-a", Name: "Alpha 主题", Note: "说明 A"}, topicFile{
		Points: []TopicPoint{
			{ID: "p1", Kind: "fact", Text: "1"},
			{ID: "p2", Kind: "fact", Text: "2"},
			{ID: "p3", Kind: "fact", Text: "3"},
		},
	})
	if n := e.DistillTopics(context.Background(), 1); n != 1 {
		t.Fatalf("distilled %d, want 1", n)
	}

	if len(m.asked) != 2 {
		t.Fatalf("asked %d times, want 2", len(m.asked))
	}
	for i, prompt := range m.asked {
		idxTopics := strings.Index(prompt, "# 已有主题")
		idxAlpha := strings.Index(prompt, "- Alpha 主题")
		idxBeta := strings.Index(prompt, "- Beta 主题（B1、B2）")
		idxProject := strings.Index(prompt, "项目：")
		if idxTopics != 0 || idxAlpha <= idxTopics || idxBeta <= idxAlpha || idxProject <= idxBeta {
			t.Fatalf("call %d order wrong:\n%s", i+1, prompt)
		}
	}
	prefix1, _, _ := strings.Cut(m.asked[0], "项目：")
	prefix2, _, _ := strings.Cut(m.asked[1], "项目：")
	if prefix1 != prefix2 {
		t.Fatalf("shared topic prefix drifted across calls:\n--- 1 ---\n%s\n--- 2 ---\n%s", prefix1, prefix2)
	}
}

// TestTopicMergePromptStablePrefixAcrossMerges checks that kb.topics merge places volatile
// point count, reworded note, and new candidates AFTER the append-only existing points list,
// keeping the prefix through existing points byte-identical across merges.
func TestTopicMergePromptStablePrefixAcrossMerges(t *testing.T) {
	m := &topicModel{replies: []string{
		`{"note":"第一版说明","ops":[{"op":"add","from":["c1"],"kind":"fact","text":"第三条知识"}]}`,
		`{"note":"第二版说明","ops":[]}`,
	}}
	e := testEngine(t, m)
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	e.clock = func() time.Time { return now }

	putTopic(t, e, &Topic{
		Slug:    "kb",
		Name:    "知识库",
		Aliases: []string{"Z", "A"},
		Note:    "初始说明",
		Tagging: Tagging{Pinned: "只读事实"},
	}, topicFile{
		Next: 3,
		Points: []TopicPoint{
			{ID: "p1", Path: []string{"缓存"}, Kind: "fact", Text: "第一条知识", When: "2026-12-01"},
			{ID: "p2", Path: []string{"缓存"}, Kind: "fact", Text: "第二条知识", When: "2026-12-02"},
		},
		Pending: []TopicPoint{{Kind: "fact", Text: "候选 1", When: "2026-12-19"}},
	})

	if err := e.RefreshTopicNow(context.Background(), "kb"); err != nil {
		t.Fatal(err)
	}
	// Add a new candidate after p3 was added and Note changed to "第一版说明".
	e.Store.topicMu.Lock()
	topic, _ := e.Store.Topic("kb")
	f, _ := e.Store.topicFile("kb")
	f.Pending = []TopicPoint{{Kind: "fact", Text: "候选 2", When: "2026-12-19"}}
	if err := e.Store.writeTopic(topic, f, now.Add(time.Minute)); err != nil {
		e.Store.topicMu.Unlock()
		t.Fatal(err)
	}
	e.Store.topicMu.Unlock()

	if err := e.RefreshTopicNow(context.Background(), "kb"); err != nil {
		t.Fatal(err)
	}
	if len(m.asked) != 2 {
		t.Fatalf("asked %d times, want 2", len(m.asked))
	}
	first, second := m.asked[0], m.asked[1]
	marker := "- p2 [缓存] fact · 第二条知识 · 2026-12-02"
	i1, i2 := strings.Index(first, marker), strings.Index(second, marker)
	if i1 < 0 || i2 < 0 {
		t.Fatalf("missing marker %q", marker)
	}
	if first[:i1+len(marker)] != second[:i2+len(marker)] {
		t.Fatalf("existing points prefix drifted across merges:\n--- 1 ---\n%s\n--- 2 ---\n%s",
			first[:i1+len(marker)], second[:i2+len(marker)])
	}
	// Volatile metadata must appear after existing points and before candidates.
	for i, prompt := range m.asked {
		idxPoints := strings.Index(prompt, "# 已有知识点\n")
		idxCount := strings.Index(prompt, "已有知识点总数：")
		idxNote := strings.Index(prompt, "说明：")
		idxCands := strings.Index(prompt, "# 候选")
		if idxPoints < 0 || idxCount <= idxPoints || idxNote <= idxCount || idxCands <= idxNote {
			t.Fatalf("call %d section order wrong:\n%s", i+1, prompt)
		}
	}
}

// TestCompressPromptSharedPrefixAcrossChats checks that kb.compress puts shared global
// known projects and sorted tags at the top before chat-specific metadata, and puts pinned
// facts before volatile summary and new messages.
func TestCompressPromptSharedPrefixAcrossChats(t *testing.T) {
	m := &captureModel{reply: `{}`}
	e := testEngine(t, m)
	st := e.Store
	at := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

	_ = st.PutProject(&Project{Slug: "p1", Name: "项目一", Aliases: []string{"别称B", "别称A"}, Status: "active", OneLine: "推进中", Tagging: Tagging{Tags: []string{"后端", "架构"}}})
	_ = st.PutPerson(&Person{ID: "lark-u2", Name: "王五", Tagging: Tagging{Pinned: "后端负责人"}})
	_ = st.PutPerson(&Person{ID: "lark-u1", Name: "李四", Tagging: Tagging{Pinned: "产品经理"}})

	c1 := &Chat{ID: "lark-c1", Source: "lark", SourceID: "c1", Kind: "group", Name: "群一", People: []string{"lark-u2", "lark-u1"}, Pending: 1, Created: at, LastAt: at, Tagging: Tagging{Pinned: "群一事实", Tags: []string{"后端"}}}
	c2 := &Chat{ID: "lark-c2", Source: "lark", SourceID: "c2", Kind: "dm", Name: "群二", Pending: 1, Created: at, LastAt: at, Tagging: Tagging{Tags: []string{"架构"}}}
	_ = st.PutChat(c1)
	_ = st.PutChat(c2)
	_ = st.PutSummary(KindChat, c1.ID, "# 群一\n\n旧摘要")
	_ = st.AppendMessages(c1, []Line{{At: at, Sender: "李四", Text: "消息 1"}})
	_ = st.AppendMessages(c2, []Line{{At: at, Sender: "王五", Text: "消息 2"}})

	if err := e.Compress(context.Background(), c1); err != nil {
		t.Fatal(err)
	}
	// Flip tag count order between calls (same top tag set: 后端, 架构).
	_ = st.PutChat(&Chat{ID: "lark-c3", Source: "lark", SourceID: "c3", Kind: "group", Name: "群三", Tagging: Tagging{Tags: []string{"架构"}}})
	if err := e.Compress(context.Background(), c2); err != nil {
		t.Fatal(err)
	}

	p1, p2 := m.calls[0][1], m.calls[1][1]
	shared1, _, ok1 := strings.Cut(p1, "会话：")
	shared2, _, ok2 := strings.Cut(p2, "会话：")
	if !ok1 || !ok2 {
		t.Fatal("missing 会话： marker")
	}
	if shared1 != shared2 {
		t.Fatalf("shared compress prefix differs across chats:\n--- 1 ---\n%s\n--- 2 ---\n%s", shared1, shared2)
	}
	// Verify within c1: shared prefix -> chat header -> pinned -> people (sorted) -> summary -> news.
	order := []string{
		"已知项目：",
		"已有标签：后端、架构",
		"会话：群一（群聊）",
		"# 已确认的事实（只读，以此为准，不得改写）",
		"# 人物已确认的事实（只读，以此为准）",
		"- 李四：产品经理",
		"- 王五：后端负责人",
		"# 已有的压缩上下文",
		"# 新消息",
	}
	prev := -1
	for _, part := range order {
		idx := strings.Index(p1, part)
		if idx < 0 || idx <= prev {
			t.Fatalf("section %q out of order (idx=%d prev=%d):\n%s", part, idx, prev, p1)
		}
		prev = idx
	}
}

// TestRefreshProjectsCooldownAndBatchMerging verifies:
// 1) high-frequency log writes inside the 10-minute cooldown are coalesced (0 model calls, Dirty preserved),
// 2) once 10 minutes elapse, a single merged rewrite runs with all accumulated logs,
// 3) accumulating >= 10 new log lines inside cooldown triggers an early merged rewrite.
func TestRefreshProjectsCooldownAndBatchMerging(t *testing.T) {
	ctx := context.Background()
	m := &captureModel{reply: `{"summary":"最新摘要","one_line":"推进中"}`}
	e := testEngine(t, m)
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	e.clock = func() time.Time { return now }

	if err := e.Store.PutProject(&Project{Slug: "eval-migration", Name: "评测集迁移", Status: "active", Dirty: true}); err != nil {
		t.Fatal(err)
	}
	_ = e.Store.AppendLog("eval-migration", now, "Agent", "初始日志")

	// First rewrite runs immediately (never refreshed before).
	if n := e.RefreshProjects(ctx, 3); n != 1 || len(m.calls) != 1 {
		t.Fatalf("first refresh: n=%d calls=%d, want 1 and 1", n, len(m.calls))
	}
	p, _ := e.Store.Project("eval-migration")
	if p.Dirty || !p.RefreshedAt.Equal(now) || p.RefreshedLines != 1 {
		t.Fatalf("after first refresh: %+v", p)
	}

	// Append 5 logs during the 10-minute cooldown: every auto refresh skips while keeping Dirty=true.
	for i := 1; i <= 5; i++ {
		now = now.Add(90 * time.Second)
		if _, err := e.Apply(KindProject, "eval-migration", Update{Log: fmt.Sprintf("高频进展 %d", i), Source: "Agent"}); err != nil {
			t.Fatal(err)
		}
		if n := e.RefreshProjects(ctx, 3); n != 0 || len(m.calls) != 1 {
			t.Fatalf("step %d (%v since last): unexpected refresh n=%d calls=%d", i, now.Sub(p.RefreshedAt), n, len(m.calls))
		}
		cur, _ := e.Store.Project("eval-migration")
		if !cur.Dirty {
			t.Fatalf("step %d: Dirty cleared while deferred", i)
		}
	}

	// Just before 10m: still held.
	now = p.RefreshedAt.Add(10*time.Minute - time.Second)
	if n := e.RefreshProjects(ctx, 3); n != 0 || len(m.calls) != 1 {
		t.Fatalf("at 9m59s: refreshed %d", n)
	}

	// At 10m: single merged rewrite folds all 5 accumulated logs at once.
	now = p.RefreshedAt.Add(10 * time.Minute)
	if n := e.RefreshProjects(ctx, 3); n != 1 || len(m.calls) != 2 {
		t.Fatalf("at 10m: refreshed %d calls=%d, want 1 and 2", n, len(m.calls))
	}
	for i := 1; i <= 5; i++ {
		want := fmt.Sprintf("高频进展 %d", i)
		if !strings.Contains(m.calls[1][1], want) {
			t.Errorf("merged prompt missing %q", want)
		}
	}
	p, _ = e.Store.Project("eval-migration")
	if p.Dirty || p.RefreshedLines != 6 {
		t.Fatalf("after cooldown flush: %+v", p)
	}

	// High-water mark (>= 10 new logs) triggers early flush inside cooldown.
	now = now.Add(time.Minute)
	for i := 1; i <= 9; i++ {
		if _, err := e.Apply(KindProject, "eval-migration", Update{Log: fmt.Sprintf("突发进展 %d", i), Source: "Agent"}); err != nil {
			t.Fatal(err)
		}
	}
	if n := e.RefreshProjects(ctx, 3); n != 0 || len(m.calls) != 2 {
		t.Fatalf("with 9 new logs inside cooldown: refreshed %d calls=%d, want 0 and 2", n, len(m.calls))
	}
	if _, err := e.Apply(KindProject, "eval-migration", Update{Log: "突发进展 10", Source: "Agent"}); err != nil {
		t.Fatal(err)
	}
	if n := e.RefreshProjects(ctx, 3); n != 1 || len(m.calls) != 3 {
		t.Fatalf("with 10 new logs inside cooldown: refreshed %d calls=%d, want 1 and 3", n, len(m.calls))
	}
	if !strings.Contains(m.calls[2][1], "突发进展 10") {
		t.Error("high-water flush prompt missing 10th log")
	}
	p, _ = e.Store.Project("eval-migration")
	if p.Dirty || p.RefreshedLines != 16 {
		t.Fatalf("after high-water flush: %+v", p)
	}
}

// TestRefreshProjectsCooldownSurvivesRestartAndNeverLosesLogs checks that Dirty, RefreshedAt,
// and unsummarized logs persist across store/engine restarts and flush once cooldown expires.
func TestRefreshProjectsCooldownSurvivesRestartAndNeverLosesLogs(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

	st1, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	m1 := &captureModel{reply: `{"summary":"v1"}`}
	e1 := &Engine{Store: st1, Model: m1, Owner: "我", Logf: func(string, ...any) {}, clock: func() time.Time { return now }}
	_ = st1.PutProject(&Project{Slug: "p", Name: "项目P", Status: "active", Dirty: true})
	_ = st1.AppendLog("p", now, "Agent", "日志 0")
	if n := e1.RefreshProjects(ctx, 3); n != 1 {
		t.Fatalf("initial refresh = %d", n)
	}

	now = now.Add(2 * time.Minute)
	for i := 1; i <= 3; i++ {
		if _, err := e1.Apply(KindProject, "p", Update{Log: fmt.Sprintf("重启前日志 %d", i), Source: "Agent"}); err != nil {
			t.Fatal(err)
		}
	}
	if n := e1.RefreshProjects(ctx, 3); n != 0 {
		t.Fatalf("expected cooldown defer before restart, got %d", n)
	}

	// Simulate process restart with a fresh Store and Engine on the same dir.
	st2, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	m2 := &captureModel{reply: `{"summary":"v2"}`}
	e2 := &Engine{Store: st2, Model: m2, Owner: "我", Logf: func(string, ...any) {}, clock: func() time.Time { return now }}

	now = now.Add(3 * time.Minute) // 5m since RefreshedAt
	if n := e2.RefreshProjects(ctx, 3); n != 0 || len(m2.calls) != 0 {
		t.Fatalf("after restart at 5m: refreshed %d, want 0", n)
	}
	if p, _ := st2.Project("p"); !p.Dirty {
		t.Fatal("Dirty lost across restart")
	}

	now = now.Add(5 * time.Minute) // 10m since RefreshedAt
	if n := e2.RefreshProjects(ctx, 3); n != 1 || len(m2.calls) != 1 {
		t.Fatalf("after restart at 10m: refreshed %d calls=%d, want 1 and 1", n, len(m2.calls))
	}
	for i := 1; i <= 3; i++ {
		if !strings.Contains(m2.calls[0][1], fmt.Sprintf("重启前日志 %d", i)) {
			t.Errorf("post-restart flush lost log %d", i)
		}
	}
}

// TestRefreshProjectsManualBypassIgnoresCooldown checks that explicit/manual refreshes
// bypass both automatic cooldown and failure backoff and execute immediately.
func TestRefreshProjectsManualBypassIgnoresCooldown(t *testing.T) {
	ctx := context.Background()
	m := &captureModel{reply: `{"summary":"ok"}`}
	e := testEngine(t, m)
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	e.clock = func() time.Time { return now }

	_ = e.Store.PutProject(&Project{Slug: "p", Name: "项目P", Status: "active", Dirty: true})
	if n := e.RefreshProjects(ctx, 3); n != 1 {
		t.Fatalf("initial refresh = %d", n)
	}

	// Write 1 log inside cooldown: automatic RefreshProjects is throttled.
	now = now.Add(time.Minute)
	if _, err := e.Apply(KindProject, "p", Update{Log: "手动触发测试 1", Source: "Persona"}); err != nil {
		t.Fatal(err)
	}
	if n := e.RefreshProjects(ctx, 3); n != 0 || len(m.calls) != 1 {
		t.Fatalf("auto refresh inside cooldown: n=%d calls=%d", n, len(m.calls))
	}

	// Single-project manual refresh bypasses cooldown immediately.
	if err := e.RefreshProjectNow(ctx, "p"); err != nil {
		t.Fatal(err)
	}
	if len(m.calls) != 2 {
		t.Fatalf("manual single refresh calls=%d, want 2", len(m.calls))
	}
	if p, _ := e.Store.Project("p"); p.Dirty {
		t.Fatal("manual single refresh did not clear Dirty")
	}

	// Batch manual refresh also bypasses cooldown immediately.
	now = now.Add(time.Minute)
	if _, err := e.Apply(KindProject, "p", Update{Log: "手动触发测试 2", Source: "Persona"}); err != nil {
		t.Fatal(err)
	}
	if n := e.RefreshProjectsNow(ctx, 3); n != 1 || len(m.calls) != 3 {
		t.Fatalf("manual batch refresh: n=%d calls=%d, want 1 and 3", n, len(m.calls))
	}

	if err := e.RefreshProjectNow(ctx, "no-such-project"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown project err = %v, want ErrNotFound", err)
	}
	ro, err := OpenReadOnly(e.Store.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := (&Engine{Store: ro, Model: m}).RefreshProjectNow(ctx, "p"); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("readonly err = %v, want ErrReadOnly", err)
	}
}

// TestRefreshTopicsCooldownBatchRestartAndManualBypass verifies RefreshTopics' 10-minute
// cooldown, >= 10 pending candidate high-water early flush, persistence across restarts,
// and immediate manual bypass via RefreshTopicNow / RefreshTopicsNow.
func TestRefreshTopicsCooldownBatchRestartAndManualBypass(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

	st, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	m := &topicModel{replies: []string{`{"ops":[{"op":"add","from":["c1"],"kind":"fact","text":"已并入"}]}`}}
	e := &Engine{Store: st, Model: m, Owner: "我", Logf: func(string, ...any) {}, clock: func() time.Time { return now }}

	addPending := func(store *Store, count int, prefix string) {
		t.Helper()
		store.topicMu.Lock()
		defer store.topicMu.Unlock()
		topic, ok := store.Topic("big")
		if !ok {
			topic = &Topic{Slug: "big", Name: "大主题", Created: now}
		}
		f, err := store.topicFile("big")
		if err != nil {
			t.Fatal(err)
		}
		for i := 1; i <= count; i++ {
			f.Pending = append(f.Pending, TopicPoint{Kind: "fact", Text: fmt.Sprintf("%s-%d", prefix, i), When: "2026-12-19"})
		}
		if err := store.writeTopic(topic, f, now); err != nil {
			t.Fatal(err)
		}
	}

	// First merge runs immediately (MergedAt is zero).
	addPending(st, 1, "init")
	if n := e.RefreshTopics(ctx, 2); n != 1 || len(m.asked) != 1 {
		t.Fatalf("first merge: n=%d calls=%d, want 1 and 1", n, len(m.asked))
	}
	topic, _ := st.Topic("big")
	if topic.Dirty || topic.Pending != 0 || !topic.MergedAt.Equal(now) {
		t.Fatalf("after first merge: %+v", topic)
	}

	// Add 3 candidates inside the 10m cooldown: auto RefreshTopics defers without losing candidates.
	now = now.Add(2 * time.Minute)
	addPending(st, 3, "cool")
	if n := e.RefreshTopics(ctx, 2); n != 0 || len(m.asked) != 1 {
		t.Fatalf("at 2m with 3 pending: n=%d calls=%d, want 0 and 1", n, len(m.asked))
	}

	// Simulate restart: new Store + Engine over same dir keeps cooldown and all 3 pending candidates.
	st2, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	m2 := &topicModel{replies: []string{`{"ops":[]}`}}
	e2 := &Engine{Store: st2, Model: m2, Owner: "我", Logf: func(string, ...any) {}, clock: func() time.Time { return now }}
	now = now.Add(7*time.Minute + 59*time.Second) // 9m59s since MergedAt
	if n := e2.RefreshTopics(ctx, 2); n != 0 || len(m2.asked) != 0 {
		t.Fatalf("after restart at 9m59s: n=%d calls=%d, want 0 and 0", n, len(m2.asked))
	}
	if f := topicFileOf(t, e2, "big"); len(f.Pending) != 3 {
		t.Fatalf("pending lost across restart: %d", len(f.Pending))
	}

	// At 10m: all 3 candidates merge in 1 call.
	now = now.Add(time.Second)
	if n := e2.RefreshTopics(ctx, 2); n != 1 || len(m2.asked) != 1 {
		t.Fatalf("at 10m: n=%d calls=%d, want 1 and 1", n, len(m2.asked))
	}
	for i := 1; i <= 3; i++ {
		if !strings.Contains(m2.asked[0], fmt.Sprintf("cool-%d", i)) {
			t.Errorf("merged prompt missing cool-%d", i)
		}
	}

	// High-water mark (>= 10 pending) triggers early merge inside cooldown.
	now = now.Add(time.Minute)
	addPending(st2, 9, "burst")
	if n := e2.RefreshTopics(ctx, 2); n != 0 || len(m2.asked) != 1 {
		t.Fatalf("with 9 pending inside cooldown: n=%d calls=%d, want 0 and 1", n, len(m2.asked))
	}
	addPending(st2, 1, "burst10")
	if n := e2.RefreshTopics(ctx, 2); n != 1 || len(m2.asked) != 2 {
		t.Fatalf("with 10 pending inside cooldown: n=%d calls=%d, want 1 and 2", n, len(m2.asked))
	}
	if !strings.Contains(m2.asked[1], "burst10-1") {
		t.Error("high-water topic merge missing 10th candidate")
	}

	// Manual bypass: RefreshTopicNow and RefreshTopicsNow ignore cooldown.
	now = now.Add(time.Minute)
	addPending(st2, 1, "manual1")
	if n := e2.RefreshTopics(ctx, 2); n != 0 || len(m2.asked) != 2 {
		t.Fatalf("auto refresh inside cooldown: n=%d calls=%d", n, len(m2.asked))
	}
	if err := e2.RefreshTopicNow(ctx, "big"); err != nil {
		t.Fatal(err)
	}
	if len(m2.asked) != 3 {
		t.Fatalf("RefreshTopicNow calls=%d, want 3", len(m2.asked))
	}
	now = now.Add(time.Minute)
	addPending(st2, 1, "manual2")
	if n := e2.RefreshTopicsNow(ctx, 2); n != 1 || len(m2.asked) != 4 {
		t.Fatalf("RefreshTopicsNow: n=%d calls=%d, want 1 and 4", n, len(m2.asked))
	}
	if err := e2.RefreshTopicNow(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing topic err = %v, want ErrNotFound", err)
	}
	ro, err := OpenReadOnly(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := (&Engine{Store: ro, Model: m2}).RefreshTopicNow(ctx, "big"); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("readonly err = %v, want ErrReadOnly", err)
	}
}
