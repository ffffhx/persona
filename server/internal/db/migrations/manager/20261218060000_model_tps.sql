-- Add nullable streaming output generation speed (TPS) columns to model_ttft_samples.
-- Idempotent and backward-compatible with older nodes that only report TTFT.
ALTER TABLE model_ttft_samples
    ADD COLUMN IF NOT EXISTS output_tokens   integer,
    ADD COLUMN IF NOT EXISTS gen_duration_ms integer,
    ADD COLUMN IF NOT EXISTS tps             double precision;
