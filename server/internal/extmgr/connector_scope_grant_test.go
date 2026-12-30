package extmgr

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/cliport"
	"github.com/nwverse/persona/server/internal/cliwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// scopeGrantRig is a manager with the real lark-cli connector on a fake lark-cli. The fake keeps its account in files,
// logs every login and logout, and finishes a login once the release file is there.
type scopeGrantRig struct {
	h     *Manager
	dir   string
	mu    sync.Mutex
	cards []proto.Interaction
}

func scopeAuth(openID, scopes string) string {
	return `{"appId":"app_example","brand":"feishu","identities":{"user":{"status":"ready","openId":"` + openID +
		`","userName":"Example User","tokenStatus":"valid","scope":"` + scopes + `"}}}`
}

func (r *scopeGrantRig) write(t *testing.T, name, text string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(r.dir, name), []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}

func (r *scopeGrantRig) log() string {
	b, _ := os.ReadFile(filepath.Join(r.dir, "log"))
	return string(b)
}

func newScopeGrantRig(t *testing.T, after string, answer func(context.Context, *scopeGrantRig, proto.Interaction) (proto.Resolution, error)) *scopeGrantRig {
	t.Helper()
	needsLarkCLI(t)
	r := &scopeGrantRig{h: newTestManager(t), dir: t.TempDir()}
	r.write(t, "auth.json", scopeAuth("ou_owner", "im:chat:read"), 0o600)
	r.write(t, "after.json", after, 0o600)
	r.write(t, "lark-cli", `#!/bin/sh
cd "`+r.dir+`"
case "$1 $2" in
"auth status") cat auth.json ;;
"auth login") echo "$*" >> log
  echo "Open https://accounts.feishu.cn/oauth/v1/device/verify?user_code=ABCD-1234"
  while [ ! -e release ]; do sleep 0.02; done
  cp after.json auth.json ;;
"auth logout") echo "$*" >> log ;;
esac
`, 0o700)
	box := newMachine(r.h, MachineConfig{ID: "box", Name: "box"})
	r.h.machines, r.h.byID["box"] = append(r.h.machines, box), box
	r.h.connectors = r.h.newConnectors(nil)
	if err := r.h.connectors.Add(cliport.NewConnector(cliwire.Config{Bin: filepath.Join(r.dir, "lark-cli")})); err != nil {
		t.Fatal(err)
	}
	r.h.opts.Ask = func(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
		r.mu.Lock()
		r.cards = append(r.cards, ix)
		r.mu.Unlock()
		return answer(ctx, r, ix)
	}
	return r
}

func (r *scopeGrantRig) grant(t *testing.T, scopes ...string) proto.LarkScopeGrantReply {
	t.Helper()
	raw, _ := json.Marshal(proto.LarkScopeGrantRequest{SessionID: "conversation", Scopes: scopes})
	out, err := r.h.GrantConnectorScopes(t.Context(), "box", raw)
	if err != nil {
		t.Fatal(err)
	}
	return out.(proto.LarkScopeGrantReply)
}

func scopeAllow(yes bool) proto.Resolution { return proto.Resolution{Allow: &yes} }

func setScopeWaits(t *testing.T, confirm, link time.Duration) {
	c, l := scopeConfirmWait, scopeLinkWait
	scopeConfirmWait, scopeLinkWait = confirm, link
	t.Cleanup(func() { scopeConfirmWait, scopeLinkWait = c, l })
}

func TestLarkScopeGrantAllowedSendsTheLink(t *testing.T) {
	withdrawn := make(chan struct{})
	r := newScopeGrantRig(t, scopeAuth("ou_owner", "im:chat:read drive:drive"), func(ctx context.Context, r *scopeGrantRig, ix proto.Interaction) (proto.Resolution, error) {
		if ix.Kind == proto.IxPermission {
			if log := r.log(); log != "" {
				t.Errorf("lark-cli ran before the answer: %s", log)
			}
			return scopeAllow(true), nil
		}
		r.write(t, "release", "", 0o600) // the user opens the link and confirms there
		<-ctx.Done()
		close(withdrawn)
		return proto.Resolution{}, ctx.Err()
	})
	got := r.grant(t, "im:chat:read", "drive:drive")
	if got.Outcome != proto.LarkScopeGranted || strings.Join(got.Scopes, " ") != "drive:drive" {
		t.Fatalf("reply %+v", got)
	}
	select {
	case <-withdrawn:
	case <-time.After(5 * time.Second):
		t.Fatal("the link card stayed after the authorization ended")
	}
	if r.log() != "auth login --scope drive:drive\n" {
		t.Fatalf("ran %q", r.log())
	}
	if len(r.cards) != 2 {
		t.Fatalf("%d cards", len(r.cards))
	}
	confirm, link := r.cards[0], r.cards[1]
	if confirm.SessionID != "conversation" || confirm.DecisionClass != proto.DecisionInPerson || len(confirm.AlwaysKeys) != 0 || confirm.AlwaysLabel != "" ||
		!strings.Contains(confirm.Summary, "drive:drive") || strings.Contains(confirm.Summary, "im:chat:read") || !strings.Contains(confirm.Summary, "Example User") || !strings.Contains(confirm.Summary, "Persona") {
		t.Fatalf("confirmation card %+v", confirm)
	}
	if link.Kind != proto.IxQuestion || link.Questions[0].BodyFormat != "markdown" ||
		!strings.Contains(link.Questions[0].Body, "(https://accounts.feishu.cn/oauth/v1/device/verify?user_code=ABCD-1234)") {
		t.Fatalf("link card %+v", link)
	}
}

