package larkcli

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"

	adapter "github.com/nwverse/persona/server/internal/modules/lark/larkcli"
)

func docTestConnector(t *testing.T, scenario string) *Connector {
	t.Helper()
	bin, err := filepath.Abs(filepath.Join("..", "..", "larkcli", "testdata", "fake-lark-cli.sh"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("LARKCLI_FAKE_SCENARIO", scenario)
	t.Setenv("LARKCLI_FAKE_PHASE", "initial")
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	return &Connector{
		runner: adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: time.Second, Now: func() time.Time { return now }}),
		docs:   newDocumentInbox(),
		now:    func() time.Time { return now },
	}
}

func TestDocumentCommentsMentionParticipationCursorAndDedup(t *testing.T) {
	c := docTestConnector(t, "comments_reply")
	link := "https://example.feishu.cn/docx/doc_example"
	if err := c.SetOptions(json.RawMessage(`{"documents":["` + link + `"]}`)); err != nil {
		t.Fatal(err)
	}
	if !c.pollDocuments(context.Background()) {
		t.Fatal("first comment round did not move")
	}
	things, err := c.Collect(context.Background())
	if err != nil || len(things) != 1 {
		t.Fatalf("things = %+v, err = %v", things, err)
	}
	first := things[0]
	if first.Kind != "doc" || first.Title != "Example design document" || !strings.Contains(first.Preview, "please review") {
		t.Fatalf("first thing = %+v", first)
	}
	if !strings.Contains(first.URL, "comment_id=comment_example") || first.Extra == nil || len(first.Extra.Doc) == 0 {
		t.Fatalf("comment link/block missing: %+v", first)
	}
	// The mention renders as "@某人", marked "（@了我）" because this mention_user is the watching user themself
	// (documentRawText); the comment's notice kind is carried into Context for the model to read.
	if !strings.Contains(first.Preview, "@某人（@了我）") || !strings.Contains(first.Context, "Notice: mention") {
		t.Fatalf("mention rendering/notice missing: %+v", first)
	}
	if c.pollDocuments(context.Background()) {
		t.Fatal("same comments were collected twice")
	}
	things, _ = c.Collect(context.Background())
	if len(things) != 1 || things[0].Last != first.Last {
		t.Fatalf("dedup changed the item: %+v", things)
	}

	t.Setenv("LARKCLI_FAKE_PHASE", "reply")
	if !c.pollDocuments(context.Background()) {
		t.Fatal("new reply did not move the item")
	}
	things, _ = c.Collect(context.Background())
	if len(things) != 1 || things[0].Thread != first.Thread || things[0].Last == first.Last || !strings.Contains(things[0].Preview, "missing step") {
		t.Fatalf("reply did not update one thread: %+v", things)
	}
	if !strings.Contains(things[0].Context, "Notice: reply") {
		t.Fatalf("a plain reply's notice: %+v", things[0])
	}
}

func TestDocumentCommentsUnwatchedAndResolvedAreSkipped(t *testing.T) {
	c := docTestConnector(t, "comments")
	if c.pollDocuments(context.Background()) {
		t.Fatal("default-empty watch list polled a document")
	}
	things, _ := c.Collect(context.Background())
	if len(things) != 0 {
		t.Fatalf("unwatched things = %+v", things)
	}
	if err := c.SetOptions(json.RawMessage(`{"documents":["https://example.feishu.cn/docx/doc_example"]}`)); err != nil {
		t.Fatal(err)
	}
	if !c.pollDocuments(context.Background()) {
		t.Fatal("mention was not collected")
	}
	things, _ = c.Collect(context.Background())
	if len(things) != 1 || strings.Contains(things[0].Thread, "comment_solved") {
		t.Fatalf("resolved or unexpected comments = %+v", things)
	}
}

func TestUnreadableDocumentIsProbedAgainLater(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "fake.log")
	t.Setenv("LARKCLI_FAKE_LOG", logPath)
	c := docTestConnector(t, "comments_unreadable")
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	if err := c.SetOptions(json.RawMessage(`{"documents":["https://example.feishu.cn/docx/doc_example"]}`)); err != nil {
		t.Fatal(err)
	}
	count := func(what string) int {
		log, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Count(string(log), what)
	}
	if c.pollDocuments(context.Background()) {
		t.Fatal("unreadable document produced an item")
	}
	st := c.Status(context.Background())
	if st.State != connectorwire.StateOK || !strings.Contains(st.Error, "Example design document") {
		t.Fatalf("settings warning = %+v", st)
	}
	// Within the retry interval the document is not probed again.
	now = now.Add(documentUnreadableRetry / 2)
	if c.pollDocuments(context.Background()) {
		t.Fatal("unreadable document produced an item on retry")
	}
	if got := count("+list-comments"); got != 1 {
		t.Fatalf("unreadable document was retried %d times before the interval", got)
	}
	if got := count("+inspect"); got != 1 {
		t.Fatalf("unreadable document metadata was retried %d times before the interval", got)
	}
	// The owner shares it again; after the interval it is read and the warning goes.
	t.Setenv("LARKCLI_FAKE_PHASE", "reply")
	now = now.Add(documentUnreadableRetry)
	if !c.pollDocuments(context.Background()) {
		t.Fatal("a readable document again produced nothing")
	}
	if st := c.Status(context.Background()); st.Error != "" {
		t.Fatalf("warning kept after the document became readable: %+v", st)
	}
}

func TestNewLoginProbesUnreadableDocumentsAtOnce(t *testing.T) {
	c := docTestConnector(t, "comments_unreadable")
	if err := c.SetOptions(json.RawMessage(`{"documents":["https://example.feishu.cn/docx/doc_example"]}`)); err != nil {
		t.Fatal(err)
	}
	c.pollDocuments(context.Background())
	link := "https://example.feishu.cn/docx/doc_example"
	c.docs.mu.Lock()
	skipped := c.docs.skipUnreadable(c.docs.docs[link], c.currentTime())
	c.docs.mu.Unlock()
	if !skipped {
		t.Fatal("document not marked unreadable")
	}
	c.docs.setLogin("another login")
	c.docs.mu.Lock()
	skipped = c.docs.skipUnreadable(c.docs.docs[link], c.currentTime())
	c.docs.mu.Unlock()
	if skipped {
		t.Fatal("a new login did not make the document due for a probe")
	}
}

