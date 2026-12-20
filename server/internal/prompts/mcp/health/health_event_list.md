List or search the user's private health events (symptoms, visits, medications, checkups, vaccines, notes), ordered newest first. Available only in private sessions.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "kind": {
      "type": "string",
      "enum": [
        "symptom",
        "visit",
        "medication",
        "checkup",
        "vaccine",
        "note"
      ],
      "description": "Optional event kind filter."
    },
    "query": {
      "type": "string",
      "description": "Optional keyword matching title, symptoms, medications, diagnosis, clinic, or notes."
    },
    "from": {
      "type": "string",
      "description": "Start date/time inclusive (RFC3339 or YYYY-MM-DD)."
    },
    "to": {
      "type": "string",
      "description": "End date/time inclusive (RFC3339 or YYYY-MM-DD)."
    },
    "limit": {
      "type": "integer",
      "minimum": 1,
      "maximum": 200,
      "description": "Maximum number of events to return (default 50)."
    }
  }
}
```
