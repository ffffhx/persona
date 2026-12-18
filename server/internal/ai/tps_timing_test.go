package ai

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestStreamingTimingSeparatesTTFTAndGenDuration(t *testing.T) {
	t.Run("messages", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			time.Sleep(80 * time.Millisecond) // TTFT wait
			fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"claude-sonnet-4-6\",\"usage\":{\"input_tokens\":10,\"output_tokens\":1}}}\n\n")
			fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"Hello \"}}\n\n")
			flusher.Flush()
			time.Sleep(240 * time.Millisecond) // generation duration
			fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"world\"}}\n\n")
			fmt.Fprint(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":48}}\n\n")
			fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
			flusher.Flush()
		}))
		defer srv.Close()

		var gotTiming Timing
		var gotReply Reply
		c := New(Config{API: "messages", BaseURL: srv.URL, APIKey: "k", Model: "claude-sonnet-4-6"}).
			WithTiming(func(reply Reply, timing Timing, err error) {
				if err != nil {
					t.Errorf("unexpected err: %v", err)
				}
				gotReply = reply
				gotTiming = timing
			})
		if _, err := c.Complete(context.Background(), "sys", "hi", 64); err != nil {
			t.Fatal(err)
		}
		if gotReply.Usage.OutputTokens != 48 {
			t.Fatalf("OutputTokens = %d, want 48", gotReply.Usage.OutputTokens)
		}
		if gotTiming.TTFTMS < 60 || gotTiming.GenDurationMS < 200 || gotTiming.GenDurationMS >= gotTiming.TTFTMS+240+150 {
			t.Fatalf("unexpected timing: %+v", gotTiming)
		}
	})

	t.Run("responses", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			time.Sleep(70 * time.Millisecond)
			fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"One \"}\n\n")
			flusher.Flush()
			time.Sleep(230 * time.Millisecond)
			fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"two\"}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"model\":\"gpt-6.3-astra\",\"usage\":{\"input_tokens\":20,\"output_tokens\":60}}}\n\n")
			flusher.Flush()
		}))
		defer srv.Close()

		var gotTiming Timing
		var gotReply Reply
		c := New(Config{API: "responses", BaseURL: srv.URL, APIKey: "k", Model: "gpt-6.3-astra"}).
			WithTiming(func(reply Reply, timing Timing, err error) {
				gotReply, gotTiming = reply, timing
			})
		if _, err := c.Complete(context.Background(), "sys", "hi", 64); err != nil {
			t.Fatal(err)
		}
		if gotReply.Usage.OutputTokens != 60 || gotTiming.TTFTMS < 50 || gotTiming.GenDurationMS < 200 {
			t.Fatalf("unexpected responses reply/timing: out=%d timing=%+v", gotReply.Usage.OutputTokens, gotTiming)
		}
	})

	t.Run("chat_completions", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			time.Sleep(70 * time.Millisecond)
			fmt.Fprint(w, "data: {\"model\":\"deepseek-flash\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Alpha \"}}]}\n\n")
			flusher.Flush()
			time.Sleep(230 * time.Millisecond)
			fmt.Fprint(w, "data: {\"model\":\"deepseek-flash\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"beta\"},\"finish_reason\":\"stop\"}]}\n\n")
			fmt.Fprint(w, "data: {\"model\":\"deepseek-flash\",\"choices\":[],\"usage\":{\"prompt_tokens\":12,\"completion_tokens\":90}}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
			flusher.Flush()
		}))
		defer srv.Close()

		var gotTiming Timing
		var gotReply Reply
		c := New(Config{API: "chat", BaseURL: srv.URL, APIKey: "k", Model: "deepseek-flash"}).
			WithTiming(func(reply Reply, timing Timing, err error) {
				gotReply, gotTiming = reply, timing
			})
		if _, err := c.Complete(context.Background(), "sys", "hi", 64); err != nil {
			t.Fatal(err)
		}
		if gotReply.Usage.OutputTokens != 90 || gotTiming.TTFTMS < 50 || gotTiming.GenDurationMS < 200 {
			t.Fatalf("unexpected chat reply/timing: out=%d timing=%+v", gotReply.Usage.OutputTokens, gotTiming)
		}
	})
}
