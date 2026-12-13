package assistant

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestUpstreamInvalidArgumentClassificationTriageAndReadiness(t *testing.T) {
	const bare = "INVALID_ARGUMENT (code 400): Request contains an invalid argument. (not run: run_command)"
	vouched := proto.Session{
		SessionID:     "m1",
		State:         proto.StateIdle,
		TurnError:     bare,
		TurnErrorKind: proto.TurnErrorTransient,
		TurnErrorCode: proto.TurnErrorUpstreamInvalidArgument,
		UpdatedAt:     time.Now(),
	}

	if got := sessionTurnErrorCode(vouched); got != proto.TurnErrorUpstreamInvalidArgument {
		t.Fatalf("sessionTurnErrorCode(vouched) = %q, want %q", got, proto.TurnErrorUpstreamInvalidArgument)
	}
	if turnErrorTransient(vouched) {
		t.Fatalf("turnErrorTransient(vouched) = true, want false so no tier auto-continues it")
	}

	// Same words without structured code/kind must NOT be treated as upstream_invalid_argument.
	unvouched := proto.Session{
		SessionID: "m1",
		State:     proto.StateIdle,
		TurnError: bare,
	}
	if got := sessionTurnErrorCode(unvouched); got == proto.TurnErrorUpstreamInvalidArgument {
		t.Fatalf("sessionTurnErrorCode(unvouched) = %q, must require structured code+kind", got)
	}

	// Triage stops on WaitUser with upstream_invalid_argument wording instead of auto-retrying.
	w, by, skip := triageRules(vouched, time.UTC, i18n.ZhHans)
	if skip || by != "rule" || w == nil || w.Phase != proto.WorkBlocked || w.On != proto.WaitUser {
		t.Fatalf("triageRules(vouched) = (%+v, %q, %v), want blocked/user", w, by, skip)
	}
	if !strings.Contains(w.Line, "模型服务拒绝了这次请求") {
		t.Fatalf("triage line = %q, want upstream_invalid_argument_stopped wording", w.Line)
	}
	if len(w.Questions) != 1 || !strings.Contains(w.Questions[0].Question, "换个模型或重试") {
		t.Fatalf("triage questions = %+v, want upstream_invalid_argument_ask wording", w.Questions)
	}

	// Readiness ignores the bare 400 and does not blame model setup.
	_, s, _ := readyMachine(t, vouched)
	if m := readinessStep(t, getReadiness(t, s, "", "en"), StepModel); m.State == StepProblem || m.Code != codeModelUnverified {
		t.Fatalf("readiness model step = %+v, want %q (not problem)", m, codeModelUnverified)
	}
}
