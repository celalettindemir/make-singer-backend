package social

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// PreviewStore is the query behind the unauthenticated preview endpoint (spec §4.8).
type PreviewStore interface {
	// GetPreview returns the publication with that slug only if it qualifies
	// for the public preview: everyone or link visibility, published,
	// non-deleted. Otherwise it is ErrNotFound.
	GetPreview(ctx context.Context, slug string) (*PreviewRecord, error)
}

// previewCondition is the "Public preview" column of the spec §4.9 table.
// There is no viewer: the owner's own visibility and following play no part
// here.
// Removed publications and suspended owners are not previewable; blocks do
// not apply because the preview is unauthenticated.
var previewCondition = `y.deleted_at IS NULL AND y.removed_at IS NULL AND y.status = 'published' AND y.visibility IN ('public', 'link')
	AND NOT ` + suspendedExists("y.owner_id")

func (s *PostgresStore) GetPreview(ctx context.Context, slug string) (*PreviewRecord, error) {
	var (
		record     PreviewRecord
		waveform   []float64
		previewKey *string
	)
	err := s.pool.QueryRow(ctx, `
		SELECT y.title, y.owner_id::text, p.username, p.display_name, y.duration_sec, y.waveform,
		       y.preview_key, y.genre
		  FROM social.publications y JOIN social.profiles p ON p.user_id = y.owner_id
		 WHERE y.slug = $1 AND `+previewCondition, slug,
	).Scan(&record.Title, &record.OwnerID, &record.Owner.Username, &record.Owner.DisplayName, &record.DurationSec, &waveform, &previewKey, &record.Genre)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("could not read the preview: %w", err)
	}
	record.Owner.AvatarColor = AvatarColor(record.OwnerID)
	record.Waveform = waveform
	if record.Waveform == nil {
		record.Waveform = []float64{}
	}
	if previewKey != nil {
		record.PreviewKey = *previewKey
	}
	return &record, nil
}
