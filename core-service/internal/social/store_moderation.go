package social

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// ModerationStore is the write side of admin moderation. Each target action
// is one transaction: it locks the open report rows, changes the target,
// closes the rows and writes one moderation_log row.
type ModerationStore interface {
	ReportAdminStore
	// RemoveTarget marks a publication or comment removed and closes its
	// reports as removed. ErrNoOpenReports, ErrTargetDeleted.
	RemoveTarget(ctx context.Context, admin, targetType, targetID, note string) error
	// DismissTarget closes the reports as unfounded; the content stays.
	DismissTarget(ctx context.Context, admin, targetType, targetID, note string) error
	// CloseDeletedTarget closes the reports of a deleted target.
	// ErrTargetPresent when the target still exists.
	CloseDeletedTarget(ctx context.Context, admin, targetType, targetID, note string) error
	// CleanProfile empties the bio, sets the display name to the username
	// and, when newUsername is set, renames the user first (ErrUsernameTaken
	// on a collision, nothing changed). It closes the profile reports.
	CleanProfile(ctx context.Context, admin, userID string, newUsername *string, note string) error
	// Suspend and Unsuspend are idempotent: no change writes no log row.
	Suspend(ctx context.Context, admin, userID, note string) error
	Unsuspend(ctx context.Context, admin, userID, note string) error
	// UserModeration returns the user's record; a user with no Discover
	// traces gets the empty view.
	UserModeration(ctx context.Context, userID string) (*UserModeration, error)
}

var _ ModerationStore = (*PostgresStore)(nil)

const userLogLimit = 50

