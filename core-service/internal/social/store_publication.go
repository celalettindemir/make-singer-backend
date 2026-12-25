package social

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// PublicationStore covers the endpoint operations on social.publications.
type PublicationStore interface {
	// InsertPublication writes the publication in the preparing status. If the
	// slug belongs to another publication it returns errSlugConflict; the
	// service retries with a new slug.
	InsertPublication(ctx context.Context, input PublicationInsert) error
	// GetPublication and GetPublicationBySlug return the publication with
	// counters as seen by the viewer. A deleted publication is returned too
	// (Deleted true); if missing, ErrNotFound.
	GetPublication(ctx context.Context, id, viewerID string) (*PublicationRecord, error)
	GetPublicationBySlug(ctx context.Context, slug, viewerID string) (*PublicationRecord, error)
	// UpdatePublication changes only the filled fields of the owner's
	// non-deleted publication. If there is no row, ErrNotFound.
	UpdatePublication(ctx context.Context, id, ownerID string, patch PublicationPatch) error
	// DeletePublication soft-deletes (deleted_at = now()). If there is no row,
	// the caller is not the owner, or it is already deleted, ErrNotFound.
	DeletePublication(ctx context.Context, id, ownerID string) error
	// RemovePublication deletes the publication permanently. It exists only to
	// roll back a publication that never entered the queue.
	RemovePublication(ctx context.Context, id string) error
	// ResetForRetry puts the owner's failed publication back to preparing. If
	// the publication exists but is not failed, ErrInvalidStatus; if it does
	// not exist, ErrNotFound.
	ResetForRetry(ctx context.Context, id, ownerID string) error
}

// PreparationStore holds the operations used by the social:prepare job.
type PreparationStore interface {
	// GetPreparation returns the row, or ErrNotFound.
	GetPreparation(ctx context.Context, id string) (*PreparationRecord, error)
	// Publish moves a non-deleted publication in the preparing status to
	// published with the result. If the status has changed (deleted, already
	// published) it does nothing.
	Publish(ctx context.Context, id string, result PreparationResult) error
	// MarkFailed marks a publication in the preparing status as failed.
	MarkFailed(ctx context.Context, id string) error
}

// StaleSweeper holds the operation used by the social:sweep-stale job.
type StaleSweeper interface {
	// MarkStalePreparations marks non-deleted publications that have been in
	// the preparing status for longer than olderThan as failed (their prepare
	// job was lost) and returns how many rows changed.
	MarkStalePreparations(ctx context.Context, olderThan time.Duration) (int64, error)
}

// summarySelect are the columns of PublicationSummary. $1 is always the
// viewer. The owner profile is an INNER JOIN: a publication cannot exist
// without a profile, and account deletion removes both together. The source
// is a LEFT JOIN: if the original was deleted permanently, the cover's last
// known values are used. If a block exists between the viewer and the
// source's owner, the source is moderation-removed, or its owner is suspended
// (viewer not the owner), the source reads as deleted with no owner name, no
// title, no genre and no world.
var sourceMasked = `(` + blockExists("k.owner_id", "$1") + ` OR k.removed_at IS NOT NULL OR (k.owner_id <> $1 AND ` + suspendedExists("k.owner_id") + `))`

var summarySelect = `
	y.id::text, y.slug, y.title, y.owner_id::text, p.username, p.display_name,
	y.genre, y.bpm, y.key_tonic, y.key_mode, y.duration_sec, y.waveform, y.backing_enabled,
	y.source_publication_id::text,
	CASE WHEN ` + sourceMasked + ` THEN '' ELSE COALESCE(k.title, y.source_title, '') END,
	CASE WHEN ` + sourceMasked + ` THEN '' ELSE COALESCE(kp.username, y.source_owner_username, '') END,
	(k.id IS NULL OR k.deleted_at IS NOT NULL OR ` + sourceMasked + `),
	y.created_at,
	(SELECT count(*) FROM social.likes b WHERE b.publication_id = y.id),
	(SELECT count(*) FROM social.comments c WHERE c.publication_id = y.id AND c.deleted_at IS NULL),
	(SELECT count(*) FROM social.publications cv
	  WHERE cv.source_publication_id = y.id AND cv.status = 'published' AND cv.deleted_at IS NULL),
	EXISTS (SELECT 1 FROM social.likes b WHERE b.publication_id = y.id AND b.user_id = $1),
	y.removed_at IS NOT NULL,
	COALESCE(y.world_id, ''),
	CASE WHEN ` + sourceMasked + ` THEN '' ELSE COALESCE(k.genre, '') END,
	CASE WHEN ` + sourceMasked + ` THEN '' ELSE COALESCE(k.world_id, '') END`

const summaryFrom = `
	FROM social.publications y
	JOIN social.profiles p ON p.user_id = y.owner_id
	LEFT JOIN social.publications k ON k.id = y.source_publication_id
	LEFT JOIN social.profiles kp ON kp.user_id = k.owner_id`

