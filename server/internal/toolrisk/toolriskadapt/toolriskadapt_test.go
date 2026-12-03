package toolriskadapt_test

import (
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"testing"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolrisk"
	"github.com/nwverse/persona/server/internal/toolrisk/toolriskadapt"
)

// every is each class with its wire name and the owner decision class it asks for: the mapping's whole table.
var every = []struct {
	class    toolrisk.Class
	wire     string
	decision proto.DecisionClass
}{
	{toolrisk.ClassReadOnly(), "read_only", ""},
	{toolrisk.ClassLocalWrite(), "local_write", ""},
	{toolrisk.ClassUnknown(), "unknown", ""},
	{toolrisk.ClassOutward(), "outward", proto.DecisionOutward},
	{toolrisk.ClassMoney(), "money", proto.DecisionMoney},
	{toolrisk.ClassIrreversible(), "irreversible", proto.DecisionIrreversible},
	{toolrisk.ClassIdentityOnly(), "identity_only", proto.DecisionInPerson},
}

// The table holds every class once (the visitor is exhaustive, so a new class fails to compile in Log until it has a
// name), and each maps to its decision class and back from its wire name.
func TestDecisionClassTableIsExhaustive(t *testing.T) {
	seen := map[string]bool{}
	for _, e := range every {
		if got := toolriskadapt.Log(e.class); got != e.wire {
			t.Errorf("Log = %q, want %q", got, e.wire)
		}
		if seen[e.wire] {
			t.Errorf("%s twice", e.wire)
		}
		seen[e.wire] = true
		if got := toolriskadapt.DecisionClass(e.class); got != e.decision {
			t.Errorf("DecisionClass(%s) = %q, want %q", e.wire, got, e.decision)
		}
		if got := toolriskadapt.FromWire(e.wire); got != e.class {
			t.Errorf("FromWire(%q) = %s", e.wire, toolriskadapt.Log(got))
		}
		if d := toolriskadapt.DecisionClass(e.class); d != "" && !d.Valid() {
			t.Errorf("%s maps to %q, no decision class", e.wire, d)
		}
	}
	if len(seen) != 7 {
		t.Errorf("%d classes, want 7", len(seen))
	}
}

// Unknown and invalid wire names decode to unknown, never to a safer class.
func TestUnknownOrInvalidDecodesToUnknown(t *testing.T) {
	for _, raw := range []string{"", "unknown", "READ_ONLY", "read-only", " read_only", "safe", "in_person", "none"} {
		if got := toolriskadapt.FromWire(raw); got != toolrisk.ClassUnknown() {
			t.Errorf("FromWire(%q) = %s, want unknown", raw, toolriskadapt.Log(got))
		}
	}
}

// A declared class is honored only when it is as risky as the derived one or riskier; an empty declaration is none.
func TestADeclarationCannotLowerTheDerivedClass(t *testing.T) {
	for _, derived := range every {
		if got := toolriskadapt.Declared(derived.class, ""); got != derived.class {
			t.Errorf("Declared(%s, \"\") = %s", derived.wire, toolriskadapt.Log(got))
		}
		for _, declared := range every {
			want := derived.class.Riskier(declared.class)
			if got := toolriskadapt.Declared(derived.class, declared.wire); got != want {
				t.Errorf("Declared(%s, %s) = %s, want %s", derived.wire, declared.wire, toolriskadapt.Log(got), toolriskadapt.Log(want))
			}
		}
	}
	if got := toolriskadapt.Declared(toolrisk.ClassOutward(), "read_only"); got != toolrisk.ClassOutward() {
		t.Errorf("a read_only declaration lowered outward to %s", toolriskadapt.Log(got))
	}
	if got := toolriskadapt.Declared(toolrisk.ClassReadOnly(), "bogus"); got != toolrisk.ClassUnknown() {
		t.Errorf("an invalid declaration over read_only = %s, want unknown", toolriskadapt.Log(got))
	}
	if got := toolriskadapt.Declared(toolrisk.ClassMoney(), "bogus"); got != toolrisk.ClassMoney() {
		t.Errorf("an invalid declaration lowered money to %s", toolriskadapt.Log(got))
	}
}

// A sample of the built-in table, pinned: the tools whose class decides an owner's card or that the issue names.
func TestBuiltinToolClasses(t *testing.T) {
	for name, want := range map[string]string{
		"mail_send": "outward", "message_send": "outward", "github_comment": "outward", "github_review": "outward",
		"bot_group_reply": "outward", "mail_move": "irreversible", "todo_delete": "irreversible",
		"model_profile_clear": "irreversible", "model_profile_switch": "money", "model_profile_rollback": "money",
		"model_profile_deactivate": "money", "persona_settings": "identity_only", "secret_run": "identity_only",
		"owner_action_prepare": "identity_only", "agent_send": "local_write", "kb_update": "local_write",
		"schedule_followup": "local_write", "schedule_routine": "local_write", "kb_search": "read_only",
		"agents_list": "read_only", "task_list": "read_only", "browser_run": "unknown", "no_such_tool": "unknown", "": "unknown",
		"agent_start": "identity_only", "computer_run": "identity_only", "agent_archive": "irreversible",
		"subscription_save": "irreversible", "delete_routine": "irreversible", "cancel_followup": "irreversible",
		"health_intake": "irreversible", "file_transfer": "local_write",
	} {
		if got := toolriskadapt.Log(toolriskadapt.BuiltinTool(name)); got != want {
			t.Errorf("BuiltinTool(%q) = %s, want %s", name, got, want)
		}
	}
}

