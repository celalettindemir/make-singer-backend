package social

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// ModerationStateStore covers the per-user moderation state the mobile
// endpoints read: suspension (sosyal.askiya_alma) and the accepted terms
// version (sosyal.kosul_onayi).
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
		`SELECT EXISTS (SELECT 1 FROM sosyal.askiya_alma WHERE kullanici_id = $1)`, userID).Scan(&suspended); err != nil {
		return false, fmt.Errorf("could not read the suspension: %w", err)
	}
	return suspended, nil
}

func (s *PostgresStore) AcceptedTermsVersion(ctx context.Context, userID string) (*string, error) {
	var version string
	err := s.pool.QueryRow(ctx, `SELECT surum FROM sosyal.kosul_onayi WHERE kullanici_id = $1`, userID).Scan(&version)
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
		INSERT INTO sosyal.kosul_onayi (kullanici_id, surum) VALUES ($1, $2)
		ON CONFLICT (kullanici_id) DO UPDATE SET surum = EXCLUDED.surum, onay_zamani = now()`,
		userID, version); err != nil {
		return fmt.Errorf("could not record the terms acceptance: %w", err)
	}
	return nil
}
