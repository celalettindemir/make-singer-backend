package social

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ProfileStore covers the operations on social.profiles.
type ProfileStore interface {
	// GetProfile returns the user's profile, or ErrNoProfile if there is none.
	GetProfile(ctx context.Context, userID string) (*ProfileRecord, error)
	// GetProfileByUsername returns the profile with that username, or ErrNotFound.
	GetProfileByUsername(ctx context.Context, username string) (*ProfileRecord, error)
	// GetVisibleProfileByUsername is GetProfileByUsername behind the relation
	// gate: a block in either direction or a suspended owner is ErrNotFound,
	// unless the viewer is the owner.
	GetVisibleProfileByUsername(ctx context.Context, username, viewerID string) (*ProfileRecord, error)
	// GetVisibleProfile is GetProfile by user ID behind the same relation
	// gate; no profile or a gated one is ErrNotFound.
	GetVisibleProfile(ctx context.Context, userID, viewerID string) (*ProfileRecord, error)
	// UpsertProfile creates or updates the profile. If another user owns the
	// username, it returns ErrUsernameTaken.
	UpsertProfile(ctx context.Context, profile ProfileRecord) (*ProfileRecord, error)
	// UsernameOwners returns the taken usernames among the given ones as a
	// username -> user ID map.
	UsernameOwners(ctx context.Context, usernames []string) (map[string]string, error)
	// ProfileCounts returns the owner's counters as seen by the viewer.
	ProfileCounts(ctx context.Context, ownerID, viewerID string) (*ProfileCounts, error)
}

// Store is the full set of persistent operations of the social module.
type Store interface {
	ProfileStore
	PublicationStore
	PreparationStore
	FeedStore
	LikeStore
	FollowStore
	BlockStore
	ModerationStateStore
	CommentStore
	ReportStore
	CoverStore
	PreviewStore
}

// PostgresStore is the Postgres implementation of Store. IDs arrive already
// validated as UUIDs at the call site (the service uses parseID).
type PostgresStore struct {
	pool *pgxpool.Pool
}

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool}
}

var _ Store = (*PostgresStore)(nil)

// uniqueViolation returns the constraint name if err is a UNIQUE violation.
func uniqueViolation(err error) (string, bool) {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return pgErr.ConstraintName, true
	}
	return "", false
}

const profileColumns = `user_id::text, username, display_name, bio, created_at`

// profileColumnsP is profileColumns with the "p" table alias.
const profileColumnsP = `p.user_id::text, p.username, p.display_name, p.bio, p.created_at`

func scanProfile(row pgx.Row) (*ProfileRecord, error) {
	var profile ProfileRecord
	if err := row.Scan(&profile.UserID, &profile.Username, &profile.DisplayName, &profile.Bio, &profile.CreatedAt); err != nil {
		return nil, err
	}
	return &profile, nil
}

func (s *PostgresStore) GetProfile(ctx context.Context, userID string) (*ProfileRecord, error) {
	profile, err := scanProfile(s.pool.QueryRow(ctx,
		`SELECT `+profileColumns+` FROM social.profiles WHERE user_id = $1`, userID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNoProfile
	}
	if err != nil {
		return nil, fmt.Errorf("could not read the profile: %w", err)
	}
	return profile, nil
}

func (s *PostgresStore) GetProfileByUsername(ctx context.Context, username string) (*ProfileRecord, error) {
	profile, err := scanProfile(s.pool.QueryRow(ctx,
		`SELECT `+profileColumns+` FROM social.profiles WHERE username = $1`, username))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("could not read the profile: %w", err)
	}
	return profile, nil
}

func (s *PostgresStore) GetVisibleProfileByUsername(ctx context.Context, username, viewerID string) (*ProfileRecord, error) {
	profile, err := scanProfile(s.pool.QueryRow(ctx,
		`SELECT `+profileColumns+` FROM social.profiles p
		  WHERE p.username = $1 AND `+relationGate("p.user_id", "$2"), username, viewerID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("could not read the profile: %w", err)
	}
	return profile, nil
}

func (s *PostgresStore) GetVisibleProfile(ctx context.Context, userID, viewerID string) (*ProfileRecord, error) {
	profile, err := scanProfile(s.pool.QueryRow(ctx,
		`SELECT `+profileColumns+` FROM social.profiles p
		  WHERE p.user_id = $1 AND `+relationGate("p.user_id", "$2"), userID, viewerID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("could not read the profile: %w", err)
	}
	return profile, nil
}

func (s *PostgresStore) UpsertProfile(ctx context.Context, profile ProfileRecord) (*ProfileRecord, error) {
	saved, err := scanProfile(s.pool.QueryRow(ctx, `
		INSERT INTO social.profiles (user_id, username, display_name, bio)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (user_id) DO UPDATE
		   SET username = EXCLUDED.username,
		       display_name    = EXCLUDED.display_name,
		       bio           = EXCLUDED.bio
		RETURNING `+profileColumns,
		profile.UserID, profile.Username, profile.DisplayName, profile.Bio))
	if _, ok := uniqueViolation(err); ok {
		return nil, ErrUsernameTaken
	}
	if err != nil {
		return nil, fmt.Errorf("could not save the profile: %w", err)
	}
	return saved, nil
}

func (s *PostgresStore) UsernameOwners(ctx context.Context, usernames []string) (map[string]string, error) {
	owners := make(map[string]string, len(usernames))
	if len(usernames) == 0 {
		return owners, nil
	}
	rows, err := s.pool.Query(ctx,
		`SELECT username, user_id::text FROM social.profiles WHERE username = ANY($1)`, usernames)
	if err != nil {
		return nil, fmt.Errorf("could not read usernames: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var username, owner string
		if err := rows.Scan(&username, &owner); err != nil {
			return nil, fmt.Errorf("could not read a username: %w", err)
		}
		owners[username] = owner
	}
	return owners, rows.Err()
}

func (s *PostgresStore) ProfileCounts(ctx context.Context, ownerID, viewerID string) (*ProfileCounts, error) {
	visible := visibilityCondition("y", "$2", false)
	var counts ProfileCounts
	err := s.pool.QueryRow(ctx, `
		SELECT
		  (SELECT count(*) FROM social.publications y
		    WHERE y.owner_id = $1 AND y.source_publication_id IS NULL AND y.status = 'published' AND `+visible+`),
		  (SELECT count(*) FROM social.publications y
		    WHERE y.owner_id = $1 AND y.source_publication_id IS NOT NULL AND y.status = 'published' AND `+visible+`),
		  (SELECT count(*) FROM social.follows WHERE followed_id = $1),
		  (SELECT count(*) FROM social.follows WHERE follower_id = $1),
		  EXISTS (SELECT 1 FROM social.follows WHERE follower_id = $2 AND followed_id = $1)`,
		ownerID, viewerID,
	).Scan(&counts.Stats.Songs, &counts.Stats.Covers, &counts.Stats.Followers, &counts.Stats.Following, &counts.FollowedByMe)
	if err != nil {
		return nil, fmt.Errorf("could not read profile counters: %w", err)
	}
	return &counts, nil
}
