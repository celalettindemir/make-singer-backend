-- Federated identity matches: (provider, sub at the provider) -> our user_id.
--
-- The primary key (provider, sub) is a PAIR: the same sub value at two
-- different providers does not mean the same person, so sub alone is not
-- unique.
CREATE TABLE IF NOT EXISTS federated_identities (
    provider   text NOT NULL,
    sub        text NOT NULL,
    user_id    uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (provider, sub)
);

-- Account deletion and "which providers is this account linked to" look up
-- by user_id; a foreign key does not create an index on its own, so we add
-- it explicitly.
CREATE INDEX IF NOT EXISTS federated_identities_user_idx ON federated_identities (user_id);

-- A user cannot link to the same provider TWICE: otherwise an account we
-- signed in "with Google" would hold two different Google subs and it would
-- be unclear which one is valid.
CREATE UNIQUE INDEX IF NOT EXISTS federated_identities_user_provider_key
    ON federated_identities (user_id, provider);
