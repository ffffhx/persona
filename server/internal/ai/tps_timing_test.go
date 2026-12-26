package ai

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestWithTimingCompletionsMessagesAndResponses(t *testing.T) {
	t.Run("chat_completions", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			time.Sleep(15 * time.Millisecond)
			fmt.Fprint(w, "data: {\"model\":\"test-chat\",\"choices\":[{\"index\":0,\"delta\":{\"reasoning_content\":\"think\"}}]}\n\n")
			if flusher != nil {
				flusher.Flush()
			}
			time.Sleep(25 * time.Millisecond)
			fmt.Fprint(w, "data: {\"model\":\"test-chat\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":20}}\n\n")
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
		reply, err := c.Chat(context.Background(), Request{Messages: []Message{{Role: RoleUser, Content: "hello"}}})
		if err != nil {
			t.Fatalf("Chat failed: %v", err)
		}
		if reply.Text != "hi" || gotReply.Usage.OutputTokens != 20 {
			t.Fatalf("unexpected reply: %+v", gotReply)
		}
		if gotTiming.TTFBMS() <= 0 || gotTiming.TTFTMS() < 10 || gotTiming.GenDurationMS() < 15 {
			t.Fatalf("expected positive timing metrics, got %+v", gotTiming)
		}
	})

	t.Run("messages", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			fmt.Fprint(w, "data: {\"type\":\"message_start\",\"message\":{\"model\":\"test-msg\",\"usage\":{\"input_tokens\":5}}}\n\n")
			time.Sleep(15 * time.Millisecond)
			fmt.Fprint(w, "data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"hel\"}}\n\n")
			if flusher != nil {
				flusher.Flush()
			}
			time.Sleep(25 * time.Millisecond)
			fmt.Fprint(w, "data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"lo\"}}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":12}}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"message_stop\"}\n\n")
		}))
		defer srv.Close()

		var gotTiming Timing
		c := New(Config{API: "messages", BaseURL: srv.URL, APIKey: "k", Model: "test-msg"}).
			WithTiming(func(_ Reply, timing Timing, _ error) { gotTiming = timing })
		reply, err := c.Chat(context.Background(), Request{Messages: []Message{{Role: RoleUser, Content: "hi"}}, MaxTokens: 32})
		if err != nil || reply.Text != "hello" {
			t.Fatalf("Chat failed: reply=%+v err=%v", reply, err)
		}
		if gotTiming.TTFBMS() <= 0 || gotTiming.TTFTMS() < 10 || gotTiming.GenDurationMS() < 15 {
			t.Fatalf("expected positive timing metrics, got %+v", gotTiming)
		}
	})

	t.Run("responses", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			time.Sleep(15 * time.Millisecond)
			fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n")
			if flusher != nil {
				flusher.Flush()
			}
			time.Sleep(25 * time.Millisecond)
			fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"!\"}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"model\":\"test-resp\",\"usage\":{\"input_tokens\":5,\"output_tokens\":8}}}\n\n")
		}))
		defer srv.Close()

		var gotTiming Timing
		c := New(Config{API: "responses", BaseURL: srv.URL, APIKey: "k", Model: "test-resp"}).
			WithTiming(func(_ Reply, timing Timing, _ error) { gotTiming = timing })
		reply, err := c.Chat(context.Background(), Request{Messages: []Message{{Role: RoleUser, Content: "hi"}}})
		if err != nil || reply.Text != "ok!" {
			t.Fatalf("Chat failed: reply=%+v err=%v", reply, err)
		}
		if gotTiming.TTFBMS() <= 0 || gotTiming.TTFTMS() < 10 || gotTiming.GenDurationMS() < 15 {
			t.Fatalf("expected positive timing metrics, got %+v", gotTiming)
		}
	})
}