// closeOpenReportsLock locks the target's open report rows and returns their
// number (0 means a conflict). The lock is held until the transaction ends,
// so a concurrent action on the same group waits and then sees no open rows.
func closeOpenReportsLock(ctx context.Context, tx pgx.Tx, targetType, targetID string) (int, error) {
	rows, err := tx.Query(ctx, `
		SELECT id FROM social.reports
		 WHERE target_type = $1 AND target_id = $2::uuid AND status = 'open' FOR UPDATE`, targetType, targetID)
	if err != nil {
		return 0, fmt.Errorf("could not lock the open reports: %w", err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		n++
	}
	return n, rows.Err()
}

func closeReports(ctx context.Context, tx pgx.Tx, targetType, targetID, result, admin string) error {
	if _, err := tx.Exec(ctx, `
		UPDATE social.reports SET status = 'closed', result = $3, closed_by = $4, closed_at = now()
		 WHERE target_type = $1 AND target_id = $2::uuid AND status = 'open'`,
		targetType, targetID, result, admin); err != nil {
		return fmt.Errorf("could not close the reports: %w", err)
	}
	return nil
}

// writeLog inserts one moderation_log row. kind and targetID may be empty
// (a user-level action has no target row).
func writeLog(ctx context.Context, tx pgx.Tx, admin, action, kind, targetID, ownerID, note string) error {
	var k, t, o any
	if kind != "" {
		k, t = kind, targetID
	}
	if ownerID != "" {
		o = ownerID
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO social.moderation_log (id, admin_email, action, target_type, target_id, target_user_id, note)
		VALUES ($1, $2, $3, $4, $5::uuid, $6::uuid, $7)`,
		uuid.NewString(), admin, action, k, t, o, note); err != nil {
		return fmt.Errorf("could not write the moderation log: %w", err)
	}
	return nil
}

// lockTarget locks the target row and returns its owner and whether it is
// gone (soft-deleted, or for a profile missing).
func lockTarget(ctx context.Context, tx pgx.Tx, targetType, targetID string) (owner string, deleted bool, err error) {
	var query string
	switch targetType {
	case TargetPublication:
		query = `SELECT owner_id::text, deleted_at IS NOT NULL FROM social.publications WHERE id = $1::uuid FOR UPDATE`
	case TargetComment:
		query = `SELECT author_id::text, deleted_at IS NOT NULL FROM social.comments WHERE id = $1::uuid FOR UPDATE`
	case TargetProfile:
		query = `SELECT user_id::text, false FROM social.profiles WHERE user_id = $1::uuid FOR UPDATE`
	default:
		return "", false, ErrValidation
	}
	err = tx.QueryRow(ctx, query, targetID).Scan(&owner, &deleted)
	if errors.Is(err, pgx.ErrNoRows) {
		if targetType == TargetProfile {
			return targetID, true, nil
		}
		return "", true, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("could not read the target: %w", err)
	}
	return owner, deleted, nil
}

// targetAction is the shared body of remove, dismiss and close.
func (s *PostgresStore) targetAction(ctx context.Context, admin, targetType, targetID, note, action, result string,
	apply func(tx pgx.Tx, owner string, deleted bool) error) error {
	return s.inTx(ctx, func(tx pgx.Tx) error {
		n, err := closeOpenReportsLock(ctx, tx, targetType, targetID)
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNoOpenReports
		}
		owner, deleted, err := lockTarget(ctx, tx, targetType, targetID)
		if err != nil {
			return err
		}
		if err := apply(tx, owner, deleted); err != nil {
			return err
		}
		if err := closeReports(ctx, tx, targetType, targetID, result, admin); err != nil {
			return err
		}
		return writeLog(ctx, tx, admin, action, targetType, targetID, owner, note)
	})
}

func (s *PostgresStore) inTx(ctx context.Context, fn func(tx pgx.Tx) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("could not start the moderation transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("could not commit the moderation action: %w", err)
	}
	return nil
}

func (s *PostgresStore) RemoveTarget(ctx context.Context, admin, targetType, targetID, note string) error {
	if targetType != TargetPublication && targetType != TargetComment {
		return ErrValidation
	}
	return s.targetAction(ctx, admin, targetType, targetID, note, ModerationRemove, ReportResultRemoved,
		func(tx pgx.Tx, _ string, deleted bool) error {
			if deleted {
				return ErrTargetDeleted
			}
			table := "social.publications"
			if targetType == TargetComment {
				table = "social.comments"
			}
			if _, err := tx.Exec(ctx, `UPDATE `+table+` SET removed_at = COALESCE(removed_at, now()) WHERE id = $1::uuid`, targetID); err != nil {
				return fmt.Errorf("could not mark the target removed: %w", err)
			}
			return nil
		})
}

func (s *PostgresStore) DismissTarget(ctx context.Context, admin, targetType, targetID, note string) error {
	return s.targetAction(ctx, admin, targetType, targetID, note, ModerationDismissed, ReportResultDismissed,
		func(pgx.Tx, string, bool) error { return nil })
}

func (s *PostgresStore) CloseDeletedTarget(ctx context.Context, admin, targetType, targetID, note string) error {
	return s.targetAction(ctx, admin, targetType, targetID, note, ModerationClose, ReportResultTargetDeleted,
		func(_ pgx.Tx, _ string, deleted bool) error {
			if !deleted {
				return ErrTargetPresent
			}
			return nil
		})
}

func (s *PostgresStore) CleanProfile(ctx context.Context, admin, userID string, newUsername *string, note string) error {
	return s.inTx(ctx, func(tx pgx.Tx) error {
		n, err := closeOpenReportsLock(ctx, tx, TargetProfile, userID)
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNoOpenReports
		}
		if _, deleted, err := lockTarget(ctx, tx, TargetProfile, userID); err != nil {
			return err
		} else if deleted {
			return ErrTargetDeleted
		}
		if newUsername != nil {
			if _, err := tx.Exec(ctx, `UPDATE social.profiles SET username = $2 WHERE user_id = $1::uuid`, userID, *newUsername); err != nil {
				if _, ok := uniqueViolation(err); ok {
					return ErrUsernameTaken
				}
				return fmt.Errorf("could not reset the username: %w", err)
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE social.profiles SET bio = '', display_name = username WHERE user_id = $1::uuid`, userID); err != nil {
			return fmt.Errorf("could not clean the profile: %w", err)
		}
		if err := closeReports(ctx, tx, TargetProfile, userID, ReportResultRemoved, admin); err != nil {
			return err
		}
		if err := writeLog(ctx, tx, admin, ModerationCleanProfile, TargetProfile, userID, userID, note); err != nil {
			return err
		}
		if newUsername != nil {
			return writeLog(ctx, tx, admin, ModerationResetUsername, TargetProfile, userID, userID, note)
		}
		return nil
	})
}

