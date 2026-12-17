-- Passive model × egress IP (proxy node) TTFT observations for the Machines page.
CREATE TABLE IF NOT EXISTS model_ttft_samples (
    id          bigserial PRIMARY KEY,
    ts          timestamptz NOT NULL,
    machine_id  text NOT NULL,
    agent       text NOT NULL,
    model       text NOT NULL,
    ttft_ms     integer NOT NULL,
    ttfb_ms     integer,
    precision   text NOT NULL,
    egress_ip   text NOT NULL,
    proxy_node  text NOT NULL,
    region      text NOT NULL DEFAULT '',
    routing     text NOT NULL DEFAULT 'proxy',
    sample_key  text NOT NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS model_ttft_samples_dedup ON model_ttft_samples (machine_id, sample_key);
CREATE INDEX IF NOT EXISTS model_ttft_samples_ts ON model_ttft_samples (ts DESC);
