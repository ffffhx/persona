# Feishu Realtime Listener Decoupling (Layer 3)

## 1. Root-Cause Summary

Inspection of the dedicated background Feishu realtime listener conversation (`is_main: false`, workspace `~/.persona/assistant`, no `persona-supervision/*:main` policy) alongside the Main Assistant conversation (`is_main: true`, `persona-supervision/<main-id>/.policy-meta.json` -> `{"key":"guided:main"}`) identified why group traffic still triggered multi-step local investigations in the Main Assistant:

1. **Broad relay rule**: The listener's original routing instructions allowed broad `conversation_send` escalations to Main on "important updates" without prohibiting unfinished fact-checks, raw local screenshot paths, or un-drafted group @mentions.
2. **Observed failure modes**:
   - Downloading a screenshot via `larkx_media` and then passing its local `.system_generated/steps/<n>/media_0.jpg` path into Main via `conversation_send` for investigation (sometimes retracted seconds later).
   - Sending incremental chatter updates asking Main to *"check whether frontend code handles punctuation joining"* instead of dispatching a `task_plan` worker directly from the listener.
   - Relaying direct @mentions into Main with historical context instead of creating `inbox_draft` directly inside the background listener and sending only a 1-line `COMPLETED_SUMMARY` (`ACTION_IN_MAIN: NONE`).

## 2. Decoupled Ownership Architecture

| Responsibility | Owner | Harness Policy |
|---|---|---|
| Receive `[larkx-realtime]` batches, deduplicate & filter noise | Background listener (`is_main: false`) | **Exempt** from Main Assistant Harness |
| Download & inspect Feishu screenshots (`larkx_media` + `read_file` on offloaded media) | Background listener (`is_main: false`) | Exempt (never forward raw image paths to Main) |
| Fact-checking code, PRD, issue tracker, logs, and executing L1/L2 fixes | Worker Agent dispatched by background listener via `task_plan` | `assistant: false` — **100% Unrestricted** |
| Checking `larkx_messages` for duplicate replies & creating outbound `inbox_draft` | Background listener (`is_main: false`) | Exempt (never ask Main to draft replies) |
| Surfacing owner-only L3 decisions (`ask_user`) or acknowledging 1-line terminal summaries | Main Assistant (`is_main: true`) | **Protected by Layers 1 & 2** |

## 3. Strict `conversation_send` Relay Contract (Listener -> Main)

The background listener may ONLY call `conversation_send` to Main using one of three **terminal-state** structured envelopes:

1. `RELAY_TYPE: L3_DECISION_NEEDED`
   - Prerequisites: Fact-checking (code/docs/issues/screenshots) is **already finished** inside the listener or its dispatched `task_plan` worker; options and a clear recommendation are ready.
   - Main action: Surface `ask_user` to the owner (0 local shell/file reads).
2. `RELAY_TYPE: COMPLETED_SUMMARY`
   - Prerequisites: L1/L2 investigation or fix is **already dispatched or closed**, and any needed `inbox_draft` is **already created** in Needs You.
   - Must include `ACTION_IN_MAIN: NONE` so Main outputs a single-line acknowledgement and executes 0 tools.
3. `RELAY_TYPE: P0_BLOCKER`
   - Prerequisites: Verified urgent blocker or production incident requiring immediate owner awareness (paired with `notify_user`).

### Hard Prohibitions (Validated by `scripts/validate-feishu-relay.mjs`)

- **NEVER** forward raw `[larkx-realtime]` blocks into Main.
- **NEVER** include local file paths to downloaded screenshots (`media_*.jpg`, `.system_generated/steps/...`) asking Main to inspect images.
- **NEVER** send open-ended investigation or drafting requests to Main (e.g., asking Main to check code, inspect screenshots, or draft a reply).
- **NEVER** send incremental chatter/retraction/edit play-by-play updates; buffer/debounce locally and only relay terminal outcomes.

## 4. Activation (Owner-Approved 1-Step Update)

No Hub or Node restart is needed for Layer 3. After owner approval, send the updated routing rules in `scripts/feishu-realtime-listener-prompt.md` (with `<MAIN_CONVERSATION_ID>` substituted) to the background Feishu realtime listener conversation via `conversation_send`.

### Verification

```bash
node --test scripts/validate-feishu-relay.test.mjs
```
