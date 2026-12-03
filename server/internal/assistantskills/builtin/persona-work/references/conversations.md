# Persona conversations

Identify the chat and its current tags with `conversations_list` in the current space. Resolve ambiguous matches before editing. `conversation_tags_set(id, tags)` replaces the full set. Preserve unaffected tags and use `tags: []` only when asked to clear them all.

Use `conversation_rename` for ordinary chats. Main has no title and handles direction renaming. Archive only on request. Find the matching archived chat before restoring it with `conversation_unarchive`.

Use `conversation_new` to start a separate conversation and `conversation_send` to deliver a requested message. A queued receipt means the message is scheduled for delivery.