func (s *PostgresStore) Suspend(ctx context.Context, admin, userID, note string) error {
	return s.inTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			INSERT INTO social.suspensions (user_id, admin_email, reason) VALUES ($1::uuid, $2, $3)
			ON CONFLICT (user_id) DO NOTHING`, userID, admin, note)
		if err != nil {
			return fmt.Errorf("could not suspend the user: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return nil
		}
		return writeLog(ctx, tx, admin, ModerationSuspend, "", "", userID, note)
	})
}

func (s *PostgresStore) Unsuspend(ctx context.Context, admin, userID, note string) error {
	return s.inTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM social.suspensions WHERE user_id = $1::uuid`, userID)
		if err != nil {
			return fmt.Errorf("could not lift the suspension: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return nil
		}
		return writeLog(ctx, tx, admin, ModerationUnsuspend, "", "", userID, note)
	})
}

func (s *PostgresStore) UserModeration(ctx context.Context, userID string) (*UserModeration, error) {
	um := &UserModeration{Log: []ModerationLogEntry{}}
	var suspended bool
	var err error
	if suspended, um.ReportsReceived, um.Removals, err = s.moderationCounts(ctx, userID); err != nil {
		return nil, err
	}
	if suspended {
		var sp Suspension
		if err := s.pool.QueryRow(ctx,
			`SELECT started_at, COALESCE(admin_email, ''), reason FROM social.suspensions WHERE user_id = $1`, userID).
			Scan(&sp.Since, &sp.By, &sp.Note); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("could not read the suspension: %w", err)
		} else if err == nil {
			um.Suspended = &sp
		}
	}
	var p ReportedProfile
	switch err := s.pool.QueryRow(ctx,
		`SELECT username, display_name, bio FROM social.profiles WHERE user_id = $1`, userID).
		Scan(&p.Username, &p.DisplayName, &p.Bio); {
	case err == nil:
		um.Profile = &p
	case !errors.Is(err, pgx.ErrNoRows):
		return nil, fmt.Errorf("could not read the profile: %w", err)
	}
	rows, err := s.pool.Query(ctx, `
		SELECT action, admin_email, note, target_type, target_id::text, created_at
		  FROM social.moderation_log
		 WHERE target_user_id = $1 AND created_at > now() - interval '1 year'
		 ORDER BY created_at DESC, id LIMIT $2`, userID, userLogLimit)
	if err != nil {
		return nil, fmt.Errorf("could not read the moderation log: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var e ModerationLogEntry
		if err := rows.Scan(&e.Action, &e.By, &e.Note, &e.TargetType, &e.TargetID, &e.CreatedAt); err != nil {
			return nil, fmt.Errorf("could not read a moderation record: %w", err)
		}
		um.Log = append(um.Log, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return um, nil
}

// TaskTypeModerationSweep is the hourly sweep that deletes the files of
// publications removed long ago and purges old moderation log rows.
const TaskTypeModerationSweep = "social:sweep-moderation"

// ModerationSweepStore holds the operations used by the moderation sweep.
type ModerationSweepStore interface {
	// RemovedPublicationsDue returns up to limit publications removed more
	// than olderThan ago whose files are not cleaned yet, oldest first.
	RemovedPublicationsDue(ctx context.Context, olderThan time.Duration, limit int) ([]string, error)
	// MarkFilesCleaned records that the publication's files are deleted.
	MarkFilesCleaned(ctx context.Context, id string) error
	// PurgeModerationLog deletes log rows older than olderThan.
	PurgeModerationLog(ctx context.Context, olderThan time.Duration) (int64, error)
}

var _ ModerationSweepStore = (*PostgresStore)(nil)

func (s *PostgresStore) RemovedPublicationsDue(ctx context.Context, olderThan time.Duration, limit int) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id::text FROM social.publications
		 WHERE removed_at IS NOT NULL AND NOT files_cleaned
		   AND removed_at < now() - $1::interval
		 ORDER BY removed_at, id LIMIT $2`, olderThan, limit)
	if err != nil {
		return nil, fmt.Errorf("could not list removed publications due: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("could not read a removed publication: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *PostgresStore) MarkFilesCleaned(ctx context.Context, id string) error {
	if _, err := s.pool.Exec(ctx, `UPDATE social.publications SET files_cleaned = true WHERE id = $1::uuid`, id); err != nil {
		return fmt.Errorf("could not mark the files cleaned: %w", err)
	}
	return nil
}

func (s *PostgresStore) PurgeModerationLog(ctx context.Context, olderThan time.Duration) (int64, error) {
	res, err := s.pool.Exec(ctx, `DELETE FROM social.moderation_log WHERE created_at < now() - $1::interval`, olderThan)
	if err != nil {
		return 0, fmt.Errorf("could not purge the moderation log: %w", err)
	}
	return res.RowsAffected(), nil
}