func TestMissingCommentScopeIsTheConnectorsStateNotTheDocuments(t *testing.T) {
	c := docTestConnector(t, "comments_missing_scope")
	links := `["https://example.feishu.cn/docx/doc_example","https://example.feishu.cn/docx/doc_other"]`
	if err := c.SetOptions(json.RawMessage(`{"documents":` + links + `}`)); err != nil {
		t.Fatal(err)
	}
	if c.pollDocuments(context.Background()) {
		t.Fatal("missing scope produced an item")
	}
	c.docs.mu.Lock()
	for link, doc := range c.docs.docs {
		if doc.Unreadable {
			t.Errorf("%s marked unreadable for a missing scope", link)
		}
	}
	c.docs.mu.Unlock()
	st := c.Status(context.Background())
	if !slices.Contains(st.MissingScopes, "docs:document.comment:read") {
		t.Fatalf("status does not name the missing scope: %+v", st)
	}
	// The scope is granted: the next round reads the documents with no wait and the state clears.
	t.Setenv("LARKCLI_FAKE_PHASE", "reply")
	if !c.pollDocuments(context.Background()) {
		t.Fatal("documents not read after the scope was granted")
	}
	if st := c.Status(context.Background()); len(st.MissingScopes) != 0 {
		t.Fatalf("missing scope kept after it was granted: %+v", st)
	}
}

func TestDocumentCommentRateLimitBackoff(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "fake.log")
	t.Setenv("LARKCLI_FAKE_LOG", logPath)
	c := docTestConnector(t, "comments_rate_limited")
	if err := c.SetOptions(json.RawMessage(`{"documents":["https://example.feishu.cn/docx/doc_example"]}`)); err != nil {
		t.Fatal(err)
	}
	c.pollDocuments(context.Background())
	c.pollDocuments(context.Background())
	log, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(log), "+list-comments"); got != 1 {
		t.Fatalf("rate-limited document was retried immediately %d times: %s", got, log)
	}
}

func TestWikiSpaceExpansionIsBoundedAndOptionsRoundTrip(t *testing.T) {
	c := docTestConnector(t, "success")
	if err := c.SetOptions(json.RawMessage(`{"documents":[{"url":"https://example.feishu.cn/docx/doc_example"}],"wiki_spaces":["Example space"]}`)); err != nil {
		t.Fatal(err)
	}
	var options DocumentOptions
	if err := json.Unmarshal(c.Options(), &options); err != nil {
		t.Fatal(err)
	}
	if len(options.Documents) != 1 || len(options.WikiSpaces) != 1 || options.WikiSpaces[0] != "Example space" {
		t.Fatalf("options round trip = %+v", options)
	}
	if !c.pollDocuments(context.Background()) {
		t.Fatal("wiki document was not collected")
	}
	things, _ := c.Collect(context.Background())
	if len(things) != 2 {
		t.Fatalf("wiki expansion = %+v", things)
	}
	for _, thing := range things {
		if thing.Kind != "doc" || thing.Title == "" {
			t.Fatalf("bad wiki thing = %+v", thing)
		}
	}
}

func TestOwnedDocumentKeepsEveryCommentWhenAsked(t *testing.T) {
	link := "https://example.feishu.cn/docx/doc_example"
	for _, tc := range []struct {
		name, options, owner string
		want                 bool
	}{
		{"option off", `{"documents":["` + link + `"]}`, "ou_example_user", false},
		{"someone else's document", `{"documents":["` + link + `"],"owned_all_comments":true}`, "ou_example_other", false},
		{"my document", `{"documents":["` + link + `"],"owned_all_comments":true}`, "ou_example_user", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("LARKCLI_FAKE_OWNER", tc.owner)
			c := docTestConnector(t, "comments_owned")
			if err := c.SetOptions(json.RawMessage(tc.options)); err != nil {
				t.Fatal(err)
			}
			if got := c.pollDocuments(context.Background()); got != tc.want {
				t.Fatalf("an unmentioned comment kept = %v, want %v", got, tc.want)
			}
			if !tc.want {
				return
			}
			things, _ := c.Collect(context.Background())
			if len(things) != 1 || !strings.Contains(things[0].Preview, "start next week") {
				t.Fatalf("things = %+v", things)
			}
		})
	}
}

func TestOwnedAllCommentsRoundTripsThroughOptions(t *testing.T) {
	c := docTestConnector(t, "comments")
	if err := c.SetOptions(json.RawMessage(`{"documents":[],"owned_all_comments":true}`)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(c.Options()), `"owned_all_comments":true`) {
		t.Fatalf("options = %s", c.Options())
	}
}

func TestOwnedAllCommentsCoversRecentOwnDocumentsWithoutAWatchList(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "fake.log")
	t.Setenv("LARKCLI_FAKE_LOG", logPath)
	t.Setenv("LARKCLI_FAKE_OWNED", "1")
	c := docTestConnector(t, "comments_owned")
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	if err := c.SetOptions(json.RawMessage(`{"documents":[],"owned_all_comments":true}`)); err != nil {
		t.Fatal(err)
	}
	if !c.pollDocuments(context.Background()) {
		t.Fatal("a comment on my recently edited document did not come in")
	}
	things, _ := c.Collect(context.Background())
	if len(things) != 1 || things[0].Title != "Example launch plan" || things[0].Tier != "" {
		t.Fatalf("things = %+v (want the owned document's comment, left to triage)", things)
	}
	count := func(what string) int {
		log, _ := os.ReadFile(logPath)
		return strings.Count(string(log), what)
	}
	if got := count("--doc-types doc,docx,sheet,bitable,file,slides,wiki"); got != 1 {
		t.Fatalf("owned documents listed without the commentable types (%d)", got)
	}
	if got := count("doc_old"); got != 0 {
		t.Fatalf("a document untouched for months was read %d times", got)
	}
	// The next round, two minutes on: no new listing and no second read of the same document yet.
	now = now.Add(2 * time.Minute)
	c.pollDocuments(context.Background())
	if got := count("+search"); got != 1 {
		t.Fatalf("owned documents listed %d times within the refresh interval", got)
	}
	if got := count("+list-comments"); got != 1 {
		t.Fatalf("the owned document was read %d times within its poll interval", got)
	}
	// Turned off: the owned documents go.
	if err := c.SetOptions(json.RawMessage(`{"documents":[]}`)); err != nil {
		t.Fatal(err)
	}
	now = now.Add(ownedPollEvery)
	c.pollDocuments(context.Background())
	if got := count("+list-comments"); got != 1 {
		t.Fatalf("an owned document was read after the option was turned off")
	}
}