func TestLarkScopeGrantNotAllowedRunsNothing(t *testing.T) {
	always := scopeAllow(true)
	always.Remembered = true
	assistant := scopeAllow(true)
	assistant.AnsweredBy, assistant.Reason = proto.AnsweredByAssistant, "autonomous"
	denied := scopeAllow(false)
	denied.Message = "not today"
	for name, tc := range map[string]struct {
		res     proto.Resolution
		wait    bool
		outcome string
	}{
		"declined":                {res: denied, outcome: proto.LarkScopeDeclined},
		"timed out":               {wait: true, outcome: proto.LarkScopeUnanswered},
		"dismissed":               {res: proto.Resolution{Dismiss: true}, outcome: proto.LarkScopeUnanswered},
		"remembered":              {res: always, outcome: proto.LarkScopeUnanswered},
		"allowed by an assistant": {res: assistant, outcome: proto.LarkScopeUnanswered},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.wait {
				setScopeWaits(t, 50*time.Millisecond, time.Minute)
			}
			r := newScopeGrantRig(t, "", func(ctx context.Context, _ *scopeGrantRig, _ proto.Interaction) (proto.Resolution, error) {
				if tc.wait {
					<-ctx.Done()
					return proto.Resolution{}, ctx.Err()
				}
				return tc.res, nil
			})
			got := r.grant(t, "drive:drive")
			if got.Outcome != tc.outcome || got.Note != tc.res.Message || r.log() != "" || len(r.cards) != 1 {
				t.Fatalf("reply %+v, ran %q, cards %d", got, r.log(), len(r.cards))
			}
		})
	}
}

func TestLarkScopeGrantLinkNotFinished(t *testing.T) {
	for name, outcome := range map[string]string{"cancelled": proto.LarkScopeCancelled, "timed out": proto.LarkScopeTimedOut} {
		t.Run(name, func(t *testing.T) {
			if outcome == proto.LarkScopeTimedOut {
				setScopeWaits(t, time.Minute, 300*time.Millisecond)
			}
			r := newScopeGrantRig(t, "", func(ctx context.Context, _ *scopeGrantRig, ix proto.Interaction) (proto.Resolution, error) {
				if ix.Kind == proto.IxPermission {
					return scopeAllow(true), nil
				}
				if outcome == proto.LarkScopeCancelled {
					return proto.Resolution{Answers: map[string]string{ix.Questions[0].Question: ix.Questions[0].Options[0].Label}}, nil
				}
				return proto.Resolution{Dismiss: true}, nil // putting the card away does not stop the link
			})
			if got := r.grant(t, "drive:drive"); got.Outcome != outcome {
				t.Fatalf("reply %+v", got)
			}
			b, _ := os.ReadFile(filepath.Join(r.dir, "auth.json"))
			if string(b) != scopeAuth("ou_owner", "im:chat:read") {
				t.Fatalf("the account changed: %s", b)
			}
		})
	}
}

// The account stays the one the card named: no first sign-in, and another account that finishes the link is signed out.
func TestLarkScopeGrantIsNoSignInOrAccountSwitch(t *testing.T) {
	allow := func(ctx context.Context, r *scopeGrantRig, ix proto.Interaction) (proto.Resolution, error) {
		if ix.Kind == proto.IxPermission {
			return scopeAllow(true), nil
		}
		r.write(t, "release", "", 0o600)
		<-ctx.Done()
		return proto.Resolution{}, ctx.Err()
	}
	t.Run("nobody signed in", func(t *testing.T) {
		r := newScopeGrantRig(t, "", allow)
		r.write(t, "auth.json", `{"appId":"app_example","brand":"feishu","identities":{"user":{"status":"missing"}}}`, 0o600)
		if got := r.grant(t, "drive:drive"); got.Outcome != proto.LarkScopeNotSignedIn || len(r.cards) != 0 || r.log() != "" {
			t.Fatalf("reply %+v, cards %d, ran %q", got, len(r.cards), r.log())
		}
	})
	t.Run("another account", func(t *testing.T) {
		r := newScopeGrantRig(t, scopeAuth("ou_other", "drive:drive"), allow)
		if got := r.grant(t, "drive:drive"); got.Outcome != proto.LarkScopeAccountChanged || !strings.HasSuffix(r.log(), "auth logout\n") {
			t.Fatalf("reply %+v, ran %q", got, r.log())
		}
	})
	t.Run("scope the app does not have", func(t *testing.T) {
		r := newScopeGrantRig(t, scopeAuth("ou_owner", "im:chat:read"), allow)
		if got := r.grant(t, "drive:drive"); got.Outcome != proto.LarkScopePartial || strings.Join(got.Scopes, "") != "drive:drive" {
			t.Fatalf("reply %+v", got)
		}
	})
	t.Run("nothing to add", func(t *testing.T) {
		r := newScopeGrantRig(t, "", allow)
		if got := r.grant(t, "im:chat:read"); got.Outcome != proto.LarkScopeAlready || len(r.cards) != 0 || r.log() != "" {
			t.Fatalf("reply %+v, cards %d", got, len(r.cards))
		}
	})
	t.Run("another computer or a bad scope", func(t *testing.T) {
		r := newScopeGrantRig(t, "", allow)
		for machine, params := range map[string]string{
			"elsewhere": `{"session_id":"s","scopes":["drive:drive"]}`,
			"box":       `{"session_id":"s","scopes":["--domain"]}`,
		} {
			if _, err := r.h.GrantConnectorScopes(t.Context(), machine, json.RawMessage(params)); err == nil {
				t.Errorf("%s %s was accepted", machine, params)
			}
		}
	})
}
