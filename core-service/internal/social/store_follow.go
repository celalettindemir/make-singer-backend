package social

import (
	"context"
	"fmt"
)

// FollowStore covers the operations on social.follows and suggestions (spec §4.4).
type FollowStore interface {
	// Follow and Unfollow are safe to repeat. Follow returns ErrNotFound when
	// a block exists between the two users.
	Follow(ctx context.Context, followerID, followeeID string) error
	Unfollow(ctx context.Context, followerID, followeeID string) error
	// FollowStatus returns the followee's follower count and whether the
	// follower follows them.
	FollowStatus(ctx context.Context, followerID, followeeID string) (*FollowStatus, error)
	// Suggestions returns up to limit publishers the viewer does not follow
	// (excluding themselves), ranked by the likes they received in the last
	// 30 days.
	Suggestions(ctx context.Context, viewerID string, limit int) ([]ProfileRecord, error)
}

func (s *PostgresStore) Follow(ctx context.Context, followerID, followeeID string) error {
	// The NOT EXISTS guard closes the race with a block committed after the
	// service's visibility check; a blocked pair inserts nothing.
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO social.follows (follower_id, followed_id)
		SELECT $1, $2 WHERE NOT `+blockExists("$2::uuid", "$1::uuid")+`
		ON CONFLICT DO NOTHING`, followerID, followeeID)
	if err != nil {
		return fmt.Errorf("could not add the follow: %w", err)
	}
	if tag.RowsAffected() == 0 {
		var blocked bool
		if err := s.pool.QueryRow(ctx, `SELECT `+blockExists("$2::uuid", "$1::uuid"), followerID, followeeID).Scan(&blocked); err != nil {
			return fmt.Errorf("could not check the block: %w", err)
		}
		if blocked {
			return ErrNotFound
		}
	}
	return nil
}

func (s *PostgresStore) Unfollow(ctx context.Context, followerID, followeeID string) error {
	if _, err := s.pool.Exec(ctx, `
		DELETE FROM social.follows WHERE follower_id = $1 AND followed_id = $2`,
		followerID, followeeID); err != nil {
		return fmt.Errorf("could not remove the follow: %w", err)
	}
	return nil
}

func (s *PostgresStore) FollowStatus(ctx context.Context, followerID, followeeID string) (*FollowStatus, error) {
	var status FollowStatus
	if err := s.pool.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM social.follows WHERE followed_id = $2),
		       EXISTS (SELECT 1 FROM social.follows WHERE follower_id = $1 AND followed_id = $2)`,
		followerID, followeeID).Scan(&status.Followers, &status.FollowedByMe); err != nil {
		return nil, fmt.Errorf("could not read the follow status: %w", err)
	}
	return &status, nil
}

// Suggestions: a publisher is a profile with at least one published,
// non-deleted publication with everyone or followers visibility (link
// publications do not put it in the suggestions: that would leak its
// existence). The score is the likes those publications received from others
// in the last 30 days (the owner's own likes do not count). On a tie, the
// newer latest publication wins, then the ID.
func (s *PostgresStore) Suggestions(ctx context.Context, viewerID string, limit int) ([]ProfileRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+profileColumnsP+`
		  FROM social.profiles p
		  JOIN LATERAL (
		    SELECT count(b.publication_id) AS likes, max(y.created_at) AS latest
		      FROM social.publications y
		      LEFT JOIN social.likes b
		        ON b.publication_id = y.id AND b.user_id <> y.owner_id
		       AND b.created_at > now() - interval '30 days'
		     WHERE y.owner_id = p.user_id AND y.status = 'published' AND y.deleted_at IS NULL
		       AND y.visibility IN ('public', 'followers') AND y.removed_at IS NULL
		  ) s ON s.latest IS NOT NULL
		 WHERE p.user_id <> $1
		   AND `+relationGate("p.user_id", "$1")+`
		   AND NOT EXISTS (SELECT 1 FROM social.follows t WHERE t.follower_id = $1 AND t.followed_id = p.user_id)
		 ORDER BY s.likes DESC, s.latest DESC, p.user_id
		 LIMIT $2`, viewerID, limit)
	if err != nil {
		return nil, fmt.Errorf("could not read suggestions: %w", err)
	}
	defer rows.Close()
	records := []ProfileRecord{}
	for rows.Next() {
		profile, err := scanProfile(rows)
		if err != nil {
			return nil, fmt.Errorf("could not read a suggestion: %w", err)
		}
		records = append(records, *profile)
	}
	return records, rows.Err()
}
