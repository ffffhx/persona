Draft a message to review and send (never auto-sent). Inbox chat: reply (prefer inbox_suggest; optional `changes`). Standalone outgoing draft in Needs you (`larkx_send`/`lark_send`): pass `chat_id` (optional `chat`/`chat_name`, `source`, `mentions`, `reply_to`, `image`/`images` <=10MB, `file`/`files` <=30MB incl. `.mp4`/`.webm`/`.mov`, `replace_draft_id`, `replace_reason`, `tool`). No blanks; put caveats in `note`. Call once. {{template "shared/visible_write_entities" .}} {{template "shared/visible_write_im" .}}{{template "shared/mcp_language" .}}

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
    "chat_name": { "type": "string" },
    "source": { "type": "string" },
    "reply_to": { "type": "string" },
    "tool": { "type": "string" },
    "image": { "type": "string" },
    "images": {
      "type": "array",
      "items": { "type": "string" }
    },
    "file": { "type": "string" },
    "files": {
      "type": "array",
      "items": { "type": "string" }
    },
    "replace_draft_id": { "type": "string" },
    "replace_reason": { "type": "string" },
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
