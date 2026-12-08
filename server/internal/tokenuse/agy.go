package tokenuse

import (
	"encoding/json"
	"strconv"
	"time"
)

const Agy = "agy"

// AgyStep reads a completed AGY transcript step, including system checkpoint requests.
// Cache reads are separate from input. Reasoning is already included in output.
func AgyStep(line []byte, session string) (Record, bool) {
	var step struct {
		Index  *int64    `json:"step_index"`
		Status string    `json:"status"`
		At     time.Time `json:"created_at"`
		Model  string    `json:"model"`
		Input  int64     `json:"input_tokens"`
		Output int64     `json:"output_tokens"`
		Read   int64     `json:"cache_read_tokens"`
		Write  int64     `json:"cache_write_tokens"`
	}
	if json.Unmarshal(line, &step) != nil || step.Status != "DONE" || step.At.IsZero() || step.Index == nil || *step.Index < 0 {
		return Record{}, false
	}
	t := Tokens{Input: step.Input, Output: step.Output, CacheRead: step.Read, CacheWrite: step.Write}
	if t.Zero() || t.Input < 0 || t.Output < 0 || t.CacheRead < 0 || t.CacheWrite < 0 {
		return Record{}, false
	}
	return Record{Agent: Agy, Session: session, Model: step.Model, Time: step.At, Tokens: t,
		Key: session + ":" + strconv.FormatInt(*step.Index, 10) + ":" + step.At.UTC().Format(time.RFC3339Nano)}, true
}