func TestTriageRulesRoundTripAndReachTheItems(t *testing.T) {
	c := docTestConnector(t, "comments_owned")
	t.Setenv("LARKCLI_FAKE_OWNER", "ou_example_user")
	rules := "Build and alert bots are FYI unless they name me."
	opts, _ := json.Marshal(map[string]any{"documents": []string{"https://example.feishu.cn/docx/doc_example"}, "owned_all_comments": true, "triage_rules": " " + rules + " "})
	if err := c.SetOptions(opts); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(c.Options()), rules) {
		t.Fatalf("options = %s", c.Options())
	}
	c.pollDocuments(context.Background())
	things, _ := c.Collect(context.Background())
	if len(things) == 0 || things[0].Rules != rules {
		t.Fatalf("things = %+v", things)
	}
	long, _ := json.Marshal(map[string]any{"triage_rules": strings.Repeat("x", maxTriageRules+1)})
	if err := c.SetOptions(long); err == nil {
		t.Fatal("over-long rules accepted")
	}
}

func blockingDocTestConnector(t *testing.T, scenario, blockSubcmd string) (*Connector, <-chan struct{}, func()) {
	t.Helper()
	requirePOSIXThreadTest(t)
	realBin, err := filepath.Abs(filepath.Join("..", "..", "larkcli", "testdata", "fake-lark-cli.sh"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	enteredPath := filepath.Join(dir, "entered.fifo")
	releasePath := filepath.Join(dir, "release.fifo")
	markerPath := filepath.Join(dir, "triggered")
	if err := makeThreadTestFIFO(enteredPath); err != nil {
		t.Fatal(err)
	}
	if err := makeThreadTestFIFO(releasePath); err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(dir, "blocking-lark-cli.sh")
	script := "#!/bin/sh\nset -eu\n" +
		"case \" $* \" in\n" +
		"  *\" " + blockSubcmd + " \"*)\n" +
		"    if [ ! -e " + strconv.Quote(markerPath) + " ]; then\n" +
		"      : > " + strconv.Quote(markerPath) + "\n" +
		"      printf 'ready\\n' > " + strconv.Quote(enteredPath) + "\n" +
		"      cat " + strconv.Quote(releasePath) + " > /dev/null\n" +
		"    fi\n" +
		"    ;;\n" +
		"esac\n" +
		"exec " + strconv.Quote(realBin) + " \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LARKCLI_FAKE_SCENARIO", scenario)
	t.Setenv("LARKCLI_FAKE_PHASE", "initial")
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	c := &Connector{
		runner: adapter.New(adapter.Config{Bin: wrapper, Profile: "example", Timeout: 5 * time.Second, Now: func() time.Time { return now }}),
		docs:   newDocumentInbox(),
		now:    func() time.Time { return now },
	}
	enteredCh := make(chan struct{})
	go func() {
		defer close(enteredCh)
		f, err := os.Open(enteredPath)
		if err != nil {
			return
		}
		_, _ = io.ReadAll(f)
		_ = f.Close()
	}()
	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() {
			if f, err := os.OpenFile(releasePath, os.O_WRONLY, 0); err == nil {
				_ = f.Close()
			}
		})
	}
	t.Cleanup(func() {
		select {
		case <-enteredCh:
		default:
			if f, err := os.OpenFile(enteredPath, os.O_WRONLY, 0); err == nil {
				_ = f.Close()
			}
			<-enteredCh
		}
	})
	return c, enteredCh, release
}

