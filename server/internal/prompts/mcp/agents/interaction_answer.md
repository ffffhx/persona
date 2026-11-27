Answer another agent's question for the user, in their place, when they said what to answer or told you to decide. Only a question can be answered this way: a tool permission, a plan and a terminal dialog are theirs to decide in the app, and an assistant conversation's question is normally answered only by the user—except that the main conversation may answer a leader conversation's reversible ask_user question after the user explicitly replied in the main conversation (irreversible reversible=false confirmations still require the user on the card). For coding agents, every question must be answered by its own wording with the option labels it offers (free text is not accepted; use agent_send instead); for a leader's ask_user relayed to the main conversation, option labels or the user's concise reply (at most 500 characters) are accepted. A multi-select takes an array of labels. A card a 督办 message handed you before the user (a task you supervise) is yours to answer when it is the agent's own call: give reason, and the answer is kept as the task's decision; what the user must decide goes to them with ask_escalate.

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
      "description": "each question's own wording → the option label to pick; a multi-select gives an array of labels",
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
