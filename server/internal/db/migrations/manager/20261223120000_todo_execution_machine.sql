-- Empty values fall back to source_machine for grants recorded before cross-machine target binding.
ALTER TABLE todo_decisions
    ADD COLUMN IF NOT EXISTS execution_machine text NOT NULL DEFAULT '';
