-- The felt world a publication shows (native 21c). The apps choose it; the
-- server only keeps it. NULL on rows from before. Additive and idempotent.
-- A stuck lock must fail the boot, not stall the live API.
SET LOCAL lock_timeout = '5s';

ALTER TABLE social.publications
    ADD COLUMN IF NOT EXISTS world_id text;
