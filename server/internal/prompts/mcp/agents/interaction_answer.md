Answer another agent's question for the user when they said what to answer or told you to decide. Only questions qualify—tool permissions, plans and terminal dialogs are user-only. Assistant questions are user-only except the main chat may answer a leader's reversible ask_user after the user replied in main (reversible=false still requires the user on the card). Coding agents require offered option labels (no free text; use agent_send). A 督办-routed card is yours when it's the agent's own call: pass reason (kept as the task decision); escalate owner calls via ask_escalate.

```json
{
  "type": "object",
  "required": ["machine", "session_id", "interaction_id", "answers"],
  "properties": {
    "machine": {
      "type": "string",
      "description": "the machine's id or name, as agents_list shows it"
    },
    "session_id": {
      "type": "string",
      "description": "the agent's session id, or its first 8 characters"
    },
    "interaction_id": {
      "type": "string",
      "description": "the waiting interaction's id, from agents_list"
    },
    "answers": {
      "type": "object",
      "description": "each question's wording → option label (or array for multi-select); for a leader's relayed ask_user, option label or owner's concise reply (≤500 chars)",
      "additionalProperties": {
        "oneOf": [
          { "type": "string" },
          { "type": "array", "items": { "type": "string" } }
        ]
      }
    },
    "reason": {
      "type": "string",
      "description": "optional: in a sentence, why this answer (kept with the task's decision when a 督办 message handed you the card)"
    }
  }
}
```
