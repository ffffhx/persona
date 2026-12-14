package proto

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestIsMCPToolRetrySafe(t *testing.T) {
	safe := []string{
		"agents_list",
		"agent_read",
		"machines_list",
		"todo_list",
		"todo_get",
		"todo_decisions",
		"todo_repositories_get",
		"kb_search",
		"kb_list",
		"kb_get",
		"kb_history_status",
		"health_summary",
	}
	for _, name := range safe {
		if !IsMCPToolRetrySafe(name) {
			t.Errorf("IsMCPToolRetrySafe(%q) = false, want true", name)
		}
	}

	unsafe := []string{
		"report_to_supervisor", "mail_read", "agents_list ", "AGENTS_LIST", "subscription_dry_run",
		"",
		"lark_send",
		"lark_reply",
		"lark_agent_reply",
		"mail_send",
		"task_plan",
		"task_spawn",
		"todo_create",
		"todo_update",
		"todo_complete",
		"todo_delete",
		"todo_decision_add",
		"agent_start",
		"agent_send",
		"agent_interrupt",
		"conversation_new",
		"conversation_send",
		"notify_user",
		"urgent_call",
		"ask_user",
		"phone_notify",
		"phone_calendar_create_event",
		"phone_reminders_create",
		"schedule_followup",
		"schedule_routine",
		"kb_update",
		"secret_run",
		"computer_run",
		"custom_unknown_extension_tool",
	}
	for _, name := range unsafe {
		if IsMCPToolRetrySafe(name) {
			t.Errorf("IsMCPToolRetrySafe(%q) = true, want false (side-effecting or unknown tool must not replay blindly)", name)
		}
	}
}

func TestIsTransientRPCError(t *testing.T) {
	transient := []error{
		io.EOF,
		io.ErrUnexpectedEOF,
		io.ErrClosedPipe,
		net.ErrClosed,
		syscall.EPIPE,
		syscall.ECONNRESET,
		syscall.ECONNREFUSED,
		errors.New("rpc: connection closed"),
		fmt.Errorf("wrapped: %w", io.EOF),
		errors.New("node closed connection: EOF"),
		errors.New("Persona hub is not connected"),
	}
	for _, err := range transient {
		if !IsTransientRPCError(err) {
			t.Errorf("IsTransientRPCError(%v) = false, want true", err)
		}
	}

	nonTransient := []error{
		nil,
		context.Canceled,
		context.DeadlineExceeded,
		fmt.Errorf("caller gave up: %w", context.Canceled),
		errors.New("unknown tool foo"),
		errors.New("arguments: invalid JSON"),
		errors.New("permission denied"),
		errors.New("no task \"t1\""),
	}
	for _, err := range nonTransient {
		if IsTransientRPCError(err) {
			t.Errorf("IsTransientRPCError(%v) = true, want false", err)
		}
	}
}

func TestIsTransientHubToolErrorText(t *testing.T) {
	yes := []string{
		"Persona hub error: rpc: connection closed",
		"Persona hub error: EOF",
		"Persona hub error: write: broken pipe",
		"Persona hub error: use of closed network connection",
		"Persona hub error: not connected",
		"Persona hub is not connected",
	}
	for _, text := range yes {
		if !IsTransientHubToolErrorText(text) {
			t.Errorf("IsTransientHubToolErrorText(%q) = false, want true", text)
		}
	}

	no := []string{
		"",
		"unknown tool lark_send",
		"Persona hub error: invalid arguments",
		"Persona hub error: permission denied: connection reset by peer",
		"Persona hub error: permission denied",
		"arguments: title and body are required",
	}
	for _, text := range no {
		if IsTransientHubToolErrorText(text) {
			t.Errorf("IsTransientHubToolErrorText(%q) = true, want false", text)
		}
	}
}

func TestRetryBackoffBoundsAndConcurrency(t *testing.T) {
	b := RetryBackoff{Initial: 100 * time.Millisecond, Max: 800 * time.Millisecond}
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for attempt := range 8 {
				rem := 500 * time.Millisecond
				d := b.NextDelay(attempt, rem)
				if d < time.Millisecond || d > rem {
					t.Errorf("goroutine %d attempt %d: delay %s out of [1ms, %s]", id, attempt, d, rem)
				}
			}
			if d := b.NextDelay(0, 0); d != 0 {
				t.Errorf("zero remaining returned %s, want 0", d)
			}
		}(g)
	}
	wg.Wait()
}
