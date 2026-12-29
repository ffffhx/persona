package inboxsend

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/cliwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// FailureData takes the wait and the source's error out of a coded failure's data, and nothing else: a wait only
// when it is a positive number, the source's error only as the allowlisted fields, never its own words.
func TestFailureData(t *testing.T) {
	const leak = "private body credential"
	coded := func(data string) error {
		return &rpc.Error{Code: assistantwire.CodeInboxSendFailed, Message: leak, Data: json.RawMessage(data)}
	}
	for name, c := range map[string]struct {
		err   error
		after int
		want  *cliwire.Diagnostic
	}{
		"no error":                 {nil, 0, nil},
		"not a coded error":        {errors.New(leak), 0, nil},
		"no data":                  {&rpc.Error{Code: assistantwire.CodeInboxSendFailed, Message: leak}, 0, nil},
		"data that is not JSON":    {coded(`not json`), 0, nil},
		"a wait alone":             {coded(`{"retry_after":30}`), 30, nil},
		"a wait of zero":           {coded(`{"retry_after":0}`), 0, nil},
		"a negative wait":          {coded(`{"retry_after":-5}`), 0, nil},
		"a wait that is no number": {coded(`{"retry_after":"soon"}`), 0, nil},
		"a wrapped coded error":    {fmt.Errorf("send: %w", coded(`{"retry_after":7}`)), 7, nil},
		"a source error with a code": {coded(`{"source_error":{"code":"230001","type":"api","message":"` + leak + `"}}`), 0,
			&cliwire.Diagnostic{Code: "230001", Type: "api"}},
		"a rejected text": {coded(`{"source_error":{"type":"validation","subtype":"invalid_argument","param":"--text","reason":"` + leak + `"}}`), 0,
			&cliwire.Diagnostic{Type: "validation", Subtype: "invalid_argument", Param: "--text"}},
		"a wait and a source error": {coded(`{"retry_after":30,"source_error":{"code":"999","type":"rate_limit","reason":"` + leak + `"}}`), 30,
			&cliwire.Diagnostic{Code: "999", Type: "rate_limit"}},
		"a source error with nothing allowlisted": {coded(`{"source_error":{"message":"` + leak + `","param":"--secret"}}`), 0, nil},
	} {
		after, got := FailureData(c.err)
		if after != c.after {
			t.Errorf("%s: retry after %d, want %d", name, after, c.after)
		}
		if (got == nil) != (c.want == nil) {
			t.Errorf("%s: diagnostic %+v, want %+v", name, got, c.want)
			continue
		}
		if got == nil {
			continue
		}
		if got.Code != c.want.Code || got.Type != c.want.Type || got.Subtype != c.want.Subtype || got.Param != c.want.Param {
			t.Errorf("%s: diagnostic %+v, want %+v", name, got, c.want)
		}
		if raw, _ := json.Marshal(got); strings.Contains(string(raw), leak) || strings.Contains(string(raw), "--secret") {
			t.Errorf("%s: the diagnostic carries the source's own words: %s", name, raw)
		}
	}
}

// RequestID takes the hub's id from the response, else the app's from the request, and only when it looks like an
// id: 4 to 64 hexadecimal characters and dashes. Anything else is "-", so no header's words reach a log line.
func TestRequestID(t *testing.T) {
	header := func(key, value string) http.Header {
		h := http.Header{}
		if value != "" {
			h.Set(key, value)
		}
		return h
	}
	for name, c := range map[string]struct{ response, request, want string }{
		"none":                         {"", "", "-"},
		"the hub's":                    {"0a1B-2c3D", "", "0a1B-2c3D"},
		"the app's":                    {"", "deadbeef-0001", "deadbeef-0001"},
		"the hub's over the app's":     {"aaaa", "bbbb", "aaaa"},
		"too short":                    {"abc", "", "-"},
		"the shortest":                 {"abcd", "", "abcd"},
		"the longest":                  {strings.Repeat("a", 64), "", strings.Repeat("a", 64)},
		"too long":                     {strings.Repeat("a", 65), "", "-"},
		"not an id's characters":       {"request 42", "", "-"},
		"a letter past f":              {"abcg", "", "-"},
		"a line break":                 {"abcd\nforged line", "", "-"},
		"a bad hub id hides the app's": {"not-an-id!", "deadbeef", "-"},
	} {
		if got := RequestID(header("X-Request-Id", c.response), header("X-Client-Request-Id", c.request)); got != c.want {
			t.Errorf("%s: RequestID = %q, want %q", name, got, c.want)
		}
	}
}
