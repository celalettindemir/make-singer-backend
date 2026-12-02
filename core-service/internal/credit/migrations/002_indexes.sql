-- Additive indexes for per-user lookups and the action sweep.
CREATE INDEX IF NOT EXISTS subscriptions_user_idx
    ON credit.subscriptions (user_id);

CREATE INDEX IF NOT EXISTS purchases_user_idx
    ON credit.purchases (user_id);

CREATE INDEX IF NOT EXISTS actions_created_idx
    ON credit.actions (created_at);
