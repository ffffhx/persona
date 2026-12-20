Record a private health event (symptom, clinic visit, medication, checkup, vaccine, or note) in the user's private Health archive instead of the knowledge base. Defaults occurred_at to now, source to chat, and attaches the current conversation_id when omitted. Available only in private sessions.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": [
    "title"
  ],
  "properties": {
    "title": {
      "type": "string",
      "description": "Short event summary."
    },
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
      "description": "Event category; defaults to note."
    },
    "occurred_at": {
      "type": "string",
      "description": "When the event occurred (RFC3339 or YYYY-MM-DD); defaults to now."
    },
    "symptoms": {
      "type": "array",
      "items": {
        "type": "string"
      },
      "description": "List of symptoms."
    },
    "severity": {
      "type": "string",
      "enum": [
        "mild",
        "moderate",
        "severe"
      ],
      "description": "Optional symptom severity."
    },
    "temperature_c": {
      "type": "number",
      "description": "Optional body temperature in Celsius."
    },
    "medications": {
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
          "dose": {
            "type": "string"
          },
          "frequency": {
            "type": "string"
          }
        }
      },
      "description": "Medications taken or prescribed."
    },
    "hospital_or_doctor": {
      "type": "string",
      "description": "Clinic, hospital, or doctor name."
    },
    "diagnosis": {
      "type": "string",
      "description": "Doctor's diagnosis or assessment."
    },
    "notes": {
      "type": "string",
      "description": "Additional context or details."
    },
    "follow_up_date": {
      "type": "string",
      "description": "Planned follow-up date (YYYY-MM-DD)."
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
      "description": "Optional idempotency key to avoid duplicate records."
    }
  }
}
```
