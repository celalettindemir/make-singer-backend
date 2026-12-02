package credit

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

// Lot movement kinds written by the lot primitives (credit.movements.kind).
const (
	kindLyrics         = "lyrics"
	kindCampaign       = "campaign"
	kindPlanRefill     = "plan_refill"
	kindPlanExpiry     = "plan_expiry"
	kindStoreRefund    = "store_refund"
	kindAdmin          = "admin"
	kindPlanLapse      = "plan_lapse"
	kindCampaignExpiry = "campaign_expiry"
	kindAdminExpiry    = "admin_expiry"
)

// expiryKind maps a lot source to its expiry movement kind. Packs never
// expire.
var expiryKind = map[LotSource]string{
	LotPlan:     kindPlanLapse,
	LotCampaign: kindCampaignExpiry,
	LotAdmin:    kindAdminExpiry,
}

// ErrBalanceTooLow is returned by DeductAdmin when the deduction would take
// the balance below zero.
var ErrBalanceTooLow = errors.New("credit: balance too low")

// ErrLotNotFound is returned by ClawBackPack when the user has no lot for
// the pack.
var ErrLotNotFound = errors.New("credit: lot not found")

// Grant describes a credit entry: one new lot.
type Grant struct {
	Source     LotSource
	Amount     int
	ExpiresAt  *time.Time
	By, Note   string
	CampaignID *int64
	// Tier is the plan tier of a plan lot (recorded on plan_refill).
	Tier Tier
}

// Lot is one live, non-empty lot as shown to the user.
type Lot struct {
	Source    LotSource
	Amount    int
	ExpiresAt *time.Time
	// Refund marks a grace lot a refund created (P1). It is never the plan
	// lot of P3 and never a campaign gift.
	Refund bool
}

// liveLot is the predicate of a lot that counts: not swept or ended, and
// not past its end at $2 (the caller's now). $1 is the user id.
const liveLot = `user_id = $1::text::uuid AND NOT expiry_processed AND (expires_at IS NULL OR expires_at > $2)`

// spendOrder is 6v2 §2.2: soonest end first, no end last; ties plan,
// campaign, admin, pack; then lot id.
const spendOrder = `ORDER BY expires_at ASC NULLS LAST,
	CASE source WHEN 'plan' THEN 0 WHEN 'campaign' THEN 1 WHEN 'admin' THEN 2 ELSE 3 END,
	id`

type queryRower interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// balanceOf is SUM(remaining) of live lots minus the debt. It never creates an
// account.
func balanceOf(ctx context.Context, q queryRower, userID string, now time.Time) (int, error) {
	var bal int
	err := q.QueryRow(ctx, `
		SELECT COALESCE((SELECT SUM(remaining) FROM credit.lots WHERE `+liveLot+`), 0)
		     - COALESCE((SELECT debt FROM credit.accounts WHERE user_id = $1::text::uuid), 0)`,
		userID, now).Scan(&bal)
	if err != nil {
		return 0, fmt.Errorf("could not read the credit balance: %w", err)
	}
	return bal, nil
}

// ErrMovementOwner is returned (wrapped) when a (kind, ref) is already taken
// by another user.
var ErrMovementOwner = errors.New("credit: movement belongs to another user")

// movementDone reports whether (kind, ref) is already in the ledger. A row of
// another user is an error: refs are never shared between users.
func movementDone(ctx context.Context, tx pgx.Tx, userID, kind, ref string) (bool, error) {
	var owner string
	err := tx.QueryRow(ctx,
		`SELECT user_id::text FROM credit.movements WHERE kind = $1 AND ref = $2`, kind, ref).Scan(&owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("could not check the ledger: %w", err)
	}
	if owner != userID {
		return false, fmt.Errorf("credit: movement %s/%s belongs to another user: %w", kind, ref, ErrMovementOwner)
	}
	return true, nil
}

type movement struct {
	userID, kind, ref string
	amount            int
	by, note          string
	campaignID        *int64
	reason            string
	projectID         string
	tier              Tier
	// allowDebt lets the spend through while the account owes debt (admin
	// deductions only).
	allowDebt bool
}