// The built-in connectors' writes (mail and GitHub's Actions) ask for the decision their write gate's card asks for
// today: the class of the verb in the tool's name, outward when it names none (extmgr connectorApprovalDecisionClass).
func TestBuiltinConnectorWritesAgreeWithTheWriteGate(t *testing.T) {
	for _, name := range []string{"mail_send", "mail_move", "github_comment", "github_review"} {
		gate := proto.ConnectorVerbDecisionClass(connector.WriteVerb(name))
		if !gate.Valid() {
			gate = proto.DecisionOutward
		}
		if got := toolriskadapt.DecisionClass(toolriskadapt.BuiltinTool(name)); got != gate {
			t.Errorf("%s asks for %q, its write gate's card for %q", name, got, gate)
		}
		if got := toolriskadapt.ConnectorTool(true, connector.WriteVerb(name), false); got != toolriskadapt.BuiltinTool(name) {
			t.Errorf("%s: derived as a connector write %s, built-in %s", name, toolriskadapt.Log(got), toolriskadapt.Log(toolriskadapt.BuiltinTool(name)))
		}
	}
}

func TestPhoneToolClasses(t *testing.T) {
	for name, want := range map[string]string{
		"phone_call_start": "outward", "phone_messages_compose": "outward",
		"phone_reminders_delete": "irreversible", "phone_calendar_delete_event": "irreversible",
		"phone_reminders_create": "local_write", "phone_calendar_events": "read_only",
		"phone_shortcuts_register": "identity_only", "phone_teleport": "unknown", "": "unknown",
	} {
		if got := toolriskadapt.Log(toolriskadapt.PhoneTool(name)); got != want {
			t.Errorf("PhoneTool(%q) = %s, want %s", name, got, want)
		}
	}
}

// A connector's tool is derived from what the connector declares; each write asks for the same decision the write
// gate's card does today (a verb's class, else outward).
func TestConnectorToolDerivation(t *testing.T) {
	for _, c := range []struct {
		write       bool
		name        string
		sendsAsUser bool
		want        string
	}{
		{false, "acme_list_threads", false, "read_only"},
		{false, "acme_search", true, "outward"},
		{false, "acme_update_status", false, "unknown"},
		{false, "acme_delete_thing", false, "irreversible"},
		{true, "acme_send_message", false, "outward"},
		{true, "acme_update_status", false, "outward"},
		{true, "acme_review", false, "outward"},
		{true, "acme_pay_invoice", false, "money"},
		{true, "acme_delete_thing", false, "irreversible"},
		{true, "acme_delete_thing", true, "irreversible"},
	} {
		got := toolriskadapt.ConnectorTool(c.write, connector.WriteVerb(c.name), c.sendsAsUser)
		if toolriskadapt.Log(got) != c.want {
			t.Errorf("ConnectorTool(write %v, %s, sends as user %v) = %s, want %s", c.write, c.name, c.sendsAsUser, toolriskadapt.Log(got), c.want)
		}
		if !c.write || c.sendsAsUser {
			continue
		}
		gate := proto.ConnectorVerbDecisionClass(connector.WriteVerb(c.name))
		if !gate.Valid() {
			gate = proto.DecisionOutward
		}
		if d := toolriskadapt.DecisionClass(got); d != gate {
			t.Errorf("%s asks for %q, the write gate's card for %q", c.name, d, gate)
		}
	}
}

// A tool Persona knows only by name is unknown unless its verb names a riskier decision.
func TestExtensionToolDerivation(t *testing.T) {
	for name, want := range map[string]string{
		"list_rows": "unknown", "update_row": "unknown", "send_mail": "outward", "buy_ticket": "money",
		"delete_row": "irreversible",
	} {
		if got := toolriskadapt.Log(toolriskadapt.ExtensionTool(connector.WriteVerb(name))); got != want {
			t.Errorf("ExtensionTool(%s) = %s, want %s", name, got, want)
		}
	}
}

// TestDeclaredRaisesTheZeroClass: the zero Class is a defect whether or not a tool declares one (#20631 review).
func TestDeclaredRaisesTheZeroClass(t *testing.T) {
	var zero toolrisk.Class
	for _, declared := range []string{"", "outward"} {
		func() {
			defer func() {
				r := recover()
				if d, ok := r.(defect.Defect); !ok || d.Error() != "toolrisk.Class.Riskier: the zero Class" {
					t.Errorf("Declared(zero, %q) raised %v, want the zero Class defect", declared, r)
				}
			}()
			toolriskadapt.Declared(zero, declared)
		}()
	}
}
