CREATE TABLE IF NOT EXISTS jobs.vocal_ranges (
    owner       text PRIMARY KEY,
    low         int NOT NULL,
    high        int NOT NULL,
    center      int NOT NULL,
    source      text NOT NULL,
    measured_at timestamptz NOT NULL,
    updated_at  timestamptz NOT NULL DEFAULT now()
);
