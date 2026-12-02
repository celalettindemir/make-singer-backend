-- Blocks, suspensions, terms acceptance, moderation log and report status
-- (native 15a). Additive and idempotent.
-- A stuck lock must fail the boot, not stall the live API.
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS social.blocks (
    blocker_id uuid NOT NULL,
    blocked_id uuid NOT NULL,
    created_at     timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (blocker_id, blocked_id),
    CHECK (blocker_id <> blocked_id)
);
CREATE INDEX IF NOT EXISTS blocks_blocked_idx ON social.blocks (blocked_id);

CREATE TABLE IF NOT EXISTS social.suspensions (
    user_id uuid PRIMARY KEY,
    started_at    timestamptz NOT NULL DEFAULT now(),
    admin_email text,
    reason        text NOT NULL DEFAULT '' CHECK (char_length(reason) <= 500)
);

CREATE TABLE IF NOT EXISTS social.terms_acceptances (
    user_id uuid PRIMARY KEY,
    version        text NOT NULL,
    accepted_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS social.moderation_log (
    id                   uuid PRIMARY KEY,
    admin_email         text NOT NULL,
    action                text NOT NULL CHECK (action IN
        ('remove', 'dismissed', 'close', 'clean_profile', 'reset_username', 'suspend', 'unsuspend')),
    target_type           text,
    target_id             uuid,
    target_user_id   uuid,
    note                text NOT NULL DEFAULT '' CHECK (char_length(note) <= 500),
    created_at            timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS moderation_log_user_idx
    ON social.moderation_log (target_user_id, created_at DESC);
CREATE INDEX IF NOT EXISTS moderation_log_created_idx
    ON social.moderation_log (created_at);

ALTER TABLE social.publications
    ADD COLUMN IF NOT EXISTS removed_at timestamptz,
    ADD COLUMN IF NOT EXISTS files_cleaned boolean NOT NULL DEFAULT false;

ALTER TABLE social.comments
    ADD COLUMN IF NOT EXISTS removed_at timestamptz;

ALTER TABLE social.reports
    ADD COLUMN IF NOT EXISTS status    text NOT NULL DEFAULT 'open',
    ADD COLUMN IF NOT EXISTS result    text,
    ADD COLUMN IF NOT EXISTS closed_by  text,
    ADD COLUMN IF NOT EXISTS closed_at  timestamptz;

ALTER TABLE social.reports DROP CONSTRAINT IF EXISTS reports_status_check;
ALTER TABLE social.reports ADD CONSTRAINT reports_status_check CHECK (status IN ('open', 'closed'));
ALTER TABLE social.reports DROP CONSTRAINT IF EXISTS reports_result_check;
ALTER TABLE social.reports ADD CONSTRAINT reports_result_check
    CHECK (result IN ('removed', 'dismissed', 'target_deleted'));
ALTER TABLE social.reports DROP CONSTRAINT IF EXISTS reports_status_result_check;
ALTER TABLE social.reports ADD CONSTRAINT reports_status_result_check
    CHECK ((status = 'open') = (result IS NULL));

ALTER TABLE social.reports DROP CONSTRAINT IF EXISTS reports_target_type_check;
ALTER TABLE social.reports ADD CONSTRAINT reports_target_type_check
    CHECK (target_type IN ('publication', 'comment', 'profile'));

ALTER TABLE social.reports ALTER COLUMN publication_id DROP NOT NULL;
ALTER TABLE social.reports DROP CONSTRAINT IF EXISTS reports_publication_id_profile_check;
ALTER TABLE social.reports ADD CONSTRAINT reports_publication_id_profile_check
    CHECK ((target_type = 'profile') = (publication_id IS NULL));

ALTER TABLE social.reports DROP CONSTRAINT IF EXISTS reports_reporter_id_target_type_target_id_key;
CREATE UNIQUE INDEX IF NOT EXISTS reports_open_unique
    ON social.reports (reporter_id, target_type, target_id) WHERE status = 'open';
CREATE INDEX IF NOT EXISTS reports_status_target_idx
    ON social.reports (status, target_type, target_id);