func TestInFlightDocumentPollDropsStaleResultsAfterSetOptions(t *testing.T) {
	link := "https://example.feishu.cn/docx/doc_example"

	t.Run("removed document does not resurrect inbox items", func(t *testing.T) {
		c, entered, release := blockingDocTestConnector(t, "comments_reply", "+list-comments")
		if err := c.SetOptions(json.RawMessage(`{"documents":["` + link + `"]}`)); err != nil {
			t.Fatal(err)
		}
		pollDone := make(chan bool, 1)
		go func() {
			pollDone <- c.pollDocuments(context.Background())
		}()
		select {
		case <-entered:
		case moved := <-pollDone:
			t.Fatalf("pollDocuments returned before +list-comments (moved=%v)", moved)
		}
		if err := c.SetOptions(json.RawMessage(`{"documents":[]}`)); err != nil {
			release()
			t.Fatal(err)
		}
		release()
		if moved := <-pollDone; moved {
			t.Fatal("stale poll reported movement after document was removed")
		}
		things, err := c.Collect(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(things) != 0 {
			t.Fatalf("removed document resurrected inbox items: %+v", things)
		}
	})

	t.Run("removed unreadable document does not resurrect warning", func(t *testing.T) {
		c, entered, release := blockingDocTestConnector(t, "comments_unreadable", "+list-comments")
		if err := c.SetOptions(json.RawMessage(`{"documents":["` + link + `"]}`)); err != nil {
			t.Fatal(err)
		}
		pollDone := make(chan bool, 1)
		go func() {
			pollDone <- c.pollDocuments(context.Background())
		}()
		select {
		case <-entered:
		case moved := <-pollDone:
			t.Fatalf("pollDocuments returned before +list-comments (moved=%v)", moved)
		}
		if err := c.SetOptions(json.RawMessage(`{"documents":[]}`)); err != nil {
			release()
			t.Fatal(err)
		}
		release()
		<-pollDone
		if st := c.Status(context.Background()); st.Error != "" {
			t.Fatalf("removed document resurrected unreadable warning: %+v", st)
		}
		c.docs.mu.Lock()
		docCount := len(c.docs.docs)
		c.docs.mu.Unlock()
		if docCount != 0 {
			t.Fatalf("removed document resurrected %d watched doc entries", docCount)
		}
	})

	t.Run("disabling owned_all_comments during search does not collect owned docs", func(t *testing.T) {
		t.Setenv("LARKCLI_FAKE_OWNED", "1")
		c, entered, release := blockingDocTestConnector(t, "comments_owned", "+search")
		if err := c.SetOptions(json.RawMessage(`{"documents":[],"owned_all_comments":true}`)); err != nil {
			t.Fatal(err)
		}
		pollDone := make(chan bool, 1)
		go func() {
			pollDone <- c.pollDocuments(context.Background())
		}()
		select {
		case <-entered:
		case moved := <-pollDone:
			t.Fatalf("pollDocuments returned before +search (moved=%v)", moved)
		}
		if err := c.SetOptions(json.RawMessage(`{"documents":[],"owned_all_comments":false}`)); err != nil {
			release()
			t.Fatal(err)
		}
		release()
		if moved := <-pollDone; moved {
			t.Fatal("stale poll reported movement after owned_all_comments was disabled")
		}
		things, err := c.Collect(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(things) != 0 {
			t.Fatalf("disabled owned_all_comments resurrected inbox items: %+v", things)
		}
		c.docs.mu.Lock()
		ownedCount := len(c.docs.owned)
		c.docs.mu.Unlock()
		if ownedCount != 0 {
			t.Fatalf("disabled owned_all_comments kept %d owned docs", ownedCount)
		}
	})
}

func TestConsumeCommentPreservesAuthorSelfReplyWhenContentPresent(t *testing.T) {
	newDoc := func(ownedAll bool) (*Connector, *watchedDocument) {
		c := &Connector{docs: newDocumentInbox()}
		c.docs.options.OwnedAllComments = ownedAll
		doc := &watchedDocument{
			URL:    "https://example.feishu.cn/docx/doc_example",
			Title:  "Example doc",
			Type:   "docx",
			Owner:  "ou_me",
			Seen:   map[string]string{},
			Things: map[string]connectorwire.InboxThing{},
		}
		c.docs.docs[doc.URL] = doc
		return c, doc
	}

	t.Run("distinct author self-reply mentioning me is collected", func(t *testing.T) {
		c, doc := newDoc(false)
		comment := adapter.Comment{
			ID:         "comment_self",
			UserID:     "ou_peer",
			CreateTime: json.RawMessage(`"2030-01-02T10:00:00Z"`),
			UpdateTime: json.RawMessage(`"2030-01-02T10:05:00Z"`),
			Quote:      "Rollout checklist",
			Content:    json.RawMessage(`{"elements":[{"type":"text_run","text":"Initial note without mention"}]}`),
		}
		replies := []adapter.Reply{
			{
				ID:         "reply_self_followup",
				UserID:     "ou_peer",
				CreateTime: json.RawMessage(`"2030-01-02T10:05:00Z"`),
				Content:    json.RawMessage(`{"elements":[{"type":"text_run","text":"Please review this section"},{"type":"mention","mention_user":{"open_id":"ou_me"}}]}`),
			},
		}
		moved, _ := c.consumeComment(doc, comment, replies, "ou_me", "", i18n.En, c.docs.gen)
		if !moved {
			t.Fatal("author self-reply with mention was dropped")
		}
		thread := "doc:" + doc.URL + ":" + comment.ID
		thing, ok := c.docs.things[thread]
		if !ok {
			t.Fatalf("expected inbox thing for thread %q, got %+v", thread, c.docs.things)
		}
		if !strings.Contains(thing.Preview, "Please review this section") {
			t.Fatalf("preview = %q, want self-reply text", thing.Preview)
		}
	})

	t.Run("duplicate root echo with identical content is still skipped", func(t *testing.T) {
		c, doc := newDoc(true)
		body := json.RawMessage(`{"elements":[{"type":"text_run","text":"Initial note"}]}`)
		comment := adapter.Comment{
			ID:         "comment_echo",
			UserID:     "ou_peer",
			CreateTime: json.RawMessage(`"2030-01-02T10:00:00Z"`),
			Content:    body,
		}
		replies := []adapter.Reply{
			{
				ID:         "reply_echo_root",
				UserID:     "ou_peer",
				CreateTime: json.RawMessage(`"2030-01-02T10:00:00Z"`),
				Content:    body,
			},
		}
		moved, _ := c.consumeComment(doc, comment, replies, "ou_me", "", i18n.En, c.docs.gen)
		if !moved {
			t.Fatal("root comment was not collected")
		}
		if _, dup := doc.Seen["reply_echo_root"]; dup {
			t.Fatalf("duplicate root echo reply was recorded in Seen: %+v", doc.Seen)
		}
	})

	t.Run("non-nil empty comment content still skips first reply used as root", func(t *testing.T) {
		c, doc := newDoc(false)
		comment := adapter.Comment{
			ID:         "comment_empty_slice",
			UserID:     "ou_peer",
			CreateTime: json.RawMessage(`"2030-01-02T10:00:00Z"`),
			Content:    json.RawMessage{},
		}
		replies := []adapter.Reply{
			{
				ID:         "reply_used_as_root",
				UserID:     "ou_other",
				CreateTime: json.RawMessage(`"2030-01-02T10:00:00Z"`),
				Content:    json.RawMessage(`{"elements":[{"type":"text_run","text":"Ping"},{"type":"mention","mention_user":{"open_id":"ou_me"}}]}`),
			},
		}
		moved, _ := c.consumeComment(doc, comment, replies, "ou_me", "", i18n.En, c.docs.gen)
		if !moved {
			t.Fatal("root fallback comment was not collected")
		}
		if _, dup := doc.Seen["reply_used_as_root"]; dup {
			t.Fatalf("first reply used as root content was recorded twice in Seen: %+v", doc.Seen)
		}
	})
}

func TestPollDocumentsRunsWhenLarkGatewayIsPrimary(t *testing.T) {
	c := docTestConnector(t, "comments_reply")
	// Simulate the Lark gateway active as the primary IM chat source.
	c.SetInboxSource("", func(context.Context) bool { return true })
	link := "https://example.feishu.cn/docx/doc_example"
	if err := c.SetOptions(json.RawMessage(`{"documents":["` + link + `"]}`)); err != nil {
		t.Fatal(err)
	}

	moved, err := c.Poll(context.Background())
	if err != nil || !moved {
		t.Fatalf("Poll while gateway primary = moved=%v err=%v (want moved=true, err=nil)", moved, err)
	}
	things, err := c.Collect(context.Background())
	if err != nil || len(things) != 1 {
		t.Fatalf("Collect while gateway primary = %+v, err=%v (want 1 doc item, 0 chat items)", things, err)
	}
	if things[0].Kind != "doc" || !strings.Contains(things[0].Preview, "please review") {
		t.Fatalf("unexpected doc thing = %+v", things[0])
	}
	c.inboxMu.Lock()
	collectingChat := c.inboxCollecting
	c.inboxMu.Unlock()
	if collectingChat {
		t.Fatal("chat collection should stay disabled while the Lark gateway is primary")
	}

	// Second Poll without new comments deduplicates cleanly.
	moved, err = c.Poll(context.Background())
	if err != nil || moved {
		t.Fatalf("repeat Poll while gateway primary = moved=%v err=%v (want moved=false)", moved, err)
	}

	// Direct pollDocuments also continues working while the gateway is primary.
	t.Setenv("LARKCLI_FAKE_PHASE", "reply")
	if !c.pollDocuments(context.Background()) {
		t.Fatal("pollDocuments did not collect new reply while gateway was primary")
	}
	things, err = c.Collect(context.Background())
	if err != nil || len(things) != 1 || !strings.Contains(things[0].Preview, "missing step") {
		t.Fatalf("updated doc reply thing = %+v, err=%v", things, err)
	}
}

func TestDocumentCommentPersonMentionAndNonMentionIsolation(t *testing.T) {
	c := &Connector{docs: newDocumentInbox(), now: func() time.Time { return time.Date(2030, 1, 2, 12, 0, 0, 0, time.UTC) }}
	doc := &watchedDocument{
		URL:       "https://example.feishu.cn/docx/doxcnSample01",
		Canonical: "https://example.feishu.cn/docx/doxcnSample01",
		Token:     "doxcnSample01",
		Title:     "Quarterly Launch Plan",
		Type:      "docx",
		Seen:      map[string]string{},
		Things:    map[string]connectorwire.InboxThing{},
	}
	c.docs.docs[doc.URL] = doc

	// Case 1: Colleague root comment mentioning me via Drive Comment v1 `person.user_id`.
	rootComment := adapter.Comment{
		ID:         "cmt_root_person",
		UserID:     "ou_peer_a",
		CreateTime: json.RawMessage(`"2030-01-02T10:00:00Z"`),
		UpdateTime: json.RawMessage(`"2030-01-02T10:00:00Z"`),
		Quote:      "Release checklist",
		Content:    json.RawMessage(`{"elements":[{"type":"person","person":{"user_id":"ou_me"}},{"type":"text_run","text_run":{"text":" please review this section"}}]}`),
	}
	moved, cursor := c.consumeComment(doc, rootComment, nil, "ou_me", "", i18n.ZhHans, c.docs.gen)
	if !moved {
		t.Fatal("structured person.user_id root comment mention was not collected")
	}
	thing1 := c.docs.things["doc:"+doc.URL+":"+rootComment.ID]
	if thing1.Tier != connectorwire.TierAction || !strings.Contains(thing1.Preview, "（@了我）") || !strings.Contains(thing1.Preview, "please review this section") {
		t.Fatalf("unexpected root person mention thing = %+v", thing1)
	}
	if again, _ := c.consumeComment(doc, rootComment, nil, "ou_me", cursor, i18n.ZhHans, c.docs.gen); again {
		t.Fatal("duplicate root comment person mention was collected twice")
	}

	// Case 2: Colleague reply in a thread mentioning me via structured `person.user_id`.
	threadComment := adapter.Comment{
		ID:         "cmt_reply_person",
		UserID:     "ou_peer_a",
		CreateTime: json.RawMessage(`"2030-01-02T10:10:00Z"`),
		UpdateTime: json.RawMessage(`"2030-01-02T10:15:00Z"`),
		Quote:      "Follow-up action",
		Content:    json.RawMessage(`{"elements":[{"type":"text_run","text_run":{"text":"Initial draft note"}}]}`),
	}
	threadReplies := []adapter.Reply{
		{
			ID:         "rep_peer_b",
			UserID:     "ou_peer_b",
			CreateTime: json.RawMessage(`"2030-01-02T10:15:00Z"`),
			Content:    json.RawMessage(`{"elements":[{"type":"person","person":{"user_id":"ou_me"}},{"type":"text_run","text_run":{"text":" can you double check this?"}}]}`),
		},
	}
	moved, _ = c.consumeComment(doc, threadComment, threadReplies, "ou_me", cursor, i18n.ZhHans, c.docs.gen)
	if !moved {
		t.Fatal("structured person.user_id reply mention was not collected")
	}
	thing2 := c.docs.things["doc:"+doc.URL+":"+threadComment.ID]
	if thing2.Tier != connectorwire.TierAction || !strings.Contains(thing2.Preview, "（@了我）") || !strings.Contains(thing2.Preview, "can you double check this?") {
		t.Fatalf("unexpected reply person mention thing = %+v", thing2)
	}

	// Case 3: Ordinary comment without structured user_id (even plain text "@Alice") must not alert.
	plainComment := adapter.Comment{
		ID:         "cmt_plain_noise",
		UserID:     "ou_peer_a",
		CreateTime: json.RawMessage(`"2030-01-02T10:20:00Z"`),
		Content:    json.RawMessage(`{"elements":[{"type":"text_run","text_run":{"text":"Plain text @Alice without mention tag"}}]}`),
	}
	if movedNoise, _ := c.consumeComment(doc, plainComment, nil, "ou_me", cursor, i18n.ZhHans, c.docs.gen); movedNoise {
		t.Fatal("ordinary non-mention comment triggered an alert")
	}
	if _, exists := c.docs.things["doc:"+doc.URL+":"+plainComment.ID]; exists {
		t.Fatal("ordinary non-mention comment leaked into inbox things")
	}

	// Case 4: Another user's ID that merely contains the owner's ID as a substring must NOT match.
	substringIDComment := adapter.Comment{
		ID:         "cmt_substr_id",
		UserID:     "ou_peer_a",
		CreateTime: json.RawMessage(`"2030-01-02T10:25:00Z"`),
		Content:    json.RawMessage(`{"elements":[{"type":"person","person":{"user_id":"ou_me_extra"}},{"type":"text_run","text_run":{"text":" for someone else"}}]}`),
	}
	if movedSub, _ := c.consumeComment(doc, substringIDComment, nil, "ou_me", cursor, i18n.ZhHans, c.docs.gen); movedSub {
		t.Fatal("substring user_id match falsely triggered a mention alert")
	}
}

func TestDocumentCommentsClearedOnLogoutAndAccountSwitch(t *testing.T) {
	c := docTestConnector(t, "comments_reply")
	c.SetInboxSource("", func(context.Context) bool { return true })
	link := "https://example.feishu.cn/docx/doc_example"
	if err := c.SetOptions(json.RawMessage(`{"documents":["` + link + `"]}`)); err != nil {
		t.Fatal(err)
	}
	if !c.pollDocuments(context.Background()) {
		t.Fatal("initial doc comment poll did not move")
	}
	things, _ := c.Collect(context.Background())
	if len(things) != 1 {
		t.Fatalf("initial things = %+v, want 1", things)
	}

	// Scope-only change for the same OpenID preserves cached things and seen state.
	c.docs.mu.Lock()
	loginBefore := c.docs.login
	openIDBefore, _, _ := strings.Cut(loginBefore, "\x00")
	c.docs.missingScopes = []string{"drive:comment:readonly"}
	c.docs.mu.Unlock()
	c.docs.setLogin(openIDBefore + "\x00scope_a scope_b")
	things, _ = c.Collect(context.Background())
	if len(things) != 1 {
		t.Fatalf("same-account scope change cleared things: %+v", things)
	}
	if len(c.docs.scopesMissing()) != 0 {
		t.Fatalf("same-account scope change kept missingScopes: %+v", c.docs.scopesMissing())
	}

	// Switching to a different OpenID clears prior account's things, seen state, cursor, and auto docs.
	c.docs.mu.Lock()
	c.docs.docs["https://example.feishu.cn/docx/auto_owned_a"] = &watchedDocument{URL: "https://example.feishu.cn/docx/auto_owned_a", Auto: true}
	c.docs.mu.Unlock()
	c.docs.setLogin("ou_different_account\x00scope_a")
	things, _ = c.Collect(context.Background())
	if len(things) != 0 {
		t.Fatalf("account switch leaked previous account's doc things: %+v", things)
	}
	c.docs.mu.Lock()
	_, autoStillPresent := c.docs.docs["https://example.feishu.cn/docx/auto_owned_a"]
	watchedDoc := c.docs.docs[link]
	seenCount := len(watchedDoc.Seen)
	cursorAfter := watchedDoc.Cursor
	c.docs.mu.Unlock()
	if autoStillPresent || seenCount != 0 || cursorAfter != "" {
		t.Fatalf("account switch left stale doc state: auto=%v seen=%d cursor=%q", autoStillPresent, seenCount, cursorAfter)
	}

	// Re-collect as the fake signed-in user, then sign out -> Collect must return empty.
	if !c.pollDocuments(context.Background()) {
		t.Fatal("re-poll after account switch did not collect doc comment")
	}
	things, _ = c.Collect(context.Background())
	if len(things) != 1 {
		t.Fatalf("expected 1 thing before logout, got %+v", things)
	}
	t.Setenv("LARKCLI_FAKE_SCENARIO", "not_logged_in")
	bin, err := filepath.Abs(filepath.Join("..", "..", "larkcli", "testdata", "fake-lark-cli.sh"))
	if err != nil {
		t.Fatal(err)
	}
	c.runner = adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: time.Second, Now: c.now})
	if c.pollDocuments(context.Background()) {
		t.Fatal("logged-out poll unexpectedly reported moved=true")
	}
	things, _ = c.Collect(context.Background())
	if len(things) != 0 {
		t.Fatalf("logged-out Collect leaked stale doc things: %+v", things)
	}
}

