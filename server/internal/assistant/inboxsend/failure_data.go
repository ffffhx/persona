package inboxsend

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/cliwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// FailureData reads what a coded send failure's *rpc.Error carries beside its code: after how many seconds the
// source takes a send again (0 when it does not say), and the source's own error. Never trust a connector's reason
// or free-form message, even inside Data: only what cliwire.ParseDiagnostic keeps of it is returned, nil when
// there is none. An error that is no *rpc.Error, or whose data does not parse, carries neither.
func FailureData(err error) (retryAfter int, diagnostic *cliwire.Diagnostic) {
	var re *rpc.Error
	if !errors.As(err, &re) || len(re.Data) == 0 {
		return 0, nil
	}
	var data struct {
		RetryAfter  int             `json:"retry_after"`
		SourceError json.RawMessage `json:"source_error"`
	}
	if json.Unmarshal(re.Data, &data) != nil {
		return 0, nil
	}
	envelope, _ := json.Marshal(map[string]json.RawMessage{"error": data.SourceError})
	return max(data.RetryAfter, 0), cliwire.ParseDiagnostic(envelope) // a wait is a positive number of seconds or none
}

// RequestID is the request's id as the hub logs it (the response's X-Request-Id, from the app's
// X-Client-Request-Id on the request), for the log line that says why a send failed; "-" when there is none. Only
// an id's characters are taken.
func RequestID(response, request http.Header) string {
	id := response.Get("X-Request-Id")
	if id == "" {
		id = request.Get("X-Client-Request-Id")
	}
	if n := len(id); n < 4 || n > 64 || strings.Trim(id, "0123456789abcdefABCDEF-") != "" {
		return "-"
	}
	return id
}