// Meta is the extra data a debit records on its movement: the operation
// (reason, shown as the history operation) and the project it was spent on.
type Meta struct {
	Reason    string
	ProjectID string
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func nullText(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// insertMovement writes the ledger row; amount is the signed balance change.
func insertMovement(ctx context.Context, tx pgx.Tx, m movement) (int64, error) {
	var id int64
	err := tx.QueryRow(ctx, `
		INSERT INTO credit.movements (user_id, kind, ref, amount, actor, note, campaign_id, reason, project_id, tier)
		VALUES ($1::text::uuid, $2, $3, $4, $5, $6, $7, $8, $9::text::uuid, $10) RETURNING id`,
		m.userID, m.kind, m.ref, m.amount, nullText(m.by), nullText(m.note), m.campaignID,
		m.reason, nullText(m.projectID), nullText(string(m.tier))).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("could not write the ledger movement: %w", err)
	}
	return id, nil
}

// lotDelta changes a lot's remainder and records it against the movement.
func lotDelta(ctx context.Context, tx pgx.Tx, movementID, lotID int64, delta int) error {
	if _, err := tx.Exec(ctx,
		`UPDATE credit.lots SET remaining = remaining + $2 WHERE id = $1`, lotID, delta); err != nil {
		return fmt.Errorf("could not update the lot: %w", err)
	}
	return recordLotDelta(ctx, tx, movementID, lotID, delta)
}

func recordLotDelta(ctx context.Context, tx pgx.Tx, movementID, lotID int64, delta int) error {
	if _, err := tx.Exec(ctx,
		`INSERT INTO credit.lot_movements (movement_id, lot_id, delta) VALUES ($1, $2, $3)`,
		movementID, lotID, delta); err != nil {
		return fmt.Errorf("could not record the lot movement: %w", err)
	}
	return nil
}

// spendLots takes amount from the live lots in spend order. The caller
// holds the account lock and has checked the balance covers amount.
func spendLots(ctx context.Context, tx pgx.Tx, userID string, movementID int64, amount int, now time.Time) error {
	rows, err := tx.Query(ctx, `
		SELECT id, remaining FROM credit.lots
		WHERE `+liveLot+` AND remaining > 0 `+spendOrder+` FOR UPDATE`, userID, now)
	if err != nil {
		return fmt.Errorf("could not read the lots: %w", err)
	}
	type lot struct {
		id     int64
		remain int
	}
	var lots []lot
	for rows.Next() {
		var l lot
		if err := rows.Scan(&l.id, &l.remain); err != nil {
			rows.Close()
			return fmt.Errorf("could not read a lot: %w", err)
		}
		lots = append(lots, l)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("could not read the lots: %w", err)
	}
	left := amount
	for _, l := range lots {
		if left == 0 {
			break
		}
		take := min(l.remain, left)
		if err := lotDelta(ctx, tx, movementID, l.id, -take); err != nil {
			return err
		}
		left -= take
	}
	if left > 0 {
		return fmt.Errorf("credit: lots short by %d after the balance check", left)
	}
	return nil
}

// spendTx is the shared body of Debit, DeductAdmin and SpendAction. The
// caller holds the account lock. short is true (and nothing is written)
// when the balance does not cover amount.
func spendTx(ctx context.Context, tx pgx.Tx, m movement, now time.Time) (balance, debt int, short bool, err error) {
	if m.amount <= 0 {
		return 0, 0, false, fmt.Errorf("credit: spend amount must be positive, got %d", m.amount)
	}
	bal, err := balanceOf(ctx, tx, m.userID, now)
	if err != nil {
		return 0, 0, false, err
	}
	done, err := movementDone(ctx, tx, m.userID, m.kind, m.ref)
	if err != nil || done {
		return bal, 0, false, err
	}
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE((SELECT debt FROM credit.accounts WHERE user_id = $1::text::uuid), 0)`, m.userID).Scan(&debt); err != nil {
		return 0, 0, false, fmt.Errorf("could not read the debt: %w", err)
	}
	if bal < m.amount {
		return bal, debt, true, nil
	}
	// P2 / R-CRD-12: nothing is spent while debt is owed.
	if !m.allowDebt && debt > 0 {
		return bal, debt, true, nil
	}
	amount := m.amount
	m.amount = -amount
	id, err := insertMovement(ctx, tx, m)
	if err != nil {
		return 0, 0, false, err
	}
	if err := spendLots(ctx, tx, m.userID, id, amount, now); err != nil {
		return 0, 0, false, err
	}
	return bal - amount, debt, false, nil
}

func (s *PostgresStore) spend(ctx context.Context, m movement, now time.Time) (balance, debt int, short bool, err error) {
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		if _, err := lockAccount(ctx, tx, m.userID, true); err != nil {
			return fmt.Errorf("could not lock the credit account: %w", err)
		}
		var err error
		balance, debt, short, err = spendTx(ctx, tx, m, now)
		return err
	})
	return balance, debt, short, err
}

// Balance returns the spendable balance at now (live lots minus debt). It
// never creates an account.
func (s *PostgresStore) Balance(ctx context.Context, userID string, now time.Time) (int, error) {
	return balanceOf(ctx, s.pool, userID, now)
}

// Debit takes amount from the live lots in spend order under (kind, ref). A
// repeated (kind, ref) returns the current balance and changes nothing. A
// balance (debt counted) below amount gives *InsufficientError.
func (s *PostgresStore) Debit(ctx context.Context, userID, kind, ref string, amount int, meta Meta, now time.Time) (int, error) {
	bal, debt, short, err := s.spend(ctx,
		movement{userID: userID, kind: kind, ref: ref, amount: amount, reason: meta.Reason, projectID: meta.ProjectID}, now)
	if err != nil {
		return 0, err
	}
	if short {
		return 0, &InsufficientError{Required: amount, Balance: bal, Debt: debt}
	}
	return bal, nil
}

// DeductAdmin removes amount in spend order as an admin adjustment
// (admin). It gives ErrBalanceTooLow when the balance would go below 0.
func (s *PostgresStore) DeductAdmin(ctx context.Context, userID, ref string, amount int, by, note string, now time.Time) (int, error) {
	bal, _, short, err := s.spend(ctx,
		movement{userID: userID, kind: kindAdmin, ref: ref, amount: amount, by: by, note: note, allowDebt: true}, now)
	if err != nil {
		return 0, err
	}
	if short {
		return bal, ErrBalanceTooLow
	}
	return bal, nil
}

// Refund reverses the debit (debitKind, ref) of userID under (refundKind,
// ref): every lot the debit took from gets its part back. A lot that is no
// longer live (expired or ended) is not touched; its part becomes a new lot
// of the same source ending at now+grace, ref "<ref>:<lot id>" (P1).
// refunded is false (nothing changes) when the debit is missing, the
// refund already exists or the user has no account.
func (s *PostgresStore) Refund(ctx context.Context, userID, debitKind, refundKind, ref string, now time.Time, grace time.Duration) (balance int, refunded bool, err error) {
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		if _, err := lockAccount(ctx, tx, userID, false); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return fmt.Errorf("could not lock the credit account: %w", err)
		}
		bal, err := balanceOf(ctx, tx, userID, now)
		if err != nil {
			return err
		}
		balance = bal
		var debitID int64
		var reason string
		var projectID *string
		err = tx.QueryRow(ctx, `
			SELECT id, reason, project_id::text FROM credit.movements
			WHERE kind = $1 AND ref = $2 AND user_id = $3::text::uuid`, debitKind, ref, userID).
			Scan(&debitID, &reason, &projectID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("could not read the debit: %w", err)
		}
		if debitKind == kindLyrics {
			// A refunded lyrics action is closed, even when the refund was
			// already written.
			if _, err := tx.Exec(ctx, `DELETE FROM credit.actions WHERE ref = $1`, ref); err != nil {
				return fmt.Errorf("could not close the action: %w", err)
			}
		}
		done, err := movementDone(ctx, tx, userID, refundKind, ref)
		if err != nil || done {
			return err
		}

		rows, err := tx.Query(ctx, `
			SELECT d.id, -dh.delta, d.source,
			       d.expiry_processed OR (d.expires_at IS NOT NULL AND d.expires_at <= $2)
			FROM credit.lot_movements dh JOIN credit.lots d ON d.id = dh.lot_id
			WHERE dh.movement_id = $1 AND dh.delta < 0
			ORDER BY d.id FOR UPDATE OF d`, debitID, now)
		if err != nil {
			return fmt.Errorf("could not read the debited lots: %w", err)
		}
		type part struct {
			lotID   int64
			amount  int
			source  string
			expired bool
		}
		var parts []part
		total := 0
		for rows.Next() {
			var p part
			if err := rows.Scan(&p.lotID, &p.amount, &p.source, &p.expired); err != nil {
				rows.Close()
				return fmt.Errorf("could not read a debited lot: %w", err)
			}
			parts = append(parts, p)
			total += p.amount
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("could not read the debited lots: %w", err)
		}

		id, err := insertMovement(ctx, tx, movement{
			userID: userID, kind: refundKind, ref: ref, amount: total,
			reason: reason, projectID: deref(projectID),
		})
		if err != nil {
			return err
		}
		for _, p := range parts {
			if !p.expired {
				if err := lotDelta(ctx, tx, id, p.lotID, p.amount); err != nil {
					return err
				}
				continue
			}
			var graceID int64
			if err := tx.QueryRow(ctx, `
				INSERT INTO credit.lots (user_id, source, ref, initial_amount, remaining, expires_at, refunded)
				VALUES ($1::text::uuid, $2, $3, $4, $4, $5, true) RETURNING id`,
				userID, p.source, ref+":"+strconv.FormatInt(p.lotID, 10), p.amount, now.Add(grace)).Scan(&graceID); err != nil {
				return fmt.Errorf("could not write the refund lot: %w", err)
			}
			if err := recordLotDelta(ctx, tx, id, graceID, p.amount); err != nil {
				return err
			}
		}
		balance, refunded = bal+total, true
		return nil
	})
	return balance, refunded, err
}

// Grant writes a new lot under (kind, ref), lot ref = ref. Debt is paid
// first (P2): the lot keeps initial_amount = Amount and starts with remaining =
// Amount − paid; the lot_movements row records that net start. A repeated
// (kind, ref) returns the current balance and changes nothing.
func (s *PostgresStore) Grant(ctx context.Context, userID, kind, ref string, g Grant, now time.Time) (int, error) {
	var balance int
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		var err error
		balance, err = grantTx(ctx, tx, userID, kind, ref, g, now)
		return err
	})
	return balance, err
}

// grantTx is Grant inside tx. It takes the account lock itself (taking it
// again in the same transaction is harmless).
func grantTx(ctx context.Context, tx pgx.Tx, userID, kind, ref string, g Grant, now time.Time) (int, error) {
	if g.Amount <= 0 {
		return 0, fmt.Errorf("credit: grant amount must be positive, got %d", g.Amount)
	}
	if !g.Source.valid() {
		return 0, fmt.Errorf("credit: unknown lot source %q", g.Source)
	}
	if g.Source == LotPack && g.ExpiresAt != nil {
		return 0, errors.New("credit: pack lots never expire")
	}
	acct, err := lockAccount(ctx, tx, userID, true)
	if err != nil {
		return 0, fmt.Errorf("could not lock the credit account: %w", err)
	}
	bal, err := balanceOf(ctx, tx, userID, now)
	if err != nil {
		return 0, err
	}
	done, err := movementDone(ctx, tx, userID, kind, ref)
	if err != nil || done {
		return bal, err
	}
	id, err := insertMovement(ctx, tx, movement{
		userID: userID, kind: kind, ref: ref, amount: g.Amount,
		by: g.By, note: g.Note, campaignID: g.CampaignID, tier: g.Tier,
	})
	if err != nil {
		return 0, err
	}
	paid := min(acct.Debt, g.Amount)
	if paid > 0 {
		if _, err := tx.Exec(ctx,
			`UPDATE credit.accounts SET debt = debt - $2, updated_at = now() WHERE user_id = $1::text::uuid`,
			userID, paid); err != nil {
			return 0, fmt.Errorf("could not pay the debt: %w", err)
		}
	}
	var lotID int64
	if err := tx.QueryRow(ctx, `
		INSERT INTO credit.lots (user_id, source, ref, initial_amount, remaining, expires_at)
		VALUES ($1::text::uuid, $2, $3, $4, $5, $6) RETURNING id`,
		userID, string(g.Source), ref, g.Amount, g.Amount-paid, g.ExpiresAt).Scan(&lotID); err != nil {
		return 0, fmt.Errorf("could not write the lot: %w", err)
	}
	if err := recordLotDelta(ctx, tx, id, lotID, g.Amount-paid); err != nil {
		return 0, err
	}
	return bal + g.Amount, nil
}

// endLivePlan ends the user's live plan lots under (plan_expiry, ref) when
// there are any; with none it writes nothing, so a first refill leaves no
// empty plan_expiry row. The caller holds the account lock.
func endLivePlan(ctx context.Context, tx pgx.Tx, userID, ref string, now time.Time) error {
	var live bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM credit.lots WHERE `+liveLot+` AND source = 'plan' AND NOT refunded)`, userID, now).Scan(&live); err != nil {
		return fmt.Errorf("could not read the plan lots: %w", err)
	}
	if !live {
		return nil
	}
	_, err := endPlanLotsTx(ctx, tx, userID, kindPlanExpiry, ref, now)
	return err
}

