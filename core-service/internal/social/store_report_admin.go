package social

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// ReportAdminStore is the admin side of social.reports: report groups and
// their detail. It is separate from Store; only the admin module needs it.
type ReportAdminStore interface {
	// ListOpenReportGroups returns open groups, newest last report first.
	ListOpenReportGroups(ctx context.Context, cursor *TimeCursor, limit int) ([]ReportGroup, error)
	// ListClosedReportGroups returns groups closed at or after since,
	// newest close first.
	ListClosedReportGroups(ctx context.Context, since time.Time, cursor *TimeCursor, limit int) ([]ReportGroup, error)
	// CountOpenReportGroups returns the number of open groups.
	CountOpenReportGroups(ctx context.Context) (int, error)
	// GetReportDetail returns the open group of the target, else its latest
	// closed batch; ErrNotFound when the target has no report rows.
	GetReportDetail(ctx context.Context, targetType, targetID string) (*ReportDetail, error)
}

var _ ReportAdminStore = (*PostgresStore)(nil)

// ownerExpr and the joins resolve a report row's owner, preview and
// deletion state per target type. A profile target with no profile row is
// deleted.
const ownerExpr = `CASE a.target_type WHEN 'publication' THEN y.owner_id WHEN 'comment' THEN c.author_id ELSE a.target_id END`

// queryGroups aggregates the report rows matching filter (a constant SQL
// fragment over social.reports, with its args) into groups, one per target
// and close batch. sortCol is "l" (last report) for open groups or "closed_at"
// for closed ones; the order is sortCol DESC, target id DESC.
func (s *PostgresStore) queryGroups(ctx context.Context, filter, sortCol string, cursor *TimeCursor, limit int, args ...any) ([]ReportGroup, error) {
	cursorSQL := ""
	if cursor != nil {
		args = append(args, cursor.T, cursor.ID)
		cursorSQL = fmt.Sprintf(` WHERE (a.%s, a.target_id) < ($%d::timestamptz, $%d::uuid)`, sortCol, len(args)-1, len(args))
	}
	limitSQL := ""
	if limit > 0 {
		args = append(args, limit)
		limitSQL = fmt.Sprintf(` LIMIT $%d`, len(args))
	}
	rows, err := s.pool.Query(ctx, `
		WITH g AS (
		  SELECT target_type, target_id, closed_at, result, reason,
		         count(*) AS n, min(created_at) AS f, max(created_at) AS l
		    FROM social.reports WHERE `+filter+`
		   GROUP BY target_type, target_id, closed_at, result, reason),
		a AS (
		  SELECT target_type, target_id, closed_at, min(result) AS result,
		         sum(n)::int AS n, min(f) AS f, max(l) AS l,
		         jsonb_object_agg(reason, n) AS reasons
		    FROM g GROUP BY target_type, target_id, closed_at)
		SELECT a.target_type, a.target_id::text,
		       CASE a.target_type
		         WHEN 'publication' THEN COALESCE(y.title, '')
		         WHEN 'comment' THEN COALESCE(left(c.text, 120), '')
		         ELSE COALESCE('@' || p.username || ' · ' || p.display_name, '') END,
		       COALESCE(`+ownerExpr+`, a.target_id)::text, op.username,
		       CASE a.target_type
		         WHEN 'publication' THEN y.deleted_at IS NOT NULL
		         WHEN 'comment' THEN c.deleted_at IS NOT NULL
		         ELSE p.user_id IS NULL END,
		       a.n, a.f, a.l, a.closed_at, COALESCE(a.result, ''), a.reasons
		  FROM a
		  LEFT JOIN social.publications y ON a.target_type = 'publication' AND y.id = a.target_id
		  LEFT JOIN social.comments c ON a.target_type = 'comment' AND c.id = a.target_id
		  LEFT JOIN social.profiles p ON a.target_type = 'profile' AND p.user_id = a.target_id
		  LEFT JOIN social.profiles op ON op.user_id = `+ownerExpr+cursorSQL+`
		 ORDER BY a.`+sortCol+` DESC, a.target_id DESC`+limitSQL, args...)
	if err != nil {
		return nil, fmt.Errorf("could not list the report groups: %w", err)
	}
	defer rows.Close()
	groups := []ReportGroup{}
	for rows.Next() {
		var g ReportGroup
		if err := rows.Scan(&g.TargetType, &g.TargetID, &g.Preview, &g.OwnerUserID, &g.OwnerUsername,
			&g.TargetDeleted, &g.Count, &g.FirstAt, &g.LastAt, &g.ClosedAt, &g.Result, &g.Reasons); err != nil {
			return nil, fmt.Errorf("could not read a report group: %w", err)
		}
		groups = append(groups, g)
	}
	return groups, rows.Err()
}

func (s *PostgresStore) ListOpenReportGroups(ctx context.Context, cursor *TimeCursor, limit int) ([]ReportGroup, error) {
	return s.queryGroups(ctx, `status = 'open'`, "l", cursor, limit)
}

func (s *PostgresStore) ListClosedReportGroups(ctx context.Context, since time.Time, cursor *TimeCursor, limit int) ([]ReportGroup, error) {
	return s.queryGroups(ctx, `status = 'closed' AND closed_at >= $1`, "closed_at", cursor, limit, since)
}

func (s *PostgresStore) CountOpenReportGroups(ctx context.Context) (int, error) {
	var n int
	if err := s.pool.QueryRow(ctx,
		`SELECT count(*) FROM (SELECT 1 FROM social.reports WHERE status = 'open' GROUP BY target_type, target_id) g`).Scan(&n); err != nil {
		return 0, fmt.Errorf("could not count the open report groups: %w", err)
	}
	return n, nil
}

