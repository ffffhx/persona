Wake yourself later with `prompt`; `new_conversation: true` uses its own chat. Wakes reset the message hop chain at most once per 10 minutes. `at` accepts RFC3339 or relative 30m/2h/1d. For repeats set `every` (5m-7d) once; never chain runs. Or use `cron` instead of at/every: 5 fields in the user's zone, at least 5m apart; @hourly/@daily/@weekly/@monthly/@yearly work. Day 0/7 is Sunday; restricted day fields match either. Inspect the reply's next runs. `until` cannot be a bare clock time.

Runs inherit Main chat's launcher/model/effort; overrides require an own conversation, and permission mode stays the user's choice. `fresh_each_run: true` starts a new chat each run with its state note.

For approved recurring work advancing a supervised to-do, pass its explicit `todo_id`; do not guess from a title. Omission keeps an association; "" clears it; one-shots refuse it. From the second run, progress is new Agent answers or tool calls (not waits or repeats), criterion changes or progress reports; a long stall asks Change approach / Keep waiting, even with `push: asked`. Get owner consent before creating or changing recurring work.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["prompt"],
  "properties": {
    "todo_id": { "type": "string" },
    "fresh_each_run": { "type": "boolean" },
    "at": {
      "type": "string",
      "description": "when; with every, the first run (default: one interval from now)"
    },
    "every": {
      "type": "string",
      "description": "repeat this often, e.g. 30m"
    },
    "cron": {
      "type": "string",
      "description": "minute hour day-of-month month day-of-week, e.g. */30 9-18 * * 1-5"
    },
    "prompt": {
      "type": "string",
      "description": "what to do then, self-contained"
    },
    "title": {
      "type": "string",
      "description": "short label shown in the app"
    },
    "new_conversation": { "type": "boolean" },
    "wake_on": {
      "type": "object",
      "description": "one-off only: run as soon as someone else writes in the chat you wrote to; else at `at`",
      "required": ["source", "chat"],
      "properties": {
        "source": { "type": "string", "enum": ["larkx", "larkcli"] },
        "chat": { "type": "string" },
        "thread": { "type": "string", "description": "larkcli topic id" },
        "from": {
          "type": "array",
          "items": { "type": "string" },
          "description": "user ids or exact names; required in groups"
        }
      }
    },
    "push": {
      "type": "string",
      "enum": ["every", "asked"],
      "description": "asked (default for new recurring tasks): only notify_user, watches/patrols (same chat skips push/channel; Main uses own); every (default for new one-shots): push every run (pass explicitly for briefings/reports). Omit keeps"
    },
    "inbox": {
      "type": "string",
      "enum": ["off", "worthy", "every"],
      "description": "Inbox rows, independent of push, only when the user asked: off (default), worthy (the run's inbox_post when worth a look), every (a row after each run). Omit keeps"
    },
    "until": {
      "type": ["string", "null"],
      "description": "end time (RFC 3339 or 30m/2h/1d); after it the task turns off and records a skipped run. null clears, omit keeps; a one-off ignores it"
    },
    "tier": { "type": "string", "description": "own chat's profile tier; replaces launcher/model/effort" },
    "launcher": {
      "type": "string",
      "description": "own chat's launcher; empty follows Main chat, omit keeps"
    },
    "model": {
      "type": "string",
      "description": "model id for the launcher (without one, pins the current launcher); empty uses its default; omit keeps"
    },
    "effort": {
      "type": "string",
      "enum": ["low", "medium", "high", "xhigh", "max"],
      "description": "thinking effort; empty clears, omit keeps"
    }
  }
}
```