// lotTier is the plan tier recorded on the grant movement of lot lotID, or
// "" when there is none (a refund lot, an old row).
func lotTier(ctx context.Context, tx pgx.Tx, lotID int64) (Tier, error) {
	var tier *string
	err := tx.QueryRow(ctx, `
		SELECT h.tier FROM credit.lot_movements dh JOIN credit.movements h ON h.id = dh.movement_id
		WHERE dh.lot_id = $1 AND h.kind = 'plan_refill' LIMIT 1`, lotID).Scan(&tier)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("could not read the lot tier: %w", err)
	}
	return Tier(deref(tier)), nil
}

// EndPlanLots ends every live plan lot at once under (kind, ref): remainders
// go to zero and the lots are marked done, so neither the sweep nor a
// refund touches them again. The movement is written even when nothing
// remains (it records the end) and carries the tier of the ended lot.
func (s *PostgresStore) EndPlanLots(ctx context.Context, userID, kind, ref string, now time.Time) (int, error) {
	var balance int
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		var err error
		balance, err = endPlanLotsTx(ctx, tx, userID, kind, ref, now)
		return err
	})
	return balance, err
}

// endPlanLotsTx is EndPlanLots inside tx.
func endPlanLotsTx(ctx context.Context, tx pgx.Tx, userID, kind, ref string, now time.Time) (int, error) {
	if _, err := lockAccount(ctx, tx, userID, true); err != nil {
		return 0, fmt.Errorf("could not lock the credit account: %w", err)
	}
	bal, err := balanceOf(ctx, tx, userID, now)
	if err != nil {
		return 0, err
	}
	done, err := movementDone(ctx, tx, userID, kind, ref)
	if err != nil || done {
		return bal, err
	}
	rows, err := tx.Query(ctx, `
		SELECT id, remaining FROM credit.lots
		WHERE `+liveLot+` AND source = 'plan' AND NOT refunded ORDER BY id FOR UPDATE`, userID, now)
	if err != nil {
		return 0, fmt.Errorf("could not read the plan lots: %w", err)
	}
	var ids []int64
	var remains []int
	total := 0
	for rows.Next() {
		var id int64
		var remain int
		if err := rows.Scan(&id, &remain); err != nil {
			rows.Close()
			return 0, fmt.Errorf("could not read a plan lot: %w", err)
		}
		ids, remains = append(ids, id), append(remains, remain)
		total += remain
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("could not read the plan lots: %w", err)
	}
	var tier Tier
	if len(ids) > 0 {
		if tier, err = lotTier(ctx, tx, ids[len(ids)-1]); err != nil {
			return 0, err
		}
	}
	mid, err := insertMovement(ctx, tx, movement{userID: userID, kind: kind, ref: ref, amount: -total, tier: tier})
	if err != nil {
		return 0, err
	}
	for i, id := range ids {
		if remains[i] > 0 {
			if err := lotDelta(ctx, tx, mid, id, -remains[i]); err != nil {
				return 0, err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE credit.lots SET expiry_processed = true WHERE id = $1`, id); err != nil {
			return 0, fmt.Errorf("could not end the plan lot: %w", err)
		}
	}
	return bal - total, nil
}

// freshRef returns the first unused ref of kind among base, base:2, base:3 ...
// (one per expiry or re-opening of the same lot). done is true only when a
// movement under that ref already exists for another reason (never here).
func freshRef(ctx context.Context, tx pgx.Tx, userID, kind, base string) (string, bool, error) {
	ref := base
	for n := 2; n < 1000; n++ {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM credit.movements WHERE kind = $1 AND ref = $2)`,
			kind, ref).Scan(&exists); err != nil {
			return "", false, fmt.Errorf("could not check the ledger: %w", err)
		}
		if !exists {
			return ref, false, nil
		}
		ref = base + ":" + strconv.Itoa(n)
	}
	return "", false, fmt.Errorf("credit: too many %s movements for %s", kind, base)
}

// ExtendPlanLot moves the end of the user's newest plan lot to until (grace,
// P3). It is the only update of expires_at. When the expiry sweep already took
// that lot (the grace notice came late), the lot is re-opened: the swept
// remainder comes back under a plan_refill movement (ref grace:<lot id>) and
// the lot lasts until until. A lot ended on purpose (plan_expiry) is never
// re-opened. No plan lot is not an error.
func (s *PostgresStore) ExtendPlanLot(ctx context.Context, userID string, until time.Time) error {
	return s.inTx(ctx, func(tx pgx.Tx) error {
		if _, err := lockAccount(ctx, tx, userID, false); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return fmt.Errorf("could not lock the credit account: %w", err)
		}
		var id int64
		var end *time.Time
		var swept bool
		err := tx.QueryRow(ctx, `
			SELECT id, expires_at, expiry_processed FROM credit.lots
			WHERE user_id = $1::text::uuid AND source = 'plan' AND NOT refunded
			ORDER BY id DESC LIMIT 1 FOR UPDATE`, userID).Scan(&id, &end, &swept)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("could not read the plan lot: %w", err)
		}
		if end == nil || !end.Before(until) {
			return nil
		}
		if !swept {
			if _, err := tx.Exec(ctx, `UPDATE credit.lots SET expires_at = $2 WHERE id = $1`, id, until); err != nil {
				return fmt.Errorf("could not extend the plan lot: %w", err)
			}
			return nil
		}
		var amount int
		err = tx.QueryRow(ctx, `
			SELECT -dh.delta FROM credit.lot_movements dh JOIN credit.movements h ON h.id = dh.movement_id
			WHERE dh.lot_id = $1 AND h.kind = 'plan_lapse' ORDER BY h.id DESC LIMIT 1`, id).Scan(&amount)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // ended on purpose, or never swept by expiry
		}
		if err != nil {
			return fmt.Errorf("could not read the swept remainder: %w", err)
		}
		tier, err := lotTier(ctx, tx, id)
		if err != nil {
			return err
		}
		// Idempotent per expiry: the re-opening is keyed by the number of
		// expiry movements the lot has had.
		var expiries int
		if err := tx.QueryRow(ctx, `
			SELECT count(*) FROM credit.lot_movements dh JOIN credit.movements h ON h.id = dh.movement_id
			WHERE dh.lot_id = $1 AND h.kind = 'plan_lapse'`, id).Scan(&expiries); err != nil {
			return fmt.Errorf("could not count the expiries: %w", err)
		}
		ref := "grace:" + strconv.FormatInt(id, 10) + ":" + strconv.Itoa(expiries)
		if done, err := movementDone(ctx, tx, userID, kindPlanRefill, ref); err != nil || done {
			return err
		}
		mid, err := insertMovement(ctx, tx, movement{userID: userID, kind: kindPlanRefill, ref: ref, amount: amount, tier: tier})
		if err != nil {
			return err
		}
		if amount > 0 {
			if err := lotDelta(ctx, tx, mid, id, amount); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx,
			`UPDATE credit.lots SET expires_at = $2, expiry_processed = false WHERE id = $1`, id, until); err != nil {
			return fmt.Errorf("could not re-open the plan lot: %w", err)
		}
		return nil
	})
}

