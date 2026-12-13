package turnrecovery

import (
	"slices"
	"testing"
)

func TestDesyncWordsAndTools(t *testing.T) {
	const (
		cancelled = "agent executor error: expected pending tool step at index 7, got status CORTEX_STEP_STATUS_CANCELED"
		done      = "agent executor error: expected pending tool step at index 7, got status CORTEX_STEP_STATUS_DONE"
		replaced  = "agent executor error: expected tool step at index 7, got CORTEX_STEP_TYPE_PLANNER_RESPONSE"
	)
	if !DesyncWords(cancelled) || DesyncCollision(cancelled) {
		t.Fatalf("cancelled desync: words=%v collision=%v", DesyncWords(cancelled), DesyncCollision(cancelled))
	}
	if !DesyncCollision(done) || !DesyncCollision(replaced) {
		t.Fatalf("collision variants: done=%v replaced=%v", DesyncCollision(done), DesyncCollision(replaced))
	}
	if got := DesyncTools(cancelled + " (not run: run_command, call_mcp_tool)"); !slices.Equal(got, []string{"run_command", "call_mcp_tool"}) {
		t.Fatalf("cancelled tools = %v", got)
	}
	if got := DesyncTools(done + " (not run: run_command)"); got != nil {
		t.Fatalf("collision must not list tools as not run: %v", got)
	}
}

func TestInvalidArgumentWords(t *testing.T) {
	const (
		bareText   = "INVALID_ARGUMENT (code 400): Request contains an invalid argument."
		desyncText = "agent executor error: expected pending tool step at index 7, got status CORTEX_STEP_STATUS_CANCELED"
	)
	for _, text := range []string{
		bareText,
		"INVALID_ARGUMENT (code 400): Request contains an invalid argument",
		"Request contains an invalid argument.",
		"Request contains an invalid argument",
		bareText + " (not run: run_command)",
		bareText + " (not run: run_command, call_mcp_tool)",
		"  " + bareText + "  ",
	} {
		if !InvalidArgumentWords(text) {
			t.Errorf("%q: not read as the bare 400", text)
		}
	}
	for _, text := range []string{
		"",
		bareText + " (INVALID_MEDIA)",
		bareText + " The input token count exceeds the maximum number of tokens allowed.",
		"INVALID_ARGUMENT (code 400): Unable to process input image.",
		"INVALID_ARGUMENT (code 400): Request contains an invalid argument: context window exceeded.",
		"FAILED_PRECONDITION (code 400): Request contains an invalid argument.",
		"INVALID_ARGUMENT (code 403): Request contains an invalid argument.",
		"API Error: 400 Request contains an invalid argument.",
		bareText + " (not run: a b)",
		bareText + " (not run: 1, 2, 3, 4, 5, 6, 7, 8, 9)",
		desyncText,
	} {
		if InvalidArgumentWords(text) {
			t.Errorf("%q: read as the bare 400", text)
		}
	}
}
