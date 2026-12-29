package assistant

import (
	"net/http"
	"strconv"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxsend"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// inboxSendFailure is the root rendering view of one coded send failure. The table
// and classification live in inboxsend; this type keeps the HTTP layer's field names.
type inboxSendFailure = inboxsend.Failure

// inboxSendFailures is the shared typed table (see inboxsend.Failures).
var inboxSendFailures = inboxsend.Failures

// inboxSendSentinels maps the root refusal errors to the shared classifier.
var inboxSendSentinels = inboxsend.NewSentinels(errCannotReply, errReplyTargetChanged, outboundvoice.ErrApprovedTextMismatch)

// writeInboxSendError writes err, the failure of a reply's send for item id (what: "reply", "suggestion"), when it
// is one this code words: in doubt (delivered unknown, never retryable), or a coded reason nothing went out. The
// log gets the item, the code and the request's id, never the error's words. False: err is none of them.
func (s *Service) writeInboxSendError(w http.ResponseWriter, r *http.Request, what, id string, err error, items ...InboxItem) bool {
	l := i18n.OfWriter(w)
	withItem := func(body map[string]any) map[string]any {
		if len(items) > 0 && items[0].ID != "" {
			body["item"] = items[0]
		}
		return body
	}
	if inboxsend.Doubt(err) {
		// It may have gone out: the apps say so (delivered unknown); the same reply again is not sent twice. The
		// sentence is ours: an older manager's in-doubt message carried the source's own error.
		s.logf("inbox: %s of %s may have gone out: %s (request %s)", what, id, assistantwire.CodeAssistantInDoubt, inboxsend.RequestID(w.Header(), r.Header))
		apierr.WriteBody(w, http.StatusBadGateway, withItem(map[string]any{"code": assistantwire.CodeAssistantInDoubt,
			"error": i18n.T(l, "rpc-errors.in_doubt"), "delivered": "unknown", "retryable": false}))
		return true
	}
	code := inboxsend.CodeOf(err, inboxSendSentinels)
	f, ok := inboxSendFailures[code]
	if !ok {
		if err != nil {
			s.logf("inbox: %s of %s failed: %T (request %s)", what, id, err, inboxsend.RequestID(w.Header(), r.Header))
		}
		return false
	}
	s.logf("inbox: %s of %s not sent: %s (request %s)", what, id, code, inboxsend.RequestID(w.Header(), r.Header))
	body := map[string]any{"code": code, "error": i18n.T(l, f.Key()), "retryable": f.Retryable(), "delivered": "none"}
	retryAfter, diagnostic := inboxsend.FailureData(err) // what the source's error carries, with none of its own words
	if retryAfter > 0 {
		body["retry_after"] = retryAfter
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
	}
	if diagnostic != nil {
		reason := i18n.T(l, f.Key())
		if code == assistantwire.CodeInboxSendFailed {
			reason = i18n.T(l, diagnostic.ReasonKey())
		}
		diagnostic.Reason = reason
		body["source_error"] = diagnostic
		body["error"] = reason
		if diagnostic.Code != "" {
			body["error"] = i18n.T(l, "inbox-errors.source_error_code", i18n.Args{"reason": reason, "code": diagnostic.Code})
		}
	}
	if code == inboxsend.CodeReplyTargetChanged && len(items) > 0 {
		if g := currentSuggestion(&items[0]); g != nil { // which message it was, where the item's chain can tell
			inboxcontext.NameNewerMessages(l, body, items[0].Chain, g.At, inboxChainStep, ChainReceived, ChainHandling)
		}
	}
	apierr.WriteBody(w, f.Status(), withItem(body))
	return true
}

// inboxChainStep is what the chain rules of inboxcontext read of an entry.
func inboxChainStep(e InboxChainEntry) inboxcontext.ChainStep {
	return inboxcontext.ChainStep{Kind: e.Kind, At: e.At, Sender: e.Sender, Count: e.Count, Messages: e.Messages}
}