// summaryScanner holds the scan destinations of the summarySelect columns.
type summaryScanner struct {
	base            PublicationSummary
	ownerID         string
	sourceID        *string
	sourceTitle     string
	sourceUsername  string
	sourceDeleted   bool
	sourceGenre     string
	sourceWorldID   string
	waveform        []float64
	createdAt       time.Time
	likes, comments int
	covers          int
	likedByMe       bool
	tonic, mode     string
}

func (sc *summaryScanner) targets() []any {
	return []any{
		&sc.base.ID, &sc.base.Slug, &sc.base.Title, &sc.ownerID, &sc.base.Owner.Username, &sc.base.Owner.DisplayName,
		&sc.base.Genre, &sc.base.BPM, &sc.tonic, &sc.mode, &sc.base.DurationSec, &sc.waveform, &sc.base.BackingEnabled,
		&sc.sourceID, &sc.sourceTitle, &sc.sourceUsername, &sc.sourceDeleted,
		&sc.createdAt, &sc.likes, &sc.comments, &sc.covers, &sc.likedByMe, &sc.base.Removed,
		&sc.base.WorldID, &sc.sourceGenre, &sc.sourceWorldID,
	}
}

func (sc *summaryScanner) summary() PublicationSummary {
	out := sc.base
	out.Owner.AvatarColor = AvatarColor(sc.ownerID)
	out.MusicalKey = MusicalKey{Tonic: sc.tonic, Mode: sc.mode}
	out.Waveform = sc.waveform
	if out.Waveform == nil {
		out.Waveform = []float64{}
	}
	out.LikeCount, out.CommentCount, out.CoverCount, out.LikedByMe = sc.likes, sc.comments, sc.covers, sc.likedByMe
	out.CreatedAt = sc.createdAt.UTC()
	if sc.sourceID != nil {
		out.Source = &SourceSummary{
			PublicationID: *sc.sourceID, Title: sc.sourceTitle,
			OwnerUsername: sc.sourceUsername, Deleted: sc.sourceDeleted,
			Genre: sc.sourceGenre, WorldID: sc.sourceWorldID,
		}
	}
	return out
}

// getPublication runs the detail query with the given condition ($2).
func (s *PostgresStore) getPublication(ctx context.Context, condition, value, viewerID string) (*PublicationRecord, error) {
	var (
		sc        summaryScanner
		record    PublicationRecord
		lyrics    Lyrics
		structure []StructureItem
		master    *string
		hasStems  bool
	)
	dests := append(sc.targets(),
		&record.Description, &record.CommentsEnabled, &lyrics, &structure, &record.Status, &record.Visibility,
		&record.Deleted, &hasStems, &master, &record.ViewerFollows,
		&record.Removed, &record.Blocked, &record.OwnerSuspended)
	err := s.pool.QueryRow(ctx, `
		SELECT `+summarySelect+`,
		  y.description, y.comments_enabled, y.lyrics, y.structure, y.status, y.visibility,
		  y.deleted_at IS NOT NULL,
		  (jsonb_typeof(y.preparation->'stems') = 'array' AND jsonb_array_length(y.preparation->'stems') > 0),
		  y.master_key,
		  EXISTS (SELECT 1 FROM social.follows tk WHERE tk.follower_id = $1 AND tk.followed_id = y.owner_id),
		  y.removed_at IS NOT NULL,
		  `+blockExists("y.owner_id", "$1")+`,
		  `+suspendedExists("y.owner_id")+`
		`+summaryFrom+`
		WHERE `+condition+` = $2`, viewerID, value).Scan(dests...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("could not read the publication: %w", err)
	}
	record.PublicationSummary = sc.summary()
	record.OwnerID = sc.ownerID
	if sc.sourceID != nil {
		record.SourcePublicationID = *sc.sourceID
	}
	record.Lyrics = lyrics
	if record.Lyrics.Sections == nil {
		record.Lyrics.Sections = []LyricsSection{}
	}
	for i := range record.Lyrics.Sections {
		if record.Lyrics.Sections[i].Lines == nil {
			record.Lyrics.Sections[i].Lines = []string{}
		}
	}
	record.Structure = structure
	if record.Structure == nil {
		record.Structure = []StructureItem{}
	}
	record.HasStems = hasStems
	if master != nil {
		record.MasterKey = *master
	}
	record.IsMine = record.OwnerID == viewerID
	return &record, nil
}

func (s *PostgresStore) GetPublication(ctx context.Context, id, viewerID string) (*PublicationRecord, error) {
	return s.getPublication(ctx, "y.id", id, viewerID)
}

func (s *PostgresStore) GetPublicationBySlug(ctx context.Context, slug, viewerID string) (*PublicationRecord, error) {
	return s.getPublication(ctx, "y.slug", slug, viewerID)
}

