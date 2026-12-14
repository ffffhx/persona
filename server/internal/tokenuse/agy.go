package tokenuse

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

const Agy = "agy"

type agyStepJSON struct {
	Index  *int64    `json:"step_index"`
	Status string    `json:"status"`
	At     time.Time `json:"created_at"`
	Model  string    `json:"model"`
	Input  int64     `json:"input_tokens"`
	Output int64     `json:"output_tokens"`
	Read   int64     `json:"cache_read_tokens"`
	Write  int64     `json:"cache_write_tokens"`
}

// AgyParser reads an AGY transcript in order and carries the latest non-empty
// step model forward to steps that omit "model" (such as SYSTEM CHECKPOINT
// auto-compaction steps), preventing them from showing up as "unknown model".
func AgyParser(session string) Parser { return &agyParser{session: session} }

type agyParser struct {
	session   string
	lastModel string
}

func (p *agyParser) Line(line []byte) (Record, bool) {
	var step agyStepJSON
	if json.Unmarshal(bytes.TrimPrefix(line, []byte("\xef\xbb\xbf")), &step) != nil {
		return Record{}, false
	}
	model := strings.TrimSpace(step.Model)
	if model != "" {
		p.lastModel = model
	} else {
		model = p.lastModel
	}
	return agyStepRecord(step, p.session, model)
}

// AgyStep reads a completed AGY transcript step, including system checkpoint requests.
// Cache reads are separate from input. Reasoning is already included in output.
func AgyStep(line []byte, session string) (Record, bool) {
	var step agyStepJSON
	if json.Unmarshal(bytes.TrimPrefix(line, []byte("\xef\xbb\xbf")), &step) != nil {
		return Record{}, false
	}
	return agyStepRecord(step, session, strings.TrimSpace(step.Model))
}

func agyStepRecord(step agyStepJSON, session, model string) (Record, bool) {
	if step.Status != "DONE" || step.At.IsZero() || step.Index == nil || *step.Index < 0 {
		return Record{}, false
	}
	t := Tokens{Input: step.Input, Output: step.Output, CacheRead: step.Read, CacheWrite: step.Write}
	if t.Zero() || t.Input < 0 || t.Output < 0 || t.CacheRead < 0 || t.CacheWrite < 0 {
		return Record{}, false
	}
	return Record{Agent: Agy, Session: session, Model: model, Time: step.At, Tokens: t,
		Key: session + ":" + strconv.FormatInt(*step.Index, 10) + ":" + step.At.UTC().Format(time.RFC3339Nano)}, true
}
