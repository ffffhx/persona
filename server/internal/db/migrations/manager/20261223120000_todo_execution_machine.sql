-- Cross-machine execution grants persist grants_execute=false in the legacy column and set
-- execution_target_grant=true so an older Hub rolling back to fork/main never mistakes a
-- cross-machine approval for a grant on source_machine.
-- execution_scope_revision binds an execution grant to the brief scope revision in effect
-- when the owner approved it so intermediate scope edits cannot be bypassed by rebinding.
-- execution_offer_denied marks an explicit owner choice that did not grant execution on an
-- execution-offer decision card so the same-machine engagement fallback stays fail-closed.
ALTER TABLE todo_decisions
    ADD COLUMN IF NOT EXISTS execution_machine text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS execution_target_grant boolean NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS execution_scope_revision text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS execution_offer_denied boolean NOT NULL DEFAULT false;
