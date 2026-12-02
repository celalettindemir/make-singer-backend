-- Credit v2: expiring credit lots, debt, campaigns, admin columns.
-- 6a never went live: no data is carried over, the v1 bucket columns are
-- dropped outright (6v2-G14). 001/002 do not change.
--
-- The balance is stored nowhere: it is the remaining total of the lots that
-- have not expired, minus credit.accounts.debt.

-- Lots: every credit entry is one lot. expires_at NULL = never expires.
CREATE TABLE IF NOT EXISTS credit.lots (
    id               bigserial PRIMARY KEY,
    user_id          uuid NOT NULL,
    source           text NOT NULL
        CHECK (source IN ('plan', 'campaign', 'pack', 'admin')),
    ref              text NOT NULL,
    initial_amount   integer NOT NULL CHECK (initial_amount > 0),
    remaining        integer NOT NULL CHECK (remaining >= 0 AND remaining <= initial_amount),
    expires_at       timestamptz NULL,
    expiry_processed boolean NOT NULL DEFAULT false,
    -- Refund lot (P1): a refund that returns to an expired lot. It does not
    -- count in the plan/gift queries.
    refunded         boolean NOT NULL DEFAULT false,
    created_at       timestamptz NOT NULL DEFAULT now(),
    UNIQUE (source, ref)
);

CREATE INDEX IF NOT EXISTS lots_user_expires_idx
    ON credit.lots (user_id, expires_at);

-- The lots waiting for the expiry sweep.
CREATE INDEX IF NOT EXISTS lots_expiry_idx
    ON credit.lots (expires_at) WHERE NOT expiry_processed AND expires_at IS NOT NULL;

-- Which lot's remainder a movement changed, and by how much.
CREATE TABLE IF NOT EXISTS credit.lot_movements (
    movement_id  bigint NOT NULL,
    lot_id       bigint NOT NULL,
    delta        integer NOT NULL,
    PRIMARY KEY (movement_id, lot_id)
);

-- Account: the buckets go, the debt comes.
ALTER TABLE credit.accounts
    DROP COLUMN IF EXISTS plan_balance,
    DROP COLUMN IF EXISTS permanent_balance,
    DROP COLUMN IF EXISTS plan_period_end,
    DROP COLUMN IF EXISTS gift_received;

ALTER TABLE credit.accounts
    ADD COLUMN IF NOT EXISTS debt integer NOT NULL DEFAULT 0 CHECK (debt >= 0);

-- Movements: one signed amount, admin and campaign info.
ALTER TABLE credit.movements
    ADD COLUMN IF NOT EXISTS amount integer NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS actor text NULL,
    ADD COLUMN IF NOT EXISTS note text NULL,
    ADD COLUMN IF NOT EXISTS campaign_id bigint NULL,
    ADD COLUMN IF NOT EXISTS project_id uuid NULL,
    ADD COLUMN IF NOT EXISTS tier text NULL CHECK (tier IN ('plus', 'pro'));

-- v1 rows in development databases: the amount becomes the sum of the
-- bucket deltas; the welcome gift has no v2 counterpart and is deleted.
UPDATE credit.movements SET amount = plan_delta + permanent_delta;
DELETE FROM credit.movements WHERE kind = 'gift';

ALTER TABLE credit.movements
    DROP COLUMN IF EXISTS plan_delta,
    DROP COLUMN IF EXISTS permanent_delta;

ALTER TABLE credit.movements DROP CONSTRAINT IF EXISTS movements_kind_check;
ALTER TABLE credit.movements ADD CONSTRAINT movements_kind_check
    CHECK (kind IN ('render', 'render_refund', 'lyrics', 'lyrics_refund', 'master', 'master_refund',
                    'campaign', 'pack', 'plan_refill', 'plan_expiry', 'plan_lapse',
                    'campaign_expiry', 'admin', 'admin_expiry', 'store_refund'));

CREATE INDEX IF NOT EXISTS movements_created_idx
    ON credit.movements (created_at DESC, id DESC);

-- Subscriptions: four products, a pending tier change.
ALTER TABLE credit.subscriptions DROP CONSTRAINT IF EXISTS subscriptions_product_check;
ALTER TABLE credit.subscriptions ADD CONSTRAINT subscriptions_product_check
    CHECK (product IN ('plus.monthly', 'plus.yearly', 'pro.monthly', 'pro.yearly'));

ALTER TABLE credit.subscriptions
    ADD COLUMN IF NOT EXISTS next_product text NULL,
    ADD COLUMN IF NOT EXISTS grace_end timestamptz NULL;

-- Campaigns: at most one active campaign at a time.
CREATE TABLE IF NOT EXISTS credit.campaigns (
    id             bigserial PRIMARY KEY,
    name           text NOT NULL,
    quota          integer NOT NULL CHECK (quota > 0),
    per_user       integer NOT NULL CHECK (per_user > 0),
    validity_days  integer NOT NULL CHECK (validity_days > 0),
    end_date       date NULL,
    status         text NOT NULL
        CHECK (status IN ('active', 'quota_full', 'ended', 'stopped')),
    joined         integer NOT NULL DEFAULT 0,
    started_at     timestamptz NOT NULL,
    stopped_at     timestamptz NULL,
    created_by     text NOT NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS campaigns_single_active_idx
    ON credit.campaigns ((true)) WHERE status = 'active';

-- One gift per person for life: the user id and the e-mail hash are unique.
-- When the account is deleted, user_id and lot_id become NULL and
-- email_hash stays.
CREATE TABLE IF NOT EXISTS credit.campaign_participations (
    campaign_id  bigint NOT NULL,
    user_id      uuid NULL UNIQUE,
    email_hash   text NOT NULL UNIQUE,
    lot_id       bigint NULL,
    created_at   timestamptz NOT NULL DEFAULT now()
);
