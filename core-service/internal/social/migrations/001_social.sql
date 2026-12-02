-- All tables of the Discover (social) module. The tables of stages 5b-5d are
-- created here too, so later stages can add endpoints without a new
-- migration. Every statement is IF NOT EXISTS: API replicas roll start-first,
-- so the same migration can be seen twice.
--
-- No FK to the users table: identity deletes the user first; a cascade would
-- destroy the publication ids that the R2 cleanup needs (see AccountService).

CREATE TABLE IF NOT EXISTS social.profiles (
    user_id  uuid PRIMARY KEY,
    username text NOT NULL UNIQUE
        CHECK (username ~ '^[a-z0-9_.]{3,20}$'
               AND left(username, 1) <> '.'
               AND right(username, 1) <> '.'),
    display_name    text NOT NULL CHECK (char_length(display_name) BETWEEN 1 AND 40),
    bio           text NOT NULL DEFAULT '' CHECK (char_length(bio) <= 160),
    created_at     timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS social.publications (
    id                uuid PRIMARY KEY,
    slug              text NOT NULL UNIQUE CHECK (slug ~ '^[A-Za-z0-9]{8}$'),
    owner_id          uuid NOT NULL,
    title            text NOT NULL CHECK (char_length(title) BETWEEN 1 AND 80),
    description          text NOT NULL DEFAULT '' CHECK (char_length(description) <= 300),
    genre               text NOT NULL,
    bpm               integer NOT NULL,
    key_tonic         text NOT NULL,
    key_mode           text NOT NULL CHECK (key_mode IN ('major', 'minor')),
    duration_sec           integer NOT NULL CHECK (duration_sec > 0),
    visibility        text NOT NULL CHECK (visibility IN ('public', 'followers', 'link')),
    backing_enabled      boolean NOT NULL,
    comments_enabled        boolean NOT NULL,
    lyrics            jsonb NOT NULL,
    structure              jsonb NOT NULL,
    waveform       jsonb NOT NULL DEFAULT '[]',
    -- [{id, instrument, duration, objectKey}]; objectKey is never exposed.
    stem_list      jsonb NOT NULL DEFAULT '[]',
    -- Source keys: {masterKey, stems:[{id, instrument, duration, key}]}.
    -- Kept on the row so that retry can rebuild the same copy.
    preparation          jsonb NOT NULL,
    master_key   text,
    preview_key text,
    -- The original of a cover. No FK: the cover stays when the original is deleted and
    -- source_title / source_owner_username keep the last known values.
    source_publication_id   uuid,
    source_title     text,
    source_owner_username  text,
    status             text NOT NULL CHECK (status IN ('preparing', 'published', 'failed')),
    created_at         timestamptz NOT NULL DEFAULT now(),
    deleted_at           timestamptz
);

CREATE INDEX IF NOT EXISTS publications_owner_idx ON social.publications (owner_id, created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS publications_feed_idx ON social.publications (created_at DESC, id DESC)
    WHERE deleted_at IS NULL AND status = 'published';
CREATE INDEX IF NOT EXISTS publications_source_idx ON social.publications (source_publication_id)
    WHERE source_publication_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS social.likes (
    user_id uuid NOT NULL,
    publication_id     uuid NOT NULL REFERENCES social.publications (id) ON DELETE CASCADE,
    created_at    timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, publication_id)
);
CREATE INDEX IF NOT EXISTS likes_publication_idx ON social.likes (publication_id, created_at);

CREATE TABLE IF NOT EXISTS social.follows (
    follower_id      uuid NOT NULL,
    followed_id uuid NOT NULL,
    created_at       timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (follower_id, followed_id),
    CHECK (follower_id <> followed_id)
);
CREATE INDEX IF NOT EXISTS follows_followed_idx ON social.follows (followed_id);

CREATE TABLE IF NOT EXISTS social.comments (
    id        uuid PRIMARY KEY,
    publication_id  uuid NOT NULL REFERENCES social.publications (id) ON DELETE CASCADE,
    author_id  uuid NOT NULL,
    text     text NOT NULL CHECK (char_length(text) BETWEEN 1 AND 500),
    time_ms  integer CHECK (time_ms >= 0),
    created_at timestamptz NOT NULL DEFAULT now(),
    deleted_at   timestamptz
);
CREATE INDEX IF NOT EXISTS comments_publication_idx ON social.comments (publication_id, created_at);
CREATE INDEX IF NOT EXISTS comments_author_idx ON social.comments (author_id);

-- publication_id: the publication the target belongs to (a comment's
-- publication when the target is a comment).
-- The polymorphic target_id cannot carry a FK; the cascade comes through this column.
CREATE TABLE IF NOT EXISTS social.reports (
    id          uuid PRIMARY KEY,
    reporter_id uuid NOT NULL,
    target_type  text NOT NULL CHECK (target_type IN ('publication', 'comment')),
    target_id    uuid NOT NULL,
    publication_id    uuid NOT NULL REFERENCES social.publications (id) ON DELETE CASCADE,
    reason       text NOT NULL CHECK (reason IN ('spam', 'harassment', 'copyright', 'inappropriate', 'other')),
    description    text NOT NULL DEFAULT '' CHECK (char_length(description) <= 300),
    created_at   timestamptz NOT NULL DEFAULT now(),
    UNIQUE (reporter_id, target_type, target_id)
);
