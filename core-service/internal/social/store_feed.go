package social

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// FeedStore holds the queries behind the list endpoints. Each method returns
// at most limit+1 items; the extra one is the service's "there is a next
// page" signal.
type FeedStore interface {
	// ListProfilePublications lists the owner's originals or covers, newest
	// first, limited to what the viewer may see.
	ListProfilePublications(ctx context.Context, ownerID, viewerID string, covers bool, cursor *TimeCursor, limit int) ([]PublicationSummary, error)
	// FeedNew: everyone-visible, published, non-deleted; newest first.
	FeedNew(ctx context.Context, viewerID string, cursor *TimeCursor, limit int) ([]PublicationSummary, error)
	// FeedFollowing: the everyone and followers publications of the followees.
	FeedFollowing(ctx context.Context, viewerID string, cursor *TimeCursor, limit int) ([]PublicationSummary, error)
	// FeedForYou: everyone-visible publications not owned by the viewer, by
	// descending score relative to the reference time.
	FeedForYou(ctx context.Context, viewerID string, reference time.Time, cursor *ScoreCursor, limit int) ([]ScoredSummary, error)
}

// LikeStore covers the operations on social.likes. Both are safe to repeat.
type LikeStore interface {
	Like(ctx context.Context, userID, pubID string) error
	Unlike(ctx context.Context, userID, pubID string) error
}

// ScoredSummary is a feed item ordered by score; the score goes into the cursor.
type ScoredSummary struct {
	PublicationSummary
	Score float64
}

// timePage fetches a page in descending time order with the given condition
// and parameters, where $1 is the viewer. The cursor parameters are appended
// at the end.
func (s *PostgresStore) timePage(ctx context.Context, condition string, cursor *TimeCursor, limit int, args ...any) ([]PublicationSummary, error) {
	var cursorTime, cursorID any
	if cursor != nil {
		cursorTime, cursorID = cursor.T, cursor.ID
	}
	argCount := len(args)
	args = append(args, cursorTime, cursorID, limit+1)
	query := fmt.Sprintf(`SELECT %s %s
		WHERE %s
		  AND ($%d::timestamptz IS NULL OR (y.created_at, y.id) < ($%d::timestamptz, $%d::uuid))
		ORDER BY y.created_at DESC, y.id DESC
		LIMIT $%d`, summarySelect, summaryFrom, condition, argCount+1, argCount+1, argCount+2, argCount+3)
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("could not read the list: %w", err)
	}
	return scanSummaries(rows)
}

func scanSummaries(rows pgx.Rows) ([]PublicationSummary, error) {
	defer rows.Close()
	items := []PublicationSummary{}
	for rows.Next() {
		var sc summaryScanner
		if err := rows.Scan(sc.targets()...); err != nil {
			return nil, fmt.Errorf("could not read a list item: %w", err)
		}
		items = append(items, sc.summary())
	}
	return items, rows.Err()
}

// feedGate is the extra condition the three feeds apply: moderation-removed
// publications and blocked or suspended owners never appear. $1 is the viewer.
var feedGate = `y.removed_at IS NULL AND ` + relationGate("y.owner_id", "$1")

func (s *PostgresStore) ListProfilePublications(ctx context.Context, ownerID, viewerID string, covers bool, cursor *TimeCursor, limit int) ([]PublicationSummary, error) {
	condition := `y.owner_id = $2 AND (y.source_publication_id IS NOT NULL) = $3 AND ` + visibilityCondition("y", "$1", false)
	return s.timePage(ctx, condition, cursor, limit, viewerID, ownerID, covers)
}

func (s *PostgresStore) FeedNew(ctx context.Context, viewerID string, cursor *TimeCursor, limit int) ([]PublicationSummary, error) {
	condition := `y.visibility = 'public' AND y.status = 'published' AND y.deleted_at IS NULL AND ` + feedGate
	return s.timePage(ctx, condition, cursor, limit, viewerID)
}