// ClawBackPack takes amount back after a pack refund (store_refund,
// refundRef): from that pack's lot first; the shortfall becomes debt and
// the user's other lots are not touched (P2). ErrLotNotFound when the user
// has no lot for packRef.
func (s *PostgresStore) ClawBackPack(ctx context.Context, userID, packRef, refundRef string, amount int, now time.Time) (int, error) {
	if amount <= 0 {
		return 0, fmt.Errorf("credit: clawback amount must be positive, got %d", amount)
	}
	var balance int
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		if _, err := lockAccount(ctx, tx, userID, true); err != nil {
			return fmt.Errorf("could not lock the credit account: %w", err)
		}
		bal, err := balanceOf(ctx, tx, userID, now)
		if err != nil {
			return err
		}
		balance = bal
		done, err := movementDone(ctx, tx, userID, kindStoreRefund, refundRef)
		if err != nil || done {
			return err
		}
		var lotID int64
		var remain int
		err = tx.QueryRow(ctx, `
			SELECT id, remaining FROM credit.lots
			WHERE user_id = $1::text::uuid AND source = 'pack' AND ref = $2 FOR UPDATE`,
			userID, packRef).Scan(&lotID, &remain)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrLotNotFound
		}
		if err != nil {
			return fmt.Errorf("could not read the pack lot: %w", err)
		}
		mid, err := insertMovement(ctx, tx, movement{userID: userID, kind: kindStoreRefund, ref: refundRef, amount: -amount})
		if err != nil {
			return err
		}
		take := min(remain, amount)
		if take > 0 {
			if err := lotDelta(ctx, tx, mid, lotID, -take); err != nil {
				return err
			}
		}
		if short := amount - take; short > 0 {
			if _, err := tx.Exec(ctx,
				`UPDATE credit.accounts SET debt = debt + $2, updated_at = now() WHERE user_id = $1::text::uuid`,
				userID, short); err != nil {
				return fmt.Errorf("could not record the debt: %w", err)
			}
		}
		balance = bal - amount
		return nil
	})
	return balance, err
}

