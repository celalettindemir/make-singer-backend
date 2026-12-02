-- Sign-out (user revoke) deletes by these two columns; a foreign key does not
-- create an index on its own, so we add it explicitly.
CREATE INDEX IF NOT EXISTS refresh_tokens_user_client_idx
    ON refresh_tokens (user_id, client_id);