// P1-02 regression: Logout and account switching via Status/login clear all cached document state
// immediately — even when Collect runs before any subsequent document poll — while preserving watch
// options and same-account scope refreshes.
func TestLogoutAndAccountSwitchClearDocCommentsBeforeNextPoll(t *testing.T) {
	dir := t.TempDir()
	authFile := filepath.Join(dir, "auth.json")
	writeAuth := func(raw string) {
		t.Helper()
		if err := os.WriteFile(authFile, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fakeBin := filepath.Join(dir, "fake-lark-cli.sh")
	script := `#!/bin/sh
set -eu
case " $* " in
  *" --version "*) echo "lark-cli version 1.0.99" ;;
  *" auth status "*) cat ` + strconv.Quote(authFile) + ` ;;
  *" auth logout "*) echo '{"ok":true,"data":{}}' ;;
  *" drive +inspect "*)
    echo '{"ok":true,"data":{"file_token":"doxcnPrivA","title":"Account A Private Doc","file_type":"docx","url":"https://example.feishu.cn/docx/doxcnPrivA","canonical_url":"https://example.feishu.cn/docx/doxcnPrivA"}}'
    ;;
  *" drive +list-comments "*)
    echo '{"ok":true,"data":{"items":[{"comment_id":"cmt_priv_a","user_id":"ou_peer","create_time":"2030-01-02T10:00:00Z","update_time":"2030-01-02T10:00:00Z","quote":"Confidential","content":{"elements":[{"type":"person","person":{"user_id":"ou_acct_a"}},{"type":"text_run","text_run":{"text":" private note for A"}}]}}],"has_more":false}}'
    ;;
  *" drive +list-replies "*)
    echo '{"ok":true,"data":{"items":[],"has_more":false}}'
    ;;
  *) echo '{"ok":true,"data":{}}' ;;
esac
`
	if err := os.WriteFile(fakeBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2030, 1, 2, 12, 0, 0, 0, time.UTC)
	newConn := func() *Connector {
		return &Connector{
			runner: adapter.New(adapter.Config{Bin: fakeBin, Profile: "example", Timeout: time.Second, Now: func() time.Time { return now }}),
			docs:   newDocumentInbox(),
			now:    func() time.Time { return now },
		}
	}

	scopes := "im:chat:read im:message:readonly im:message.group_msg:get_as_user im:message.p2p_msg:get_as_user im:message.reactions:read search:message search:docs:read contact:user:search docs:document.content:read docs:document.comment:read wiki:space:retrieve wiki:node:retrieve"
	acctAAuth := `{"appId":"cli_test","brand":"feishu","identity":"user","identities":{"user":{"status":"ready","available":true,"openId":"ou_acct_a","userName":"Account A","tokenStatus":"valid","scope":"` + scopes + `","expiresAt":"2030-01-08T12:00:00Z","refreshExpiresAt":"2030-01-15T12:00:00Z"}}}`
	acctBAuth := `{"appId":"cli_test","brand":"feishu","identity":"user","identities":{"user":{"status":"ready","available":true,"openId":"ou_acct_b","userName":"Account B","tokenStatus":"valid","scope":"` + scopes + `","expiresAt":"2030-01-08T12:00:00Z","refreshExpiresAt":"2030-01-15T12:00:00Z"}}}`
	link := "https://example.feishu.cn/docx/doxcnPrivA"

	t.Run("Logout clears cached doc things, seen, cursor, and auto docs immediately without next poll", func(t *testing.T) {
		writeAuth(acctAAuth)
		c := newConn()
		if err := c.SetOptions(json.RawMessage(`{"documents":["` + link + `"]}`)); err != nil {
			t.Fatal(err)
		}
		if !c.pollDocuments(context.Background()) {
			t.Fatal("Account A initial poll did not move")
		}
		c.docs.mu.Lock()
		c.docs.docs["https://example.feishu.cn/docx/auto_a"] = &watchedDocument{URL: "https://example.feishu.cn/docx/auto_a", Auto: true}
		genBefore := c.docs.gen
		c.docs.mu.Unlock()
		if things, _ := c.Collect(context.Background()); len(things) != 1 {
			t.Fatalf("expected 1 cached thing for Account A, got %+v", things)
		}

		// Logout -> Account B signs in -> Collect runs WITHOUT any intervening document poll.
		if err := c.Logout(context.Background()); err != nil {
			t.Fatal(err)
		}
		writeAuth(acctBAuth)
		now = now.Add(time.Minute)
		if st := c.Status(context.Background()); st.State != connectorwire.StateOK || st.Account != "Account B" {
			t.Fatalf("Account B status = %+v", st)
		}
		if things, _ := c.Collect(context.Background()); len(things) != 0 {
			t.Fatalf("Account B Collect leaked Account A cached doc things after Logout: %+v", things)
		}
		c.docs.mu.Lock()
		genAfter := c.docs.gen
		_, hasAuto := c.docs.docs["https://example.feishu.cn/docx/auto_a"]
		docA := c.docs.docs[link]
		seenLen, cursor := len(docA.Seen), docA.Cursor
		optsDocs := append([]string(nil), c.docs.options.Documents...)
		c.docs.mu.Unlock()
		if genAfter <= genBefore || hasAuto || seenLen != 0 || cursor != "" {
			t.Fatalf("Logout did not reset doc state: gen %d->%d auto=%v seen=%d cursor=%q", genBefore, genAfter, hasAuto, seenLen, cursor)
		}
		if !slices.Equal(optsDocs, []string{link}) {
			t.Fatalf("Logout lost configured watch list: %+v", optsDocs)
		}
	})

	t.Run("External account switch clears cached doc things on Status before Collect with no poll", func(t *testing.T) {
		writeAuth(acctAAuth)
		c := newConn()
		if err := c.SetOptions(json.RawMessage(`{"documents":["` + link + `"]}`)); err != nil {
			t.Fatal(err)
		}
		if !c.pollDocuments(context.Background()) {
			t.Fatal("Account A initial poll did not move")
		}
		if things, _ := c.Collect(context.Background()); len(things) != 1 {
			t.Fatalf("expected 1 cached thing for Account A, got %+v", things)
		}

		// Simulate out-of-band CLI account switch without calling c.Logout or c.pollDocuments.
		writeAuth(acctBAuth)
		now = now.Add(time.Minute)
		if st := c.Status(context.Background()); st.State != connectorwire.StateOK || st.Account != "Account B" {
			t.Fatalf("Account B status = %+v", st)
		}
		if things, _ := c.Collect(context.Background()); len(things) != 0 {
			t.Fatalf("Account B Collect leaked Account A cached doc things after Status switch: %+v", things)
		}
	})
}

// P1-03 regression: incomplete comment/reply pagination must not commit doc.Cursor, and an edited
// reply whose revision exceeds its own prior Seen revision must not be suppressed by an unrelated
// newer cursor.
func TestIncompletePaginationDoesNotCommitCursorAndAllowsEditedMentionRecovery(t *testing.T) {
	dir := t.TempDir()
	phaseFile := filepath.Join(dir, "phase")
	writePhase := func(p string) {
		t.Helper()
		if err := os.WriteFile(phaseFile, []byte(p), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fakeBin := filepath.Join(dir, "fake-lark-cli.sh")
	script := `#!/bin/sh
set -eu
PHASE=$(cat ` + strconv.Quote(phaseFile) + `)
case " $* " in
  *" --version "*) echo "lark-cli version 1.0.99" ;;
  *" auth status "*)
    echo '{"appId":"cli_test","brand":"feishu","identity":"user","identities":{"user":{"status":"ready","available":true,"openId":"ou_me","userName":"Alice","tokenStatus":"valid","scope":"im:chat:read im:message:readonly docs:document.comment:read","expiresAt":"2030-01-08T12:00:00Z","refreshExpiresAt":"2030-01-15T12:00:00Z"}}}'
    ;;
  *" drive +inspect "*)
    echo '{"ok":true,"data":{"file_token":"doxcnPage1","title":"Paginated Doc","file_type":"docx","url":"https://example.feishu.cn/docx/doxcnPage1","canonical_url":"https://example.feishu.cn/docx/doxcnPage1"}}'
    ;;
  *" drive +list-comments "*)
    if [ "$PHASE" = "1" ]; then
      # Step 1: Reply R seen at 10:00 without a mention (complete pagination).
      echo '{"ok":true,"data":{"items":[{"comment_id":"cmt_target","user_id":"ou_peer_a","create_time":"2030-01-02T09:55:00Z","update_time":"2030-01-02T10:00:00Z","content":{"elements":[{"type":"text_run","text_run":{"text":"Thread root"}}]},"reply_list":{"replies":[{"reply_id":"rep_r","user_id":"ou_peer_b","create_time":"2030-01-02T10:00:00Z","update_time":"2030-01-02T10:00:00Z","content":{"elements":[{"type":"text_run","text_run":{"text":"Initial draft"}}]}}],"has_more":false}}],"has_more":false}}'
    elif [ "$PHASE" = "2" ]; then
      # Step 2: Unrelated comment at 10:10 on page 1, but has_more=true with missing page_token!
      echo '{"ok":true,"data":{"items":[{"comment_id":"cmt_newer","user_id":"ou_peer_c","create_time":"2030-01-02T10:10:00Z","update_time":"2030-01-02T10:10:00Z","content":{"elements":[{"type":"text_run","text_run":{"text":"Unrelated newer comment"}}]},"reply_list":{"replies":[],"has_more":false}}],"has_more":true,"page_token":""}}'
    else
      # Step 3: Pagination recovers; reply R was edited at 10:05 to mention ou_me.
      echo '{"ok":true,"data":{"items":[{"comment_id":"cmt_newer","user_id":"ou_peer_c","create_time":"2030-01-02T10:10:00Z","update_time":"2030-01-02T10:10:00Z","content":{"elements":[{"type":"text_run","text_run":{"text":"Unrelated newer comment"}}]},"reply_list":{"replies":[],"has_more":false}},{"comment_id":"cmt_target","user_id":"ou_peer_a","create_time":"2030-01-02T09:55:00Z","update_time":"2030-01-02T10:05:00Z","content":{"elements":[{"type":"text_run","text_run":{"text":"Thread root"}}]},"reply_list":{"replies":[{"reply_id":"rep_r","user_id":"ou_peer_b","create_time":"2030-01-02T10:00:00Z","update_time":"2030-01-02T10:05:00Z","content":{"elements":[{"type":"person","person":{"user_id":"ou_me"}},{"type":"text_run","text_run":{"text":" edited to mention you"}}]}}],"has_more":false}}],"has_more":false}}'
    fi
    ;;
  *" drive +list-replies "*)
    echo '{"ok":true,"data":{"items":[],"has_more":false}}'
    ;;
  *) echo '{"ok":true,"data":{}}' ;;
esac
`
	if err := os.WriteFile(fakeBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2030, 1, 2, 12, 0, 0, 0, time.UTC)
	c := &Connector{
		runner: adapter.New(adapter.Config{Bin: fakeBin, Profile: "example", Timeout: time.Second, Now: func() time.Time { return now }}),
		docs:   newDocumentInbox(),
		now:    func() time.Time { return now },
	}
	link := "https://example.feishu.cn/docx/doxcnPage1"
	if err := c.SetOptions(json.RawMessage(`{"documents":["` + link + `"]}`)); err != nil {
		t.Fatal(err)
	}

	// Phase 1: reply R seen at 10:00 without mention -> cursor commits at 10:00, no alert.
	writePhase("1")
	if c.pollDocuments(context.Background()) {
		t.Fatal("phase 1 non-mention should not produce an alert")
	}
	c.docs.mu.Lock()
	cursorAfter1 := c.docs.docs[link].Cursor
	c.docs.mu.Unlock()
	if cursorAfter1 != "2030-01-02T10:00:00Z" {
		t.Fatalf("cursor after phase 1 = %q, want 2030-01-02T10:00:00Z", cursorAfter1)
	}

	// Phase 2: incomplete pagination (has_more=true, empty page_token) -> cursor MUST NOT advance to 10:10!
	writePhase("2")
	if c.pollDocuments(context.Background()) {
		t.Fatal("phase 2 unrelated comment should not produce an alert")
	}
	c.docs.mu.Lock()
	cursorAfter2 := c.docs.docs[link].Cursor
	c.docs.mu.Unlock()
	if cursorAfter2 != "2030-01-02T10:00:00Z" {
		t.Fatalf("incomplete pagination advanced cursor to %q (want unchanged 2030-01-02T10:00:00Z)", cursorAfter2)
	}

	// Even if doc.Cursor was already at 10:10 from an earlier complete poll, an unseen edit of R at
	// 10:05 (> R's stored Seen 10:00) MUST still be admitted when pagination recovers in Phase 3.
	c.docs.mu.Lock()
	c.docs.docs[link].Cursor = "2030-01-02T10:10:00Z"
	c.docs.mu.Unlock()
	writePhase("3")
	if !c.pollDocuments(context.Background()) {
		t.Fatal("phase 3 edited mention on reply R was suppressed")
	}
	things, _ := c.Collect(context.Background())
	if len(things) != 1 || things[0].Tier != connectorwire.TierAction || !strings.Contains(things[0].Preview, "edited to mention you") {
		t.Fatalf("phase 3 things = %+v", things)
	}
}

// P1-04 regression: replying in a thread must only admit subsequent peer replies chronologically,
// never retroactively admitting an earlier ordinary root comment or earlier peer reply.
func TestSelfReplyDoesNotRetroactivelyAdmitEarlierOrdinaryComment(t *testing.T) {
	c := &Connector{docs: newDocumentInbox(), now: func() time.Time { return time.Date(2030, 1, 2, 12, 0, 0, 0, time.UTC) }}
	doc := &watchedDocument{
		URL:       "https://example.feishu.cn/docx/doxcnChrono",
		Canonical: "https://example.feishu.cn/docx/doxcnChrono",
		Token:     "doxcnChrono",
		Title:     "Chronological Participation Doc",
		Type:      "docx",
		Seen:      map[string]string{},
		Things:    map[string]connectorwire.InboxThing{},
	}
	c.docs.docs[doc.URL] = doc

	root := adapter.Comment{
		ID:         "cmt_ordinary",
		UserID:     "ou_peer_a",
		CreateTime: json.RawMessage(`"2030-01-02T10:00:00Z"`),
		UpdateTime: json.RawMessage(`"2030-01-02T10:05:00Z"`),
		Content:    json.RawMessage(`{"elements":[{"type":"text_run","text_run":{"text":"Ordinary root without mention"}}]}`),
	}
	// Include both an earlier peer reply (10:02) and user's own reply (10:05), supplied out of order.
	repliesBeforePeerFollowup := []adapter.Reply{
		{
			ID:         "rep_me",
			UserID:     "ou_me",
			CreateTime: json.RawMessage(`"2030-01-02T10:05:00Z"`),
			Content:    json.RawMessage(`{"elements":[{"type":"text_run","text_run":{"text":"I will take a look"}}]}`),
		},
		{
			ID:         "rep_peer_earlier",
			UserID:     "ou_peer_b",
			CreateTime: json.RawMessage(`"2030-01-02T10:02:00Z"`),
			Content:    json.RawMessage(`{"elements":[{"type":"text_run","text_run":{"text":"Earlier peer note before I joined"}}]}`),
		},
	}

	moved, cursor := c.consumeComment(doc, root, repliesBeforePeerFollowup, "ou_me", "", i18n.ZhHans, c.docs.gen)
	if moved {
		t.Fatalf("self reply retroactively admitted earlier ordinary comment/reply: %+v", c.docs.things)
	}
	if len(c.docs.things) != 0 {
		t.Fatalf("unexpected inbox things before post-participation reply: %+v", c.docs.things)
	}

	// Next poll: a colleague replies at 10:10 AFTER user's 10:05 participation -> MUST be admitted,
	// even though rep_me is already recorded in doc.Seen!
	repliesWithFollowup := append(repliesBeforePeerFollowup, adapter.Reply{
		ID:         "rep_peer_after",
		UserID:     "ou_peer_c",
		CreateTime: json.RawMessage(`"2030-01-02T10:10:00Z"`),
		Content:    json.RawMessage(`{"elements":[{"type":"text_run","text_run":{"text":"Thanks, updated the numbers"}}]}`),
	})
	moved, _ = c.consumeComment(doc, root, repliesWithFollowup, "ou_me", cursor, i18n.ZhHans, c.docs.gen)
	if !moved {
		t.Fatal("post-participation peer reply was not admitted")
	}
	thing := c.docs.things["doc:"+doc.URL+":"+root.ID]
	if !strings.Contains(thing.Preview, "Thanks, updated the numbers") {
		t.Fatalf("unexpected post-participation thing = %+v", thing)
	}
}
