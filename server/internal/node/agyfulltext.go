package node

import (
	"bytes"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

var (
	agyTruncation     = lazyre.New(`\n<truncated (\d+) bytes>\n`)
	agyTailTruncation = lazyre.New(`\n<truncated (\d+) bytes>$`)
)

func (s *agyStep) truncatedText(field string) *string {
	switch field {
	case "content":
		return &s.Content
	case "thinking":
		return &s.Thinking
	case "error":
		return &s.Error
	default:
		return nil
	}
}

func agyNeedsFullText(step agyStep) bool {
	switch step.Type {
	case "PLANNER_RESPONSE", "GENERIC", "ERROR_MESSAGE", "CHECKPOINT":
	default:
		return false
	}
	for _, field := range step.TruncatedFields {
		if field == "tool_calls" && len(step.ToolCalls) > 0 {
			return true
		}
		if text := step.truncatedText(field); text != nil && (agyTruncation.MatchString(*text) || agyTailTruncation.MatchString(*text)) {
			return true
		}
	}
	return false
}

func agyMatchingFullText(preview, full string) bool {
	for _, m := range agyTruncation.FindAllStringSubmatchIndex(preview, -1) {
		omitted, err := strconv.Atoi(preview[m[2]:m[3]])
		prefix, suffix := preview[:m[0]], preview[m[1]:]
		if err == nil && omitted > 0 && len(full)-len(prefix)-len(suffix) == omitted &&
			strings.HasPrefix(full, prefix) && strings.HasSuffix(full, suffix) {
			return true
		}
	}
	return false
}

func agyMatchingTailTruncation(preview, full string) bool {
	m := agyTailTruncation.FindStringSubmatchIndex(preview)
	if m == nil {
		return false
	}
	omitted, err := strconv.Atoi(preview[m[2]:m[3]])
	prefix := preview[:m[0]]
	return err == nil && omitted > 0 && len(full)-len(prefix) == omitted && strings.HasPrefix(full, prefix)
}

func agyMarshalArg(v any) (string, bool) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", false
	}
	return strings.TrimSuffix(buf.String(), "\n"), true
}

func agyMatchingFullArg(compactVal, fullVal any) bool {
	if compactStr, ok := compactVal.(string); ok {
		if fullStr, ok := fullVal.(string); ok {
			if compactStr == fullStr || agyMatchingFullText(compactStr, fullStr) || agyMatchingTailTruncation(compactStr, fullStr) {
				return true
			}
		}
		if fullJSON, ok := agyMarshalArg(fullVal); ok {
			if compactStr == fullJSON || agyMatchingFullText(compactStr, fullJSON) || agyMatchingTailTruncation(compactStr, fullJSON) {
				return true
			}
		}
		return false
	}
	compactJSON, ok1 := agyMarshalArg(compactVal)
	fullJSON, ok2 := agyMarshalArg(fullVal)
	return ok1 && ok2 && compactJSON == fullJSON
}

func agyDecodeToolArgs(raw json.RawMessage) (map[string]any, bool) {
	var args map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&args) != nil || args == nil {
		return nil, false
	}
	return args, true
}

func agyMatchingFullToolCalls(compact, full []*agyToolCall) bool {
	if len(compact) == 0 || len(compact) != len(full) {
		return false
	}
	for i := range compact {
		c, f := compact[i], full[i]
		if c == nil || f == nil {
			if c != f {
				return false
			}
			continue
		}
		if c.Name != f.Name {
			return false
		}
		cArgs, cOK := agyDecodeToolArgs(c.Args)
		fArgs, fOK := agyDecodeToolArgs(f.Args)
		if !cOK || !fOK {
			if !bytes.Equal(bytes.TrimSpace(c.Args), bytes.TrimSpace(f.Args)) {
				return false
			}
			continue
		}
		if len(cArgs) != len(fArgs) {
			return false
		}
		for k, cv := range cArgs {
			fv, ok := fArgs[k]
			if !ok || !agyMatchingFullArg(cv, fv) {
				return false
			}
		}
	}
	return true
}

// The compact export owns the sequence, identities, and branch. The full export
// can lag behind a rewind, so verify the record identity, both retained ends,
// and the omitted byte count before replacing text.
func restoreAgyFullText(steps, full []agyStep, memos []agyStepMemo) bool {
	restored := false
	for i, j := 0, 0; i < len(steps) && j < len(full); i++ {
		step := &steps[i]
		if !agyNeedsFullText(*step) {
			continue
		}
		for j < len(full) && full[j].seq < step.seq {
			j++
		}
		if j == len(full) {
			break
		}
		record := &full[j]
		if step.seq != record.seq || step.CreatedAt == "" || step.CreatedAt != record.CreatedAt ||
			step.Type != record.Type || step.Source != record.Source || step.Status != record.Status {
			continue
		}
		count := len(step.TruncatedFields)
		step.TruncatedFields = slices.DeleteFunc(step.TruncatedFields, func(field string) bool {
			if slices.Contains(record.TruncatedFields, field) {
				return false
			}
			if field == "tool_calls" {
				if !agyMatchingFullToolCalls(step.ToolCalls, record.ToolCalls) {
					return false
				}
				step.ToolCalls = slices.Clone(record.ToolCalls)
				return true
			}
			preview, text := step.truncatedText(field), record.truncatedText(field)
			if preview == nil || !(agyMatchingFullText(*preview, *text) || agyMatchingTailTruncation(*preview, *text)) {
				return false
			}
			*preview = *text
			return true
		})
		if len(step.TruncatedFields) < count {
			restored = true
			step.rendered = step.renderedHash()
			memos[i].rendered = step.rendered
		}
	}
	return restored
}