// ExpireLots sweeps up to limit lots whose end passed at now: each gets an
// expiry movement (plan_lapse, campaign_expiry, admin_expiry; ref = lot id,
// amount = −remaining) and is marked done; an empty lot is only marked. Each lot
// runs in its own transaction under its owner's account lock. It returns
// the number of lots swept. Balance and spend already ignore these lots, so
// a late sweep changes no balance.
func (s *PostgresStore) ExpireLots(ctx context.Context, now time.Time, limit int) (int, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, user_id::text FROM credit.lots
		WHERE NOT expiry_processed AND expires_at IS NOT NULL AND expires_at <= $1 AND source <> 'pack'
		ORDER BY expires_at, id LIMIT $2`, now, limit)
	if err != nil {
		return 0, fmt.Errorf("could not list the expired lots: %w", err)
	}
	type due struct {
		id     int64
		userID string
	}
	var lots []due
	for rows.Next() {
		var d due
		if err := rows.Scan(&d.id, &d.userID); err != nil {
			rows.Close()
			return 0, fmt.Errorf("could not read an expired lot: %w", err)
		}
		lots = append(lots, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("could not list the expired lots: %w", err)
	}
	swept := 0
	for _, d := range lots {
		did := false
		err := s.inTx(ctx, func(tx pgx.Tx) error {
			if _, err := lockAccount(ctx, tx, d.userID, false); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return nil // deleted user: never recreate the account
				}
				return fmt.Errorf("could not lock the credit account: %w", err)
			}
			var remain int
			var source string
			var stillDue bool
			err := tx.QueryRow(ctx, `
				SELECT remaining, source, NOT expiry_processed AND expires_at IS NOT NULL AND expires_at <= $2
				FROM credit.lots WHERE id = $1 FOR UPDATE`, d.id, now).Scan(&remain, &source, &stillDue)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return fmt.Errorf("could not read the lot: %w", err)
			}
			if !stillDue {
				return nil // extended or ended meanwhile
			}
			if remain > 0 {
				kind := expiryKind[LotSource(source)]
				// A re-opened lot (grace) expires again under a new ref.
				ref, done, err := freshRef(ctx, tx, d.userID, kind, strconv.FormatInt(d.id, 10))
				if err != nil {
					return err
				}
				if !done {
					var tier Tier
					if source == string(LotPlan) {
						if tier, err = lotTier(ctx, tx, d.id); err != nil {
							return err
						}
					}
					mid, err := insertMovement(ctx, tx, movement{userID: d.userID, kind: kind, ref: ref, amount: -remain, tier: tier})
					if err != nil {
						return err
					}
					if err := lotDelta(ctx, tx, mid, d.id, -remain); err != nil {
						return err
					}
				}
			}
			if _, err := tx.Exec(ctx, `UPDATE credit.lots SET expiry_processed = true WHERE id = $1`, d.id); err != nil {
				return fmt.Errorf("could not mark the lot expired: %w", err)
			}
			did = true
			return nil
		})
		if err != nil {
			// One bad lot must not stop the sweep; it is retried next run.
			log.Printf("credits: expiring lot %d failed: %v", d.id, err)
			continue
		}
		if did {
			swept++
		}
	}
	return swept, nil
}

// Lots returns the user's live, non-empty lots in spend order.
func (s *PostgresStore) Lots(ctx context.Context, userID string, now time.Time) ([]Lot, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT source, remaining, expires_at, refunded FROM credit.lots
		WHERE `+liveLot+` AND remaining > 0 `+spendOrder, userID, now)
	if err != nil {
		return nil, fmt.Errorf("could not read the lots: %w", err)
	}
	defer rows.Close()
	var out []Lot
	for rows.Next() {
		var l Lot
		var source string
		if err := rows.Scan(&source, &l.Amount, &l.ExpiresAt, &l.Refund); err != nil {
			return nil, fmt.Errorf("could not read a lot: %w", err)
		}
		l.Source = LotSource(source)
		out = append(out, l)
	}
	return out, rows.Err()
}

// Gift returns the user's latest campaign gift lot that has not expired
// (amount = what the campaign granted, even when spent), or nil. A refund
// grace lot is never a gift.
func (s *PostgresStore) Gift(ctx context.Context, userID string, now time.Time) (*Lot, error) {
	var l Lot
	err := s.pool.QueryRow(ctx, `
		SELECT initial_amount, expires_at FROM credit.lots
		WHERE `+liveLot+` AND source = 'campaign' AND NOT refunded
		ORDER BY id DESC LIMIT 1`, userID, now).Scan(&l.Amount, &l.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("could not read the gift lot: %w", err)
	}
	l.Source = LotCampaign
	return &l, nil
}

// MovementOwner returns the user a ledger movement (kind, ref) belongs to.
// The bool is false when there is no such movement.
func (s *PostgresStore) MovementOwner(ctx context.Context, kind, ref string) (string, bool, error) {
	var owner string
	err := s.pool.QueryRow(ctx,
		`SELECT user_id::text FROM credit.movements WHERE kind = $1 AND ref = $2`, kind, ref).Scan(&owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("could not read the movement: %w", err)
	}
	return owner, true, nil
}
