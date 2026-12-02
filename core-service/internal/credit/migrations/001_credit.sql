-- Tables of the credit module. Every statement is IF NOT EXISTS: API
-- replicas roll start-first, so the same migration may be seen twice.
--
-- There is NO foreign key to the users table: identity deletes the user
-- first; account deletion cleans up credit itself (the account is deleted,
-- subscriptions and purchases are anonymised, movements are deleted).

CREATE TABLE IF NOT EXISTS credit.accounts (
    user_id           uuid PRIMARY KEY,
    plan_balance      integer NOT NULL DEFAULT 0,
    permanent_balance integer NOT NULL DEFAULT 0,
    plan_period_end   timestamptz NULL,
    store_token       uuid NOT NULL UNIQUE DEFAULT gen_random_uuid(),
    gift_received     boolean NOT NULL DEFAULT false,
    updated_at        timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS credit.movements (
    id              bigserial PRIMARY KEY,
    user_id         uuid NOT NULL,
    kind            text NOT NULL
        CHECK (kind IN ('render', 'render_refund', 'lyrics', 'lyrics_refund', 'gift',
                        'pack', 'plan_refill', 'plan_expiry', 'store_refund')),
    ref             text NOT NULL,
    plan_delta      integer NOT NULL,
    permanent_delta integer NOT NULL,
    reason          text NOT NULL DEFAULT '',
    created_at      timestamptz NOT NULL DEFAULT now(),
    UNIQUE (kind, ref)
);

CREATE INDEX IF NOT EXISTS movements_user_idx
    ON credit.movements (user_id, id DESC);

CREATE TABLE IF NOT EXISTS credit.actions (
    ref         text PRIMARY KEY,
    user_id     uuid NOT NULL,
    kind        text NOT NULL,
    usage       integer NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS credit.subscriptions (
    user_id                 uuid NULL,
    store                   text NOT NULL,
    original_transaction_id text NOT NULL,
    product                 text NOT NULL,
    status                  text NOT NULL
        CHECK (status IN ('active', 'billing_issue', 'grace', 'expired', 'refunded')),
    period_end              timestamptz NULL,
    auto_renew              boolean NOT NULL DEFAULT true,
    next_refill             timestamptz NULL,
    refill_anchor           timestamptz NULL,
    refill_count            integer NOT NULL DEFAULT 0,
    environment             text NOT NULL,
    PRIMARY KEY (store, original_transaction_id)
);

CREATE INDEX IF NOT EXISTS subscriptions_next_refill_idx
    ON credit.subscriptions (next_refill) WHERE status = 'active';

CREATE TABLE IF NOT EXISTS credit.purchases (
    store           text NOT NULL,
    transaction_id  text NOT NULL,
    user_id         uuid NULL,
    product         text NOT NULL,
    credits         integer NOT NULL,
    status          text NOT NULL,
    environment     text NOT NULL,
    raw_payload     jsonb NULL,
    created_at      timestamptz NOT NULL DEFAULT now(),
    UNIQUE (store, transaction_id)
);
