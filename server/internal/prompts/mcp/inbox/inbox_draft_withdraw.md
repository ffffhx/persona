Withdraw an open, unsent standalone outgoing draft from Needs you. Own conversation only; refuses sent or non-draft items; already-withdrawn drafts are idempotent.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["draft_id"],
  "properties": {
    "draft_id": { "type": "string" },
    "reason": { "type": "string" }
  }
}
```