func (s *PostgresStore) GetReportDetail(ctx context.Context, targetType, targetID string) (*ReportDetail, error) {
	// The open group, else the target's latest closed batch.
	reportFilter := `target_type = $1 AND target_id = $2::uuid AND status = 'open'`
	args := []any{targetType, targetID}
	groups, err := s.queryGroups(ctx, reportFilter, "l", nil, 1, args...)
	if err != nil {
		return nil, err
	}
	if len(groups) == 0 {
		reportFilter = `target_type = $1 AND target_id = $2::uuid AND status = 'closed'
		   AND closed_at = (SELECT max(closed_at) FROM social.reports WHERE target_type = $1 AND target_id = $2::uuid AND status = 'closed')`
		if groups, err = s.queryGroups(ctx, reportFilter, "closed_at", nil, 1, args...); err != nil {
			return nil, err
		}
	}
	if len(groups) == 0 {
		return nil, ErrNotFound
	}
	detail := &ReportDetail{Group: groups[0]}

	switch targetType {
	case TargetPublication:
		var p ReportedPublication
		var lyrics Lyrics
		err = s.pool.QueryRow(ctx, `
			SELECT title, description, lyrics, visibility, status, removed_at IS NOT NULL, deleted_at IS NOT NULL,
			       CASE WHEN files_cleaned OR deleted_at < now() - interval '24 hours' THEN NULL ELSE master_key END
			  FROM social.publications WHERE id = $1`, targetID).
			Scan(&p.Title, &p.Description, &lyrics, &p.Visibility, &p.Status, &p.Removed, &p.Deleted, &p.AudioKey)
		if err == nil {
			p.Lyrics = lyricsText(lyrics)
			detail.Publication = &p
		}
	case TargetComment:
		var c ReportedComment
		err = s.pool.QueryRow(ctx, `
			SELECT c.text, c.time_ms, y.title, c.removed_at IS NOT NULL, c.deleted_at IS NOT NULL
			  FROM social.comments c JOIN social.publications y ON y.id = c.publication_id WHERE c.id = $1`, targetID).
			Scan(&c.Text, &c.TimeMs, &c.PublicationTitle, &c.Removed, &c.Deleted)
		if err == nil {
			detail.Comment = &c
		}
	case TargetProfile:
		var p ReportedProfile
		err = s.pool.QueryRow(ctx,
			`SELECT username, display_name, bio FROM social.profiles WHERE user_id = $1`, targetID).
			Scan(&p.Username, &p.DisplayName, &p.Bio)
		if err == nil {
			detail.Profile = &p
		}
	}
	// The target row may be gone (a profile): the group says targetDeleted.
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("could not read the reported target: %w", err)
	}

	owner := ModerationOwner{UserID: detail.Group.OwnerUserID, Username: detail.Group.OwnerUsername}
	if owner.Suspended, owner.ReportsReceived, owner.Removals, err = s.moderationCounts(ctx, owner.UserID); err != nil {
		return nil, err
	}
	detail.Owner = owner

	// The group's reports, oldest first. The group filter is the one used above.
	rows, err := s.pool.Query(ctx, `
		SELECT r.reporter_id::text, p.username, r.reason, r.description, r.created_at
		  FROM (SELECT * FROM social.reports WHERE `+reportFilter+`) r
		  LEFT JOIN social.profiles p ON p.user_id = r.reporter_id
		 ORDER BY r.created_at, r.id`, args...)
	if err != nil {
		return nil, fmt.Errorf("could not read the reports: %w", err)
	}
	defer rows.Close()
	detail.Reports = []ReportEntry{}
	for rows.Next() {
		var e ReportEntry
		if err := rows.Scan(&e.ReporterUserID, &e.ReporterUsername, &e.Reason, &e.Note, &e.CreatedAt); err != nil {
			return nil, fmt.Errorf("could not read a report: %w", err)
		}
		detail.Reports = append(detail.Reports, e)
	}
	return detail, rows.Err()
}

// lyricsText joins the lyrics lines, one section after another, with line feeds.
func lyricsText(l Lyrics) string {
	var lines []string
	for _, sec := range l.Sections {
		lines = append(lines, sec.Lines...)
	}
	return strings.Join(lines, "\n")
}

// moderationCounts reads a user's suspension state, the number of reports
// their content received and the number of removals done on them.
func (s *PostgresStore) moderationCounts(ctx context.Context, userID string) (suspended bool, received, removals int, err error) {
	err = s.pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM social.suspensions WHERE user_id = $1),
		       (SELECT count(*) FROM social.reports r
		         WHERE (r.target_type = 'profile' AND r.target_id = $1)
		            OR (r.target_type = 'publication' AND EXISTS (SELECT 1 FROM social.publications y WHERE y.id = r.target_id AND y.owner_id = $1))
		            OR (r.target_type = 'comment' AND EXISTS (SELECT 1 FROM social.comments c WHERE c.id = r.target_id AND c.author_id = $1))),
		       (SELECT count(*) FROM social.moderation_log m
		         WHERE m.target_user_id = $1 AND m.action IN ('remove', 'clean_profile', 'reset_username'))`,
		userID).Scan(&suspended, &received, &removals)
	if err != nil {
		return false, 0, 0, fmt.Errorf("could not read the owner's moderation history: %w", err)
	}
	return suspended, received, removals, nil
}
