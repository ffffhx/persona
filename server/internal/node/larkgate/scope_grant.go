package larkgate

import (
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"github.com/nwverse/persona/server/internal/proto"
)

// `lark-cli auth login --scope "<scopes>"` in an assistant conversation asks to add scopes to the account already
// signed in. The command itself never runs: the gate reads the scopes off it and the manager asks the user on the
// phone (proto.MethodLarkScopeGrant). Every other form of auth stays refused (ParseLarkCLIArgsWithOpts).

// LarkLoginRefusal is what the model is told for every other `lark-cli auth login`.
const LarkLoginRefusal = "Only the user signs in to lark-cli, signs out or switches accounts, on the computer running the Persona server. Do not run it for them. " +
	"To add permission scopes to the account already signed in, run this alone, with every scope written out and no --domain, --recommend, --exclude or --device-code: " +
	"`lark-cli auth login --scope \"<scope> <scope>\"`. Persona asks the user on their phone and sends them the authorization link."

// ScopeGrantCommand reads a whole Bash command that is one plain scope request and nothing else. profile is the
// lark-cli profile Persona is configured with: naming another one is another account.
func ScopeGrantCommand(command, profile string) ([]string, bool) {
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
	if err != nil || len(file.Stmts) != 1 {
		return nil, false
	}
	stmt := file.Stmts[0]
	call, ok := stmt.Cmd.(*syntax.CallExpr)
	if !ok || stmt.Background || stmt.Negated || stmt.Coprocess || len(call.Assigns) > 0 || len(call.Args) == 0 {
		return nil, false
	}
	for _, r := range stmt.Redirs {
		if r.Op != syntax.DplOut || r.N == nil || r.N.Value != "2" || r.Word.Lit() != "1" {
			return nil, false
		}
	}
	args := make([]string, 0, len(call.Args))
	for _, w := range call.Args {
		s, ok := plainWord(w)
		if !ok {
			return nil, false
		}
		args = append(args, s)
	}
	if args[0] != "lark-cli" {
		return nil, false
	}
	return ScopeGrantArgs(args[1:], profile)
}

// plainWord is a word with nothing for the shell to expand.
func plainWord(w *syntax.Word) (string, bool) {
	var b strings.Builder
	for _, part := range w.Parts {
		parts := []syntax.WordPart{part}
		switch q := part.(type) {
		case *syntax.SglQuoted:
			if q.Dollar {
				return "", false
			}
			b.WriteString(q.Value)
			continue
		case *syntax.DblQuoted:
			if q.Dollar {
				return "", false
			}
			parts = q.Parts
		}
		for _, p := range parts {
			lit, ok := p.(*syntax.Lit)
			if !ok || strings.ContainsAny(lit.Value, "\\*?[]{}~") {
				return "", false
			}
			b.WriteString(lit.Value)
		}
	}
	return b.String(), true
}

// ScopeGrantArgs is ScopeGrantCommand for lark-cli's own arguments: `[--profile <the configured one>] auth login
// --scope <scopes> [--no-wait] [--json]`. Whatever else is there makes it another kind of login.
func ScopeGrantArgs(args []string, profile string) ([]string, bool) {
	if len(args) > 0 {
		if v, inline := strings.CutPrefix(args[0], "--profile="); inline {
			if v == "" || v != profile {
				return nil, false
			}
			args = args[1:]
		} else if args[0] == "--profile" {
			if len(args) < 2 || args[1] == "" || args[1] != profile {
				return nil, false
			}
			args = args[2:]
		}
	}
	if len(args) < 3 || args[0] != "auth" || args[1] != "login" {
		return nil, false
	}
	value, seen := "", false
	for i := 2; i < len(args); i++ {
		v, inline := strings.CutPrefix(args[i], "--scope=")
		switch {
		case args[i] == "--no-wait" || args[i] == "--json":
			continue
		case inline:
		case args[i] == "--scope" && i+1 < len(args):
			i++
			v = args[i]
		default:
			return nil, false
		}
		if seen { // lark-cli takes only the last one: the card must not differ from it
			return nil, false
		}
		value, seen = v, true
	}
	if !seen {
		return nil, false
	}
	return proto.SplitLarkScopes(value)
}

// ScopeGrantResult is what the model is told of how its request ended.
func ScopeGrantResult(r proto.LarkScopeGrantReply) string {
	scopes := strings.Join(r.Scopes, " ")
	switch r.Outcome {
	case proto.LarkScopeGranted:
		return "Done: the user approved on their phone and finished the authorization. Persona ran it, so this command was not run and must not be repeated. Scopes added: " + scopes + ". Go on with what needed them."
	case proto.LarkScopeAlready:
		return "Nothing to do: the signed-in Lark account already has these scopes: " + scopes + ". If a call still fails, the cause is something else."
	case proto.LarkScopeDeclined:
		msg := "The user declined adding these scopes on their phone. Nothing was run. Do not ask again unless they tell you to."
		if note := strings.TrimSpace(r.Note); note != "" {
			msg += " They wrote: " + note
		}
		return msg
	case proto.LarkScopeUnanswered:
		return "The user did not answer the confirmation card in time, so nothing was run. They did not decline it. Tell them what is waiting and do not retry on your own."
	case proto.LarkScopeNotSignedIn:
		return "No Lark account is signed in to lark-cli, so there is nothing to add scopes to. Signing in is the user's: they do it in Persona's Lark connector settings or on the computer running the Persona server."
	case proto.LarkScopeBusy:
		return "Another Lark authorization is already under way. Nothing was run. Wait for it to end before asking again."
	case proto.LarkScopeCancelled:
		return "The user cancelled the authorization after approving it. No scope was added. Do not ask again unless they tell you to."
	case proto.LarkScopeTimedOut:
		return "The user approved, but the authorization link was not finished in time. No scope was added. Tell them, and ask again only when they are ready."
	case proto.LarkScopePartial:
		return "The user finished the authorization, but these scopes are still missing: " + scopes + ". The Lark app probably does not have them enabled in the developer console. Do not retry; tell the user."
	case proto.LarkScopeAccountChanged:
		return "The link was finished with a different Lark account. Switching accounts this way is not allowed, so Persona signed that account out of lark-cli. The user has to sign in again themselves. Do not retry."
	}
	return "The authorization could not be started or finished. No scope is confirmed as added. Tell the user, and do not retry on your own."
}
