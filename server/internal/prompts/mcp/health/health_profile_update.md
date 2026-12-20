Update the user's private health profile (blood type, allergies, drug contraindications, chronic conditions, optometry prescription, emergency notes). By default, non-empty scalar fields overwrite existing values and list fields merge unique items; set replace=true to overwrite the full profile with the supplied values. Available only in private sessions.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "replace": {
      "type": "boolean",
      "description": "When true, replace the entire profile with the provided fields instead of merging."
    },
    "blood_type": {
      "type": "string",
      "description": "Blood type (e.g. A+, O-)."
    },
    "allergies": {
      "type": "array",
      "items": {
        "type": "string"
      },
      "description": "Allergies list."
    },
    "drug_contraindications": {
      "type": "array",
      "items": {
        "type": "string"
      },
      "description": "Medications or substances to avoid."
    },
    "chronic_conditions": {
      "type": "array",
      "items": {
        "type": "string"
      },
      "description": "Ongoing or chronic medical conditions."
    },
    "optometry": {
      "type": "object",
      "properties": {
        "right_eye": {
          "type": "object",
          "properties": {
            "sph": {
              "type": "string"
            },
            "cyl": {
              "type": "string"
            },
            "axis": {
              "type": "string"
            }
          }
        },
        "left_eye": {
          "type": "object",
          "properties": {
            "sph": {
              "type": "string"
            },
            "cyl": {
              "type": "string"
            },
            "axis": {
              "type": "string"
            }
          }
        },
        "pd": {
          "type": "string",
          "description": "Pupillary distance."
        },
        "exam_date": {
          "type": "string",
          "description": "Exam date (YYYY-MM-DD)."
        },
        "clinic": {
          "type": "string",
          "description": "Optometry clinic or hospital."
        },
        "notes": {
          "type": "string"
        }
      }
    },
    "emergency_notes": {
      "type": "string",
      "description": "Important emergency or baseline medical notes."
    }
  }
}
```