func (s *PostgresStore) InsertPublication(ctx context.Context, input PublicationInsert) error {
	var source any
	if input.SourcePublicationID != "" {
		source = input.SourcePublicationID
	}
	if input.Preparation.Stems == nil {
		input.Preparation.Stems = []PreparationStem{}
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO social.publications (id, slug, owner_id, title, description, genre, bpm, key_tonic, key_mode,
			duration_sec, visibility, backing_enabled, comments_enabled, lyrics, structure, preparation,
			source_publication_id, source_title, source_owner_username, world_id, status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16,
			$17, NULLIF($18, ''), NULLIF($19, ''), NULLIF($20, ''), 'preparing')`,
		input.ID, input.Slug, input.OwnerID, input.Title, input.Description, input.Genre, input.BPM, input.MusicalKey.Tonic, input.MusicalKey.Mode,
		input.DurationSec, input.Visibility, input.BackingEnabled, input.CommentsEnabled, input.Lyrics, input.Structure, input.Preparation,
		source, input.SourceTitle, input.SourceOwnerUsername, input.WorldID)
	if constraint, ok := uniqueViolation(err); ok && constraint == "publications_slug_key" {
		return errSlugConflict
	}
	if err != nil {
		return fmt.Errorf("could not add the publication: %w", err)
	}
	return nil
}

func (s *PostgresStore) UpdatePublication(ctx context.Context, id, ownerID string, patch PublicationPatch) error {
	result, err := s.pool.Exec(ctx, `
		UPDATE social.publications
		   SET description     = COALESCE($3, description),
		       backing_enabled = COALESCE($4, backing_enabled),
		       visibility   = COALESCE($5, visibility),
		       comments_enabled   = COALESCE($6, comments_enabled)
		 WHERE id = $1 AND owner_id = $2 AND deleted_at IS NULL`,
		id, ownerID, patch.Description, patch.BackingEnabled, patch.Visibility, patch.CommentsEnabled)
	if err != nil {
		return fmt.Errorf("could not update the publication: %w", err)
	}
	if result.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) DeletePublication(ctx context.Context, id, ownerID string) error {
	result, err := s.pool.Exec(ctx, `
		UPDATE social.publications SET deleted_at = now()
		 WHERE id = $1 AND owner_id = $2 AND deleted_at IS NULL`, id, ownerID)
	if err != nil {
		return fmt.Errorf("could not delete the publication: %w", err)
	}
	if result.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) RemovePublication(ctx context.Context, id string) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM social.publications WHERE id = $1 AND status = 'preparing'`, id); err != nil {
		return fmt.Errorf("could not unpublish the publication: %w", err)
	}
	return nil
}

func (s *PostgresStore) ResetForRetry(ctx context.Context, id, ownerID string) error {
	result, err := s.pool.Exec(ctx, `
		UPDATE social.publications SET status = 'preparing', preparation_started_at = now()
		 WHERE id = $1 AND owner_id = $2 AND deleted_at IS NULL AND status = 'failed'`, id, ownerID)
	if err != nil {
		return fmt.Errorf("could not queue the publication for retry: %w", err)
	}
	if result.RowsAffected() == 1 {
		return nil
	}
	var exists bool
	if err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM social.publications WHERE id = $1 AND owner_id = $2 AND deleted_at IS NULL)`,
		id, ownerID).Scan(&exists); err != nil {
		return fmt.Errorf("could not read the publication: %w", err)
	}
	if exists {
		return ErrInvalidStatus
	}
	return ErrNotFound
}

func (s *PostgresStore) GetPreparation(ctx context.Context, id string) (*PreparationRecord, error) {
	var record PreparationRecord
	err := s.pool.QueryRow(ctx, `
		SELECT id::text, owner_id::text, status, deleted_at IS NOT NULL, preparation
		  FROM social.publications WHERE id = $1`, id,
	).Scan(&record.ID, &record.OwnerID, &record.Status, &record.Deleted, &record.Preparation)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("could not read the preparation data: %w", err)
	}
	return &record, nil
}

func (s *PostgresStore) Publish(ctx context.Context, id string, result PreparationResult) error {
	stems := result.Stems
	if stems == nil {
		stems = []StemRecord{}
	}
	waveform := result.Waveform
	if waveform == nil {
		waveform = []float64{}
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE social.publications
		   SET status = 'published', master_key = $2, stem_list = $3,
		       waveform = $4, preview_key = NULLIF($5, '')
		 WHERE id = $1 AND status = 'preparing' AND deleted_at IS NULL`,
		id, result.MasterKey, stems, waveform, result.PreviewKey)
	if err != nil {
		return fmt.Errorf("could not publish the publication: %w", err)
	}
	return nil
}

func (s *PostgresStore) MarkFailed(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE social.publications SET status = 'failed' WHERE id = $1 AND status = 'preparing' AND deleted_at IS NULL`, id)
	if err != nil {
		return fmt.Errorf("could not mark the publication as failed: %w", err)
	}
	return nil
}

func (s *PostgresStore) MarkStalePreparations(ctx context.Context, olderThan time.Duration) (int64, error) {
	result, err := s.pool.Exec(ctx, `
		UPDATE social.publications SET status = 'failed'
		 WHERE status = 'preparing' AND deleted_at IS NULL
		   AND preparation_started_at < now() - $1::interval`, olderThan)
	if err != nil {
		return 0, fmt.Errorf("could not mark stale preparations: %w", err)
	}
	return result.RowsAffected(), nil
}
