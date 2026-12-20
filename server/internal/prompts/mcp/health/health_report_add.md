Save a structured checkup or lab report with its numeric or text metrics into the user's private Health archive. When a metric's status is omitted and value plus ref_min/ref_max are provided, status (normal/high/low) is computed automatically. Available only in private sessions.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": [
    "report_date",
    "title"
  ],
  "properties": {
    "report_date": {
      "type": "string",
      "description": "Exam or report date (YYYY-MM-DD)."
    },
    "title": {
      "type": "string",
      "description": "Report title (e.g. Annual Checkup 2026)."
    },
    "institution": {
      "type": "string",
      "description": "Hospital, lab, or checkup center."
    },
    "summary": {
      "type": "string",
      "description": "Doctor conclusions or key summary."
    },
    "source": {
      "type": "string",
      "enum": [
        "chat",
        "doubao",
        "1password",
        "manual"
      ],
      "description": "Record origin; defaults to chat."
    },
    "dedup_key": {
      "type": "string",
      "description": "Optional idempotency key to avoid duplicate reports."
    },
    "metrics": {
      "type": "array",
      "items": {
        "type": "object",
        "required": [
          "name"
        ],
        "properties": {
          "name": {
            "type": "string"
          },
          "category": {
            "type": "string"
          },
          "value": {
            "type": "number"
          },
          "value_text": {
            "type": "string"
          },
          "unit": {
            "type": "string"
          },
          "ref_min": {
            "type": "number"
          },
          "ref_max": {
            "type": "number"
          },
          "ref_text": {
            "type": "string"
          },
          "status": {
            "type": "string",
            "enum": [
              "normal",
              "high",
              "low"
            ]
          }
        }
      },
      "description": "Structured lab or exam metrics from the report."
    }
  }
}
```
