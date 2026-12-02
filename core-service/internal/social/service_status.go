package social

import (
	"context"

	"github.com/makeasinger/api/internal/i18n"
)

// SocialStatus is the GET /status body: the caller's Discover standing.
type SocialStatus struct {
	Suspended     bool    `json:"suspended"`
	AcceptedTerms *string `json:"acceptedTermsVersion"`
	CurrentTerms  string  `json:"currentTermsVersion"`
}

// requireActive is the gate of every Discover write: a suspended user gets
// ErrSuspended. It must run before any profile or input check, so a
// suspended user without a profile cannot create one either.
func (s *Service) requireActive(ctx context.Context, userID string) error {
	suspended, err := s.store.IsSuspended(ctx, userID)
	if err != nil {
		return err
	}
	if suspended {
		return ErrSuspended
	}
	return nil
}

// Status is GET /status. It needs no profile.
func (s *Service) Status(ctx context.Context, userID string) (*SocialStatus, error) {
	id, err := parseUserID(userID)
	if err != nil {
		return nil, err
	}
	suspended, err := s.store.IsSuspended(ctx, id)
	if err != nil {
		return nil, err
	}
	accepted, err := s.store.AcceptedTermsVersion(ctx, id)
	if err != nil {
		return nil, err
	}
	return &SocialStatus{Suspended: suspended, AcceptedTerms: accepted, CurrentTerms: TermsVersion}, nil
}

// AcceptTerms is POST /terms-acceptance. Only the current version is accepted.
// Suspended users may accept; it needs no profile. Repeating is safe.
func (s *Service) AcceptTerms(ctx context.Context, userID, version string) error {
	id, err := parseUserID(userID)
	if err != nil {
		return err
	}
	if version != TermsVersion {
		return invalid(i18n.KeyTermsVersionInvalid)
	}
	return s.store.AcceptTerms(ctx, id, version)
}
