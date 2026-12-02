package social

import (
	"context"
	"fmt"
)

// ListPublicationIDs returns ALL of the user's publication IDs (soft-deleted
// ones included). Account deletion clears the social/{id}/ prefix for each of
// them; the rows are deleted only once the R2 cleanup succeeded, so the
// delayed retry can find the same IDs again.
func (s *PostgresStore) ListPublicationIDs(ctx context.Context, userID string) ([]string, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT id::text FROM social.publications WHERE owner_id = $1 ORDER BY created_at`, userID)
	if err != nil {
		return nil, fmt.Errorf("could not list publications: %w", err)
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("could not read the publication ID: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// deleteCommentReportsSQL deletes the reports (filed by others) on the
// user's comments. target_id is polymorphic, so there is no cascade; this
// must run BEFORE the comments are deleted.
const deleteCommentReportsSQL = `DELETE FROM social.reports
	WHERE target_type = 'comment' AND target_id IN (SELECT id FROM social.comments WHERE author_id = $1)`

// traceDeleteQueries delete all of the user's records except publications.
var traceDeleteQueries = []string{
	deleteCommentReportsSQL,
	// 'profile' reports have no publication to cascade from.
	`DELETE FROM social.reports WHERE target_type = 'profile' AND target_id = $1`,
	`DELETE FROM social.blocks WHERE blocker_id = $1 OR blocked_id = $1`,
	`DELETE FROM social.suspensions WHERE user_id = $1`,
	`DELETE FROM social.terms_acceptances WHERE user_id = $1`,
	// The moderation log stays (retention is separate); it only loses the person.
	`UPDATE social.moderation_log SET target_user_id = NULL WHERE target_user_id = $1`,
	// Profile actions log the user id as the target id as well.
	`UPDATE social.moderation_log SET target_id = NULL WHERE target_type = 'profile' AND target_id = $1`,
	`DELETE FROM social.likes WHERE user_id = $1`,
	`DELETE FROM social.comments WHERE author_id = $1`,
	`DELETE FROM social.follows WHERE follower_id = $1 OR followed_id = $1`,
	`DELETE FROM social.reports WHERE reporter_id = $1`,
	`DELETE FROM social.profiles WHERE user_id = $1`,
}

// DeleteUserTraces deletes the user's records OTHER than publications in a
// single transaction: reports on their comments, likes, comments, follows
// (both directions), reports they filed, and the profile. Read paths are
// tied to the profile, so the publications become invisible at once too; the
// publication rows stay until the R2 cleanup is done so the delayed retry can
// list the IDs again.
func (s *PostgresStore) DeleteUserTraces(ctx context.Context, userID string) error {
	return s.deleteInTx(ctx, userID, traceDeleteQueries)
}

// DeleteUserData deletes the user's social records in a single transaction:
// the traces (same as DeleteUserTraces) and the publications (with their
// likes, comments and reports by cascade). Other users' covers stay; their
// source shows as deleted.
func (s *PostgresStore) DeleteUserData(ctx context.Context, userID string) error {
	queries := append(append([]string{}, traceDeleteQueries...), `DELETE FROM social.publications WHERE owner_id = $1`)
	return s.deleteInTx(ctx, userID, queries)
}

func (s *PostgresStore) deleteInTx(ctx context.Context, userID string, queries []string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("could not start the social delete transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, query := range queries {
		if _, err := tx.Exec(ctx, query, userID); err != nil {
			return fmt.Errorf("could not delete social data: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("could not commit the social delete: %w", err)
	}
	return nil
}
