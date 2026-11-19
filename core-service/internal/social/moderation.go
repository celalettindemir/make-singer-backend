package social

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/makeasinger/api/internal/client"
	"github.com/makeasinger/api/internal/config"
)

const (
	maxModerationNoteLen = 500
	reportPageSize       = 30
	closedWindow         = 30 * 24 * time.Hour
	auditURLTTL          = time.Hour
	usernameResetTries   = 5
)

// Moderation is the admin moderation service: report actions, profile
// cleaning, suspension and the user record.
type Moderation struct {
	store   ModerationStore
	storage client.StorageClient
	r2      *config.R2Config
	now     func() time.Time
	// randHex returns the 6 lowercase hex characters of a reset username.
	randHex func() string
}

func NewModeration(store ModerationStore, storage client.StorageClient, r2 *config.R2Config) *Moderation {
	return &Moderation{store: store, storage: storage, r2: r2, now: time.Now, randHex: randomHex6}
}

func randomHex6() string {
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func checkNote(note string) error {
	if utf8.RuneCountInString(note) > maxModerationNoteLen {
		return fmt.Errorf("%w: note too long", ErrValidation)
	}
	return nil
}

func checkTarget(targetType, targetID string) (string, error) {
	switch targetType {
	case TargetPublication, TargetComment, TargetProfile:
	default:
		return "", fmt.Errorf("%w: unknown target type", ErrValidation)
	}
	id, ok := parseID(targetID)
	if !ok {
		return "", ErrNotFound
	}
	return id, nil
}

func (m *Moderation) RemoveTarget(ctx context.Context, admin, targetType, targetID, note string) error {
	if targetType == TargetProfile {
		return fmt.Errorf("%w: a profile is cleaned, not removed", ErrValidation)
	}
	id, err := checkTarget(targetType, targetID)
	if err != nil {
		return err
	}
	if err := checkNote(note); err != nil {
		return err
	}
	return m.store.RemoveTarget(ctx, admin, targetType, id, note)
}

func (m *Moderation) Dismiss(ctx context.Context, admin, targetType, targetID, note string) error {
	id, err := checkTarget(targetType, targetID)
	if err != nil {
		return err
	}
	if err := checkNote(note); err != nil {
		return err
	}
	return m.store.DismissTarget(ctx, admin, targetType, id, note)
}

func (m *Moderation) CloseDeletedTarget(ctx context.Context, admin, targetType, targetID, note string) error {
	id, err := checkTarget(targetType, targetID)
	if err != nil {
		return err
	}
	if err := checkNote(note); err != nil {
		return err
	}
	return m.store.CloseDeletedTarget(ctx, admin, targetType, id, note)
}

func (m *Moderation) CleanProfile(ctx context.Context, admin, userID string, resetUsername bool, note string) error {
	id, ok := parseID(userID)
	if !ok {
		return ErrNotFound
	}
	if err := checkNote(note); err != nil {
		return err
	}
	if !resetUsername {
		return m.store.CleanProfile(ctx, admin, id, nil, note)
	}
	for i := 0; i < usernameResetTries; i++ {
		name := "kullanici_" + m.randHex()
		err := m.store.CleanProfile(ctx, admin, id, &name, note)
		if !errors.Is(err, ErrUsernameTaken) {
			return err
		}
	}
	return fmt.Errorf("could not find a free reset username after %d tries", usernameResetTries)
}

func (m *Moderation) Suspend(ctx context.Context, admin, userID, note string) error {
	id, ok := parseID(userID)
	if !ok {
		return ErrNotFound
	}
	if err := checkNote(note); err != nil {
		return err
	}
	return m.store.Suspend(ctx, admin, id, note)
}

func (m *Moderation) Unsuspend(ctx context.Context, admin, userID, note string) error {
	id, ok := parseID(userID)
	if !ok {
		return ErrNotFound
	}
	if err := checkNote(note); err != nil {
		return err
	}
	return m.store.Unsuspend(ctx, admin, id, note)
}

func (m *Moderation) UserModeration(ctx context.Context, userID string) (*UserModeration, error) {
	id, ok := parseID(userID)
	if !ok {
		return nil, ErrNotFound
	}
	return m.store.UserModeration(ctx, id)
}

// ReportDetail adds the signed audio link (1 hour) to the store's detail.
// No storage, no key or cleaned files give a null audioUrl.
func (m *Moderation) ReportDetail(ctx context.Context, targetType, targetID string) (*ReportDetail, error) {
	id, err := checkTarget(targetType, targetID)
	if err != nil {
		return nil, err
	}
	detail, err := m.store.GetReportDetail(ctx, targetType, id)
	if err != nil {
		return nil, err
	}
	if p := detail.Publication; p != nil && p.AudioKey != nil && *p.AudioKey != "" && m.storage != nil {
		url, err := m.storage.GetSignedURL(ctx, *p.AudioKey, auditURLTTL)
		if err != nil {
			return nil, fmt.Errorf("could not sign the report audio: %w", err)
		}
		p.AudioURL = &url
	}
	return detail, nil
}

// Groups lists report groups: status "open" or "closed" (last 30 days).
func (m *Moderation) Groups(ctx context.Context, status, rawCursor string) (*ReportGroupPage, error) {
	if status != "open" && status != "closed" {
		return nil, fmt.Errorf("%w: unknown status", ErrValidation)
	}
	cursor, err := decodeTimeCursor(rawCursor)
	if err != nil {
		return nil, err
	}
	var groups []ReportGroup
	if status == "open" {
		groups, err = m.store.ListOpenReportGroups(ctx, cursor, reportPageSize+1)
	} else {
		groups, err = m.store.ListClosedReportGroups(ctx, m.now().Add(-closedWindow), cursor, reportPageSize+1)
	}
	if err != nil {
		return nil, err
	}
	page := &ReportGroupPage{Groups: groups}
	if len(groups) > reportPageSize {
		page.Groups = groups[:reportPageSize]
		last := page.Groups[reportPageSize-1]
		at := last.LastAt
		if status == "closed" && last.ClosedAt != nil {
			at = *last.ClosedAt
		}
		page.NextCursor = encodeCursor(TimeCursor{T: at, ID: last.TargetID})
	}
	if page.OpenCount, err = m.store.CountOpenReportGroups(ctx); err != nil {
		return nil, err
	}
	return page, nil
}
