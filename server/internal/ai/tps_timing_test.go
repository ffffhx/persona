package ai

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestWithTimingCompletionsMessagesAndResponses(t *testing.T) {
	var mu sync.Mutex
	cur := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	prevNow := timingNow
	timingNow = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return cur
	}
	t.Cleanup(func() { timingNow = prevNow })
	advance := func(d time.Duration) {
		mu.Lock()
		cur = cur.Add(d)
		mu.Unlock()
	}

	t.Run("chat_completions", func(t *testing.T) {
		firstSeen := make(chan struct{})
		var once sync.Once
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			advance(12 * time.Millisecond)
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			fmt.Fprint(w, "data: {\"model\":\"test-chat\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"he\"}}]}\n\n")
			if flusher != nil {
				flusher.Flush()
			}
			<-firstSeen
			advance(25 * time.Millisecond)
			fmt.Fprint(w, "data: {\"model\":\"test-chat\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"llo\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":20}}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
		}))
		defer srv.Close()

		var gotTiming Timing
		var gotReply Reply
		c := New(Config{API: "chat", BaseURL: srv.URL, APIKey: "k", Model: "test-chat"}).
			WithTiming(func(reply Reply, timing Timing, err error) {
				gotReply = reply
				gotTiming = timing
			})
		reply, err := c.Chat(context.Background(), Request{
			Messages: []Message{{Role: RoleUser, Content: "hello"}},
			OnText:   func(string) { once.Do(func() { close(firstSeen) }) },
		})
		if err != nil {
			t.Fatalf("Chat failed: %v", err)
		}
		if reply.Text != "hello" || gotReply.Usage.OutputTokens != 20 {
			t.Fatalf("unexpected reply: %+v", gotReply)
		}
		if gotTiming.TTFBMS() != 12 || gotTiming.TTFTMS() != 12 || gotTiming.GenDurationMS() != 25 {
			t.Fatalf("expected deterministic timing metrics (12/12/25), got ttfb=%d ttft=%d gen=%d",
				gotTiming.TTFBMS(), gotTiming.TTFTMS(), gotTiming.GenDurationMS())
		}
	})

	t.Run("messages", func(t *testing.T) {
		firstSeen := make(chan struct{})
		var once sync.Once
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			advance(15 * time.Millisecond)
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			fmt.Fprint(w, "data: {\"type\":\"message_start\",\"message\":{\"model\":\"test-msg\",\"usage\":{\"input_tokens\":5}}}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"hel\"}}\n\n")
			if flusher != nil {
				flusher.Flush()
			}
			<-firstSeen
			advance(30 * time.Millisecond)
			fmt.Fprint(w, "data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"lo\"}}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":12}}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"message_stop\"}\n\n")
		}))
		defer srv.Close()

		var gotTiming Timing
		c := New(Config{API: "messages", BaseURL: srv.URL, APIKey: "k", Model: "test-msg"}).
			WithTiming(func(_ Reply, timing Timing, _ error) { gotTiming = timing })
		reply, err := c.Chat(context.Background(), Request{
			Messages:  []Message{{Role: RoleUser, Content: "hi"}},
			MaxTokens: 32,
			OnText:    func(string) { once.Do(func() { close(firstSeen) }) },
		})
		if err != nil || reply.Text != "hello" {
			t.Fatalf("Chat failed: reply=%+v err=%v", reply, err)
		}
		if gotTiming.TTFBMS() != 15 || gotTiming.TTFTMS() != 15 || gotTiming.GenDurationMS() != 30 {
			t.Fatalf("expected deterministic timing metrics (15/15/30), got ttfb=%d ttft=%d gen=%d",
				gotTiming.TTFBMS(), gotTiming.TTFTMS(), gotTiming.GenDurationMS())
		}
	})

	t.Run("responses", func(t *testing.T) {
		firstSeen := make(chan struct{})
		var once sync.Once
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			advance(18 * time.Millisecond)
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n")
			if flusher != nil {
				flusher.Flush()
			}
			<-firstSeen
			advance(35 * time.Millisecond)
			fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"!\"}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"model\":\"test-resp\",\"usage\":{\"input_tokens\":5,\"output_tokens\":8}}}\n\n")
		}))
		defer srv.Close()

		var gotTiming Timing
		c := New(Config{API: "responses", BaseURL: srv.URL, APIKey: "k", Model: "test-resp"}).
			WithTiming(func(_ Reply, timing Timing, _ error) { gotTiming = timing })
		reply, err := c.Chat(context.Background(), Request{
			Messages: []Message{{Role: RoleUser, Content: "hi"}},
			OnText:   func(string) { once.Do(func() { close(firstSeen) }) },
		})
		if err != nil || reply.Text != "ok!" {
			t.Fatalf("Chat failed: reply=%+v err=%v", reply, err)
		}
		if gotTiming.TTFBMS() != 18 || gotTiming.TTFTMS() != 18 || gotTiming.GenDurationMS() != 35 {
			t.Fatalf("expected deterministic timing metrics (18/18/35), got ttfb=%d ttft=%d gen=%d",
				gotTiming.TTFBMS(), gotTiming.TTFTMS(), gotTiming.GenDurationMS())
		}
	})

	t.Run("hidden_reasoning_tokens_excluded_when_unstreamed", func(t *testing.T) {
		firstSeen := make(chan struct{})
		var once sync.Once
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			advance(500 * time.Millisecond)
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			fmt.Fprint(w, "data: {\"model\":\"test-reason\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"yes\"}}]}\n\n")
			if flusher != nil {
				flusher.Flush()
			}
			<-firstSeen
			advance(250 * time.Millisecond)
			fmt.Fprint(w, "data: {\"model\":\"test-reason\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"!\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":520,\"completion_tokens_details\":{\"reasoning_tokens\":500}}}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
		}))
		defer srv.Close()

		var gotTiming Timing
		c := New(Config{API: "chat", BaseURL: srv.URL, APIKey: "k", Model: "test-reason"}).
			WithTiming(func(_ Reply, timing Timing, _ error) { gotTiming = timing })
		reply, err := c.Chat(context.Background(), Request{
			Messages: []Message{{Role: RoleUser, Content: "think"}},
			OnText:   func(string) { once.Do(func() { close(firstSeen) }) },
		})
		if err != nil || reply.Text != "yes!" {
			t.Fatalf("Chat failed: reply=%+v err=%v", reply, err)
		}
		if gotTiming.HiddenThinkingTokens() != 500 || reply.Usage.OutputTokens-gotTiming.HiddenThinkingTokens() != 20 {
			t.Fatalf("expected hiddenThinkingTokens=500 (visible=20), got hidden=%d total=%d",
				gotTiming.HiddenThinkingTokens(), reply.Usage.OutputTokens)
		}
	})
}
