package parkwatch

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// A to-do with no Agent registered an outside wait and was parked on it. Its supervisor then asked the owner instead:
// that review replaced the wait, so the to-do is not parked on it again once the owner answered.
func TestReplacedWait(t *testing.T) {
	dealt := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name                  string
		waitingOn, parkReason string
		followed              bool
		dealtAt               time.Time
		want                  bool
	}{
		{name: "a later review replaced the park on the same words", waitingOn: "release verification", parkReason: "release verification", followed: true, want: true},
		{name: "the automatic park is still the latest review", waitingOn: "release verification", parkReason: "release verification"},
		{name: "the to-do waits on other words now", waitingOn: "the vendor's reply", parkReason: "release verification", followed: true},
		{name: "the replaced park was dealt with, so the same words are a new wait", waitingOn: "release verification", parkReason: "release verification", followed: true, dealtAt: dealt},
		{name: "no wait is left on the to-do", parkReason: "", followed: true},
	} {
		if got := ReplacedWait(tc.waitingOn, tc.parkReason, tc.followed, tc.dealtAt); got != tc.want {
			t.Errorf("%s: ReplacedWait = %v, want %v", tc.name, got, tc.want)
		}
	}
}

type replacedWaitCalls struct {
	steps   []string
	logs    []string
	marked  bool
	markErr error
	editErr error
}

func (c *replacedWaitCalls) mark(_ context.Context, id string, at, now time.Time) (bool, error) {
	c.steps = append(c.steps, "mark "+id+" "+at.Format(time.RFC3339)+" "+now.Format(time.RFC3339))
	return c.marked, c.markErr
}

func (c *replacedWaitCalls) clearWait(_ context.Context, id string) error {
	c.steps = append(c.steps, "clear "+id)
	return c.editErr
}

func (c *replacedWaitCalls) logf(format string, _ ...any) { c.logs = append(c.logs, format) }

func TestClearReplacedWait(t *testing.T) {
	at := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	now := at.Add(time.Hour)
	ctx := context.Background()

	// The ledger is marked first, then the wait comes off.
	c := &replacedWaitCalls{marked: true}
	if !ClearReplacedWait(ctx, c.mark, c.clearWait, c.logf, "todo_1", "release verification", at, now) {
		t.Fatal("the replaced wait was not cleared")
	}
	if want := []string{"mark todo_1 2026-12-23T09:00:00Z 2026-12-23T10:00:00Z", "clear todo_1"}; strings.Join(c.steps, "|") != strings.Join(want, "|") {
		t.Fatalf("steps = %q, want %q", c.steps, want)
	}
	if len(c.logs) != 1 || !strings.Contains(c.logs[0], "cleared, not parked again") {
		t.Fatalf("logs = %q", c.logs)
	}

	// Already dealt with (another look got there first): the to-do is left alone.
	c = &replacedWaitCalls{}
	if ClearReplacedWait(ctx, c.mark, c.clearWait, c.logf, "todo_1", "release verification", at, now) || len(c.steps) != 1 || len(c.logs) != 0 {
		t.Fatalf("an unmarked park was cleared: steps %q, logs %q", c.steps, c.logs)
	}

	// The ledger cannot be written: nothing is taken off the to-do.
	c = &replacedWaitCalls{markErr: errors.New("store down")}
	if ClearReplacedWait(ctx, c.mark, c.clearWait, c.logf, "todo_1", "release verification", at, now) || len(c.steps) != 1 || len(c.logs) != 1 {
		t.Fatalf("a failed mark went on: steps %q, logs %q", c.steps, c.logs)
	}

	// The to-do's edit fails after the mark: reported as not cleared, so the caller keeps the to-do as it read it.
	c = &replacedWaitCalls{marked: true, editErr: errors.New("store down")}
	if ClearReplacedWait(ctx, c.mark, c.clearWait, c.logf, "todo_1", "release verification", at, now) || len(c.steps) != 2 || len(c.logs) != 1 {
		t.Fatalf("a failed edit was reported as cleared: steps %q, logs %q", c.steps, c.logs)
	}
}

func TestKeepReplacedWait(t *testing.T) {
	at := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	ctx := context.Background()

	// A wait saved again on purpose marks the replaced park and never takes the wait off.
	c := &replacedWaitCalls{marked: true}
	if !KeepReplacedWait(ctx, c.mark, c.logf, "todo_1", at, at.Add(time.Hour)) || len(c.steps) != 1 || len(c.logs) != 0 {
		t.Fatalf("the saved wait was not kept: steps %q, logs %q", c.steps, c.logs)
	}
	c = &replacedWaitCalls{}
	if KeepReplacedWait(ctx, c.mark, c.logf, "todo_1", at, at.Add(time.Hour)) {
		t.Fatal("an already marked park was reported as changed")
	}
	c = &replacedWaitCalls{markErr: errors.New("store down")}
	if KeepReplacedWait(ctx, c.mark, c.logf, "todo_1", at, at.Add(time.Hour)) || len(c.logs) != 1 {
		t.Fatalf("a failed mark was reported as kept: logs %q", c.logs)
	}
}
