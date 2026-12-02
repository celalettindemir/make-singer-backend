package social

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// CommentStore covers the operations on social.comments (spec §4.5).
type CommentStore interface {
	// InsertComment writes the comment and returns it with the author's summary.
	InsertComment(ctx context.Context, input CommentInsert) (*Comment, error)
	// ListComments returns up to limit+1 of the publication's non-deleted
	// comments in contract order. CanDelete depends on the viewer (the author
	// or the publication owner).
	ListComments(ctx context.Context, pubID, viewerID string, cursor *CommentCursor, limit int) ([]Comment, error)
	// GetComment returns the comment for the delete or report decision, with the
	// viewer-relative block and suspension flags, or ErrNotFound.
	GetComment(ctx context.Context, id, viewerID string) (*CommentRecord, error)
	// DeleteComment soft-deletes. If missing or already deleted, ErrNotFound.
	DeleteComment(ctx context.Context, id string) error
}

// commentColumns are the columns of Comment: c is the comment, p the author's profile.
const commentColumns = `c.id::text, c.text, c.time_ms, c.created_at, c.author_id::text, p.username, p.display_name`

func scanComment(row pgx.Row, extra ...any) (*Comment, error) {
	var (
		comment  Comment
		authorID string
	)
	dests := append([]any{&comment.ID, &comment.Text, &comment.TimeMs, &comment.CreatedAt, &authorID,
		&comment.Author.Username, &comment.Author.DisplayName}, extra...)
	if err := row.Scan(dests...); err != nil {
		return nil, err
	}
	comment.Author.AvatarColor = AvatarColor(authorID)
	comment.CreatedAt = comment.CreatedAt.UTC()
	return &comment, nil
}

func (s *PostgresStore) InsertComment(ctx context.Context, input CommentInsert) (*Comment, error) {
	comment, err := scanComment(s.pool.QueryRow(ctx, `
		WITH c AS (
		  INSERT INTO social.comments (id, publication_id, author_id, text, time_ms)
		  VALUES ($1, $2, $3, $4, $5)
		  RETURNING *
		)
		SELECT `+commentColumns+` FROM c JOIN social.profiles p ON p.user_id = c.author_id`,
		input.ID, input.PublicationID, input.AuthorID, input.Text, input.TimeMs))
	if err != nil {
		return nil, fmt.Errorf("could not add the comment: %w", err)
	}
	return comment, nil
}

// ListComments orders two groups in a single query: comments with time_ms
// first (time_ms, created_at, id ascending), then the untimed ones
// (created_at, id descending). If the cursor group is 0, the remaining timed
// comments and all untimed ones follow; if it is 1, only the remaining
// untimed ones do.
func (s *PostgresStore) ListComments(ctx context.Context, pubID, viewerID string, cursor *CommentCursor, limit int) ([]Comment, error) {
	var group, timeMs, createdAt, id any
	if cursor != nil {
		group, createdAt, id = cursor.Group, cursor.T, cursor.ID
		if cursor.TimeMs != nil {
			timeMs = *cursor.TimeMs
		}
	}
	rows, err := s.pool.Query(ctx, `
		SELECT `+commentColumns+`, (c.author_id = $2 OR y.owner_id = $2), c.removed_at IS NOT NULL
		  FROM social.comments c
		  JOIN social.publications y ON y.id = c.publication_id
		  JOIN social.profiles p ON p.user_id = c.author_id
		 WHERE c.publication_id = $1 AND c.deleted_at IS NULL
		   AND `+relationGate("c.author_id", "$2")+` AND (c.removed_at IS NULL OR c.author_id = $2)
		   AND ($3::int IS NULL
		        OR ($3::int = 0 AND (c.time_ms IS NULL
		            OR (c.time_ms, c.created_at, c.id) > ($4::int, $5::timestamptz, $6::uuid)))
		        OR ($3::int = 1 AND c.time_ms IS NULL
		            AND (c.created_at, c.id) < ($5::timestamptz, $6::uuid)))
		 ORDER BY (c.time_ms IS NULL), c.time_ms,
		          CASE WHEN c.time_ms IS NULL THEN c.created_at END DESC,
		          CASE WHEN c.time_ms IS NULL THEN c.id END DESC,
		          c.created_at, c.id
		 LIMIT $7`, pubID, viewerID, group, timeMs, createdAt, id, limit+1)
	if err != nil {
		return nil, fmt.Errorf("could not read comments: %w", err)
	}
	defer rows.Close()
	comments := []Comment{}
	for rows.Next() {
		var canDelete, removed bool
		comment, err := scanComment(rows, &canDelete, &removed)
		if err != nil {
			return nil, fmt.Errorf("could not read the comment: %w", err)
		}
		comment.CanDelete = canDelete
		if removed {
			// Only the author reaches here; the text is not returned.
			comment.Removed, comment.Text = true, ""
		}
		comments = append(comments, *comment)
	}
	return comments, rows.Err()
}

func (s *PostgresStore) GetComment(ctx context.Context, id, viewerID string) (*CommentRecord, error) {
	var record CommentRecord
	err := s.pool.QueryRow(ctx, `
		SELECT c.id::text, c.publication_id::text, c.author_id::text, y.owner_id::text, c.deleted_at IS NOT NULL,
		       c.removed_at IS NOT NULL, `+blockExists("c.author_id", "$2")+`,
		       (c.author_id <> $2 AND `+suspendedExists("c.author_id")+`)
		  FROM social.comments c JOIN social.publications y ON y.id = c.publication_id
		 WHERE c.id = $1`, id, viewerID).Scan(&record.ID, &record.PublicationID, &record.AuthorID, &record.PublicationOwnerID,
		&record.Deleted, &record.Removed, &record.AuthorBlocked, &record.AuthorSuspended)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("could not read the comment: %w", err)
	}
	return &record, nil
}

func (s *PostgresStore) DeleteComment(ctx context.Context, id string) error {
	result, err := s.pool.Exec(ctx,
		`UPDATE social.comments SET deleted_at = now() WHERE id = $1 AND deleted_at IS NULL`, id)
	if err != nil {
		return fmt.Errorf("could not delete the comment: %w", err)
	}
	if result.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
