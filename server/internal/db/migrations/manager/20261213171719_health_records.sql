-- Private Health archive tables: basic medical profile, health event timeline, checkup/lab reports and structured metrics.
CREATE TABLE IF NOT EXISTS health_profiles (
    id                     text        PRIMARY KEY DEFAULT 'default',
    blood_type             text        NOT NULL DEFAULT '',
    allergies              jsonb       NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(allergies) = 'array'),
    drug_contraindications jsonb       NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(drug_contraindications) = 'array'),
    chronic_conditions     jsonb       NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(chronic_conditions) = 'array'),
    optometry              jsonb       NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(optometry) = 'object'),
    emergency_notes        text        NOT NULL DEFAULT '',
    updated_at             timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS health_events (
    id                 text             PRIMARY KEY,
    dedup_key          text             UNIQUE,
    occurred_at        timestamptz      NOT NULL,
    -- validHealthEventKinds in server/internal/assistant/health_records.go
    kind               text             NOT NULL CHECK (kind IN ('symptom', 'visit', 'medication', 'checkup', 'vaccine', 'note')),
    title              text             NOT NULL,
    symptoms           jsonb            NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(symptoms) = 'array'),
    severity           text             NOT NULL DEFAULT '',
    temperature_c      double precision,
    medications        jsonb            NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(medications) = 'array'),
    hospital_or_doctor text             NOT NULL DEFAULT '',
    diagnosis          text             NOT NULL DEFAULT '',
    notes              text             NOT NULL DEFAULT '',
    source             text             NOT NULL DEFAULT 'manual',
    conversation_id    text             NOT NULL DEFAULT '',
    follow_up_date     text             NOT NULL DEFAULT '',
    created_at         timestamptz      NOT NULL DEFAULT now(),
    updated_at         timestamptz      NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS health_events_occurred_idx ON health_events (occurred_at DESC);
CREATE INDEX IF NOT EXISTS health_events_kind_occurred_idx ON health_events (kind, occurred_at DESC);

CREATE TABLE IF NOT EXISTS health_reports (
    id          text        PRIMARY KEY,
    dedup_key   text        UNIQUE,
    report_date text        NOT NULL,
    institution text        NOT NULL DEFAULT '',
    title       text        NOT NULL,
    summary     text        NOT NULL DEFAULT '',
    source      text        NOT NULL DEFAULT 'manual',
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS health_reports_date_idx ON health_reports (report_date DESC, created_at DESC);

CREATE TABLE IF NOT EXISTS health_report_metrics (
    id         text             PRIMARY KEY,
    report_id  text             NOT NULL REFERENCES health_reports(id) ON DELETE CASCADE,
    sort_order integer          NOT NULL DEFAULT 0,
    name       text             NOT NULL,
    category   text             NOT NULL DEFAULT '',
    value      double precision,
    value_text text             NOT NULL DEFAULT '',
    unit       text             NOT NULL DEFAULT '',
    ref_min    double precision,
    ref_max    double precision,
    ref_text   text             NOT NULL DEFAULT '',
    -- validHealthMetricStatuses in server/internal/assistant/health_records.go
    status     text             NOT NULL DEFAULT 'normal' CHECK (status IN ('', 'normal', 'high', 'low', 'abnormal'))
);

CREATE INDEX IF NOT EXISTS health_report_metrics_report_idx ON health_report_metrics (report_id, sort_order);
CREATE INDEX IF NOT EXISTS health_report_metrics_name_idx ON health_report_metrics (name);
