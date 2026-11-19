package social

import (
	"context"
	"fmt"
	"time"
)

// maxBlocks is the most people one user can block (R-BLK-02).
const maxBlocks = 1000

// BlockedProfile is one item of GET /engellenenler: the profile summary plus
// the time of the block.
type BlockedProfile struct {
	ProfileSummary
	BlockedAt time.Time `json:"engellemeZamani"`
	userID    string    // the cursor tiebreaker; not on the wire
}

// BlockStore covers the operations on sosyal.engel.
type BlockStore interface {
	// Block adds the block and deletes the follows in both directions in one
	// transaction. Repeating is safe. A new block beyond maxBlocks is
	// ErrBlockLimit.
	Block(ctx context.Context, blockerID, blockedID string) error
	// Unblock removes the block; it does not restore follows. Safe to repeat.
	Unblock(ctx context.Context, blockerID, blockedID string) error
	// ListBlocked returns up to limit blocked profiles (callers pass page+1),
	// newest block first. People without a profile (deleted) are skipped.
	ListBlocked(ctx context.Context, blockerID string, cursor *TimeCursor, limit int) ([]BlockedProfile, error)
}

func (s *PostgresStore) Block(ctx context.Context, blockerID, blockedID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("could not start the block transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Serialize one user's concurrent blocks so the count check is exact.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1::text))`, blockerID); err != nil {
		return fmt.Errorf("could not lock the blocker: %w", err)
	}
	var exists bool
	var count int
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM sosyal.engel WHERE engelleyen_id = $1 AND engellenen_id = $2),
		       (SELECT count(*) FROM sosyal.engel WHERE engelleyen_id = $1)`,
		blockerID, blockedID).Scan(&exists, &count); err != nil {
		return fmt.Errorf("could not count the blocks: %w", err)
	}
	if !exists {
		if count >= maxBlocks {
			return ErrBlockLimit
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO sosyal.engel (engelleyen_id, engellenen_id) VALUES ($1, $2)
			ON CONFLICT DO NOTHING`, blockerID, blockedID); err != nil {
			return fmt.Errorf("could not add the block: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM sosyal.takip
		 WHERE (takipci_id = $1 AND takip_edilen_id = $2) OR (takipci_id = $2 AND takip_edilen_id = $1)`,
		blockerID, blockedID); err != nil {
		return fmt.Errorf("could not remove the follows: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("could not commit the block: %w", err)
	}
	return nil
}

func (s *PostgresStore) Unblock(ctx context.Context, blockerID, blockedID string) error {
	if _, err := s.pool.Exec(ctx, `
		DELETE FROM sosyal.engel WHERE engelleyen_id = $1 AND engellenen_id = $2`,
		blockerID, blockedID); err != nil {
		return fmt.Errorf("could not remove the block: %w", err)
	}
	return nil
}

func (s *PostgresStore) ListBlocked(ctx context.Context, blockerID string, cursor *TimeCursor, limit int) ([]BlockedProfile, error) {
	args := []any{blockerID, limit}
	where := ""
	if cursor != nil {
		where = ` AND (e.olusturma < $3 OR (e.olusturma = $3 AND e.engellenen_id > $4))`
		args = append(args, cursor.T, cursor.ID)
	}
	rows, err := s.pool.Query(ctx, `
		SELECT p.kullanici_id::text, p.kullanici_adi, p.gorunen_ad, e.olusturma
		  FROM sosyal.engel e
		  JOIN sosyal.profil p ON p.kullanici_id = e.engellenen_id
		 WHERE e.engelleyen_id = $1`+where+`
		 ORDER BY e.olusturma DESC, e.engellenen_id
		 LIMIT $2`, args...)
	if err != nil {
		return nil, fmt.Errorf("could not list the blocks: %w", err)
	}
	defer rows.Close()
	items := []BlockedProfile{}
	for rows.Next() {
		var item BlockedProfile
		var id string
		if err := rows.Scan(&id, &item.Username, &item.DisplayName, &item.BlockedAt); err != nil {
			return nil, fmt.Errorf("could not read a block: %w", err)
		}
		item.AvatarColor, item.userID = AvatarColor(id), id
		items = append(items, item)
	}
	return items, rows.Err()
}
