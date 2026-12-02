package social

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// ModerationStateStore covers the per-user moderation state the mobile
// endpoints read: suspension (social.suspensions) and the accepted terms
// version (social.terms_acceptances).
type ModerationStateStore interface {
	// IsSuspended reports whether the user is suspended from Discover.
	IsSuspended(ctx context.Context, userID string) (bool, error)
	// AcceptedTermsVersion returns the version the user accepted, or nil.
	AcceptedTermsVersion(ctx context.Context, userID string) (*string, error)
	// AcceptTerms records the acceptance; the user has one row, a new
	// acceptance replaces it.
	AcceptTerms(ctx context.Context, userID, version string) error
}

func (s *PostgresStore) IsSuspended(ctx context.Context, userID string) (bool, error) {
	var suspended bool
	if err := s.pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM social.suspensions WHERE user_id = $1)`, userID).Scan(&suspended); err != nil {
		return false, fmt.Errorf("could not read the suspension: %w", err)
	}
	return suspended, nil
}

func (s *PostgresStore) AcceptedTermsVersion(ctx context.Context, userID string) (*string, error) {
	var version string
	err := s.pool.QueryRow(ctx, `SELECT version FROM social.terms_acceptances WHERE user_id = $1`, userID).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("could not read the terms acceptance: %w", err)
	}
	return &version, nil
}

func (s *PostgresStore) AcceptTerms(ctx context.Context, userID, version string) error {
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO social.terms_acceptances (user_id, version) VALUES ($1, $2)
		ON CONFLICT (user_id) DO UPDATE SET version = EXCLUDED.version, accepted_at = now()`,
		userID, version); err != nil {
		return fmt.Errorf("could not record the terms acceptance: %w", err)
	}
	return nil
}
