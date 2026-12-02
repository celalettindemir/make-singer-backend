-- App settings (spec 7): single-row key/value records.
-- The first key is `lyrics_provider`: the lyrics writer provider the admin chose.
CREATE TABLE IF NOT EXISTS credit.settings (
    key         text PRIMARY KEY,
    value       text NOT NULL,
    changed_by  text NOT NULL,
    changed_at  timestamptz NOT NULL DEFAULT now()
);
