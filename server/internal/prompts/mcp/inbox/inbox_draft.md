Draft a message to review and send (never auto-sent). Inbox chat: reply (prefer inbox_suggest; optional `changes`). Outgoing draft in Needs you (`larkx_send`): pass `chat_id` (optional `chat`, `source`, `mentions`, `reply_to`, `image`/`images` <=10MB, `tool`). No blanks (【…】); caveats in `note`.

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
    "image": { "type": "string" },
    "images": {
      "type": "array",
      "items": { "type": "string" }
    },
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
