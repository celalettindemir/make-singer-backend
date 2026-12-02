CREATE TABLE IF NOT EXISTS jobs.jobs (
    id           uuid PRIMARY KEY,
    owner        text NOT NULL,
    kind         text NOT NULL,
    status       text NOT NULL,
    progress     int NOT NULL DEFAULT 0,
    step         text,
    project_id   text NOT NULL DEFAULT '',
    project_name text NOT NULL DEFAULT '',
    input        jsonb,
    result       jsonb,
    error        text,
    error_code   text,
    attempt      int NOT NULL DEFAULT 0,
    last_seq     bigint NOT NULL DEFAULT 0,
    created_at   timestamptz NOT NULL,
    started_at   timestamptz,
    finished_at  timestamptz,
    expires_at   timestamptz NOT NULL
);

CREATE INDEX IF NOT EXISTS jobs_owner_created ON jobs.jobs (owner, created_at DESC);
CREATE UNIQUE INDEX IF NOT EXISTS jobs_active_lyrics ON jobs.jobs (owner, project_id)
    WHERE kind = 'lyrics' AND status IN ('queued', 'running');
CREATE INDEX IF NOT EXISTS jobs_expires ON jobs.jobs (expires_at);

CREATE TABLE IF NOT EXISTS jobs.job_events (
    job_id     uuid NOT NULL REFERENCES jobs.jobs (id) ON DELETE CASCADE,
    seq        bigint NOT NULL,
    kind       text NOT NULL,
    data       jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (job_id, seq)
);

CREATE TABLE IF NOT EXISTS jobs.devices (
    token      text PRIMARY KEY,
    owner      text NOT NULL,
    platform   text NOT NULL,
    language   text NOT NULL,
    version    text NOT NULL DEFAULT '',
    updated_at timestamptz NOT NULL
);

CREATE INDEX IF NOT EXISTS devices_owner ON jobs.devices (owner);