func (s *PostgresStore) FeedFollowing(ctx context.Context, viewerID string, cursor *TimeCursor, limit int) ([]PublicationSummary, error) {
	condition := `y.visibility IN ('public', 'followers') AND y.status = 'published' AND y.deleted_at IS NULL AND ` + feedGate + `
		AND EXISTS (SELECT 1 FROM social.follows tk WHERE tk.follower_id = $1 AND tk.followed_id = y.owner_id)`
	return s.timePage(ctx, condition, cursor, limit, viewerID)
}

// scoreExpr, spec §5.1: (1 + b + 2y + 3c) / (hours + 2)^1.5. b, y and c are
// the like, comment and cover counts of the 7 days before the reference;
// hours is the time from publication to the reference. Interactions after the
// reference do not count, so the score stays fixed across pages fetched with
// the same reference.
const scoreExpr = `
	(1
	 + (SELECT count(*) FROM social.likes b
	     WHERE b.publication_id = y.id AND b.created_at > $2::timestamptz - interval '7 days' AND b.created_at <= $2::timestamptz)
	 + 2 * (SELECT count(*) FROM social.comments c
	     WHERE c.publication_id = y.id AND c.deleted_at IS NULL
	       AND c.created_at > $2::timestamptz - interval '7 days' AND c.created_at <= $2::timestamptz)
	 + 3 * (SELECT count(*) FROM social.publications cv
	     WHERE cv.source_publication_id = y.id AND cv.status = 'published' AND cv.deleted_at IS NULL
	       AND cv.created_at > $2::timestamptz - interval '7 days' AND cv.created_at <= $2::timestamptz)
	)::float8
	/ power(extract(epoch FROM ($2::timestamptz - y.created_at))::float8 / 3600.0 + 2, 1.5)`

func (s *PostgresStore) FeedForYou(ctx context.Context, viewerID string, reference time.Time, cursor *ScoreCursor, limit int) ([]ScoredSummary, error) {
	var cursorScore, cursorID any
	if cursor != nil {
		cursorScore, cursorID = cursor.Score, cursor.ID
	}
	// A publication created after the reference is excluded from this feed
	// session: its score would be undefined (negative hours) and the pages
	// would shift.
	rows, err := s.pool.Query(ctx, `
		SELECT s.* FROM (
		  SELECT `+summarySelect+`, `+scoreExpr+` AS puan, y.id AS sira_id
		  `+summaryFrom+`
		  WHERE y.visibility = 'public' AND y.status = 'published' AND y.deleted_at IS NULL
		    AND `+feedGate+`
		    AND y.owner_id <> $1 AND y.created_at <= $2::timestamptz
		) s
		WHERE ($3::float8 IS NULL OR (s.puan, s.sira_id) < ($3::float8, $4::uuid))
		ORDER BY s.puan DESC, s.sira_id DESC
		LIMIT $5`, viewerID, reference, cursorScore, cursorID, limit+1)
	if err != nil {
		return nil, fmt.Errorf("could not read the feed: %w", err)
	}
	defer rows.Close()
	items := []ScoredSummary{}
	for rows.Next() {
		var (
			sc     summaryScanner
			score  float64
			rankID string
		)
		if err := rows.Scan(append(sc.targets(), &score, &rankID)...); err != nil {
			return nil, fmt.Errorf("could not read a feed item: %w", err)
		}
		items = append(items, ScoredSummary{PublicationSummary: sc.summary(), Score: score})
	}
	return items, rows.Err()
}

func (s *PostgresStore) Like(ctx context.Context, userID, pubID string) error {
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO social.likes (user_id, publication_id) VALUES ($1, $2)
		ON CONFLICT DO NOTHING`, userID, pubID); err != nil {
		return fmt.Errorf("could not add the like: %w", err)
	}
	return nil
}

func (s *PostgresStore) Unlike(ctx context.Context, userID, pubID string) error {
	if _, err := s.pool.Exec(ctx, `
		DELETE FROM social.likes WHERE user_id = $1 AND publication_id = $2`, userID, pubID); err != nil {
		return fmt.Errorf("could not remove the like: %w", err)
	}
	return nil
}
