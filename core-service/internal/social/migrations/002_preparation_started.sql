-- When the publication entered the preparing status. The stale sweep
-- (social:sweep-stale) uses it to fail publications whose prepare job was lost.
-- Additive and idempotent: existing rows get now() (the migration time) as a
-- grace period, so nothing is swept on the first run.
ALTER TABLE social.publications
    ADD COLUMN IF NOT EXISTS preparation_started_at timestamptz NOT NULL DEFAULT now();

CREATE INDEX IF NOT EXISTS publications_preparation_started_idx
    ON social.publications (preparation_started_at) WHERE status = 'preparing';
