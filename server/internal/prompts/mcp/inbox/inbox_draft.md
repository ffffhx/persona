Draft a message for the user to review and send (never auto-sent). In an inbox item's conversation, drafts its reply (prefer inbox_suggest; optional `changes` for sheet/Base rows). For a standalone outgoing draft in Needs you (e.g. Feishu via `larkx_send`), pass `chat_id` (plus optional `chat`, `source`, `mentions`, `reply_to`, `tool`). No blanks (【…】); put caveats in `note`.

```json
{
  "type": "object",
  "required": ["text"],
  "properties": {
    "processing_turn": { "type": "string" },
    "text": { "type": "string" },
    "note": { "type": "string" },
    "chat_id": { "type": "string" },
    "chat": { "type": "string" },
    "source": { "type": "string" },
    "reply_to": { "type": "string" },
    "tool": { "type": "string" },
    "mentions": {
      "type": "array",
      "items": {
        "type": "object",
        "properties": {
          "id": { "type": "string" },
          "name": { "type": "string" }
        }
      }
    },
    "changes": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["ref", "field", "value"],
        "properties": {
          "ref": { "type": "string" },
          "field": { "type": "string" },
          "value": { "type": "string" }
        }
      }
    }
  }
}
```
