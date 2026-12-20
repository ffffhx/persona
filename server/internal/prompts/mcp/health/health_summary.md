Generate a concise, doctor-ready Markdown summary of the user's private Health archive, including basic profile, allergies/contraindications, chronic conditions, optometry, recent events over the last N months, and key/abnormal checkup metrics. Available only in private sessions.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "months": {
      "type": "integer",
      "minimum": 1,
      "maximum": 120,
      "description": "How many recent months of health events to include (default 6)."
    }
  }
}
```
