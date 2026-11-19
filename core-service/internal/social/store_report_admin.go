package social

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// ReportAdminStore is the admin side of sosyal.sikayet: report groups and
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
const ownerExpr = `CASE a.hedef_turu WHEN 'yayin' THEN y.sahip_id WHEN 'yorum' THEN c.yazar_id ELSE a.hedef_id END`

// queryGroups aggregates the report rows matching filter (a constant SQL
// fragment over sosyal.sikayet, with its args) into groups, one per target
// and close batch. sortCol is "l" (last report) for open groups or "kapanma"
// for closed ones; the order is sortCol DESC, target id DESC.
func (s *PostgresStore) queryGroups(ctx context.Context, filter, sortCol string, cursor *TimeCursor, limit int, args ...any) ([]ReportGroup, error) {
	cursorSQL := ""
	if cursor != nil {
		args = append(args, cursor.T, cursor.ID)
		cursorSQL = fmt.Sprintf(` WHERE (a.%s, a.hedef_id) < ($%d::timestamptz, $%d::uuid)`, sortCol, len(args)-1, len(args))
	}
	limitSQL := ""
	if limit > 0 {
		args = append(args, limit)
		limitSQL = fmt.Sprintf(` LIMIT $%d`, len(args))
	}
	rows, err := s.pool.Query(ctx, `
		WITH g AS (
		  SELECT hedef_turu, hedef_id, kapanma, sonuc, neden,
		         count(*) AS n, min(olusturma) AS f, max(olusturma) AS l
		    FROM sosyal.sikayet WHERE `+filter+`
		   GROUP BY hedef_turu, hedef_id, kapanma, sonuc, neden),
		a AS (
		  SELECT hedef_turu, hedef_id, kapanma, min(sonuc) AS sonuc,
		         sum(n)::int AS n, min(f) AS f, max(l) AS l,
		         jsonb_object_agg(neden, n) AS reasons
		    FROM g GROUP BY hedef_turu, hedef_id, kapanma)
		SELECT a.hedef_turu, a.hedef_id::text,
		       CASE a.hedef_turu
		         WHEN 'yayin' THEN COALESCE(y.baslik, '')
		         WHEN 'yorum' THEN COALESCE(left(c.metin, 120), '')
		         ELSE COALESCE('@' || p.kullanici_adi || ' · ' || p.gorunen_ad, '') END,
		       COALESCE(`+ownerExpr+`, a.hedef_id)::text, op.kullanici_adi,
		       CASE a.hedef_turu
		         WHEN 'yayin' THEN y.silinme IS NOT NULL
		         WHEN 'yorum' THEN c.silinme IS NOT NULL
		         ELSE p.kullanici_id IS NULL END,
		       a.n, a.f, a.l, a.kapanma, COALESCE(a.sonuc, ''), a.reasons
		  FROM a
		  LEFT JOIN sosyal.yayin y ON a.hedef_turu = 'yayin' AND y.id = a.hedef_id
		  LEFT JOIN sosyal.yorum c ON a.hedef_turu = 'yorum' AND c.id = a.hedef_id
		  LEFT JOIN sosyal.profil p ON a.hedef_turu = 'profil' AND p.kullanici_id = a.hedef_id
		  LEFT JOIN sosyal.profil op ON op.kullanici_id = `+ownerExpr+cursorSQL+`
		 ORDER BY a.`+sortCol+` DESC, a.hedef_id DESC`+limitSQL, args...)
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
	return s.queryGroups(ctx, `durum = 'acik'`, "l", cursor, limit)
}

func (s *PostgresStore) ListClosedReportGroups(ctx context.Context, since time.Time, cursor *TimeCursor, limit int) ([]ReportGroup, error) {
	return s.queryGroups(ctx, `durum = 'kapali' AND kapanma >= $1`, "kapanma", cursor, limit, since)
}

func (s *PostgresStore) CountOpenReportGroups(ctx context.Context) (int, error) {
	var n int
	if err := s.pool.QueryRow(ctx,
		`SELECT count(*) FROM (SELECT 1 FROM sosyal.sikayet WHERE durum = 'acik' GROUP BY hedef_turu, hedef_id) g`).Scan(&n); err != nil {
		return 0, fmt.Errorf("could not count the open report groups: %w", err)
	}
	return n, nil
}

func (s *PostgresStore) GetReportDetail(ctx context.Context, targetType, targetID string) (*ReportDetail, error) {
	// The open group, else the target's latest closed batch.
	reportFilter := `hedef_turu = $1 AND hedef_id = $2::uuid AND durum = 'acik'`
	args := []any{targetType, targetID}
	groups, err := s.queryGroups(ctx, reportFilter, "l", nil, 1, args...)
	if err != nil {
		return nil, err
	}
	if len(groups) == 0 {
		reportFilter = `hedef_turu = $1 AND hedef_id = $2::uuid AND durum = 'kapali'
		   AND kapanma = (SELECT max(kapanma) FROM sosyal.sikayet WHERE hedef_turu = $1 AND hedef_id = $2::uuid AND durum = 'kapali')`
		if groups, err = s.queryGroups(ctx, reportFilter, "kapanma", nil, 1, args...); err != nil {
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
			SELECT baslik, aciklama, sozler, gorunurluk, durum, kaldirilma IS NOT NULL, silinme IS NOT NULL,
			       CASE WHEN dosya_temizlendi OR silinme < now() - interval '24 hours' THEN NULL ELSE master_anahtari END
			  FROM sosyal.yayin WHERE id = $1`, targetID).
			Scan(&p.Title, &p.Description, &lyrics, &p.Visibility, &p.Status, &p.Removed, &p.Deleted, &p.AudioKey)
		if err == nil {
			p.Lyrics = lyricsText(lyrics)
			detail.Publication = &p
		}
	case TargetComment:
		var c ReportedComment
		err = s.pool.QueryRow(ctx, `
			SELECT c.metin, c.zaman_ms, y.baslik, c.kaldirilma IS NOT NULL, c.silinme IS NOT NULL
			  FROM sosyal.yorum c JOIN sosyal.yayin y ON y.id = c.yayin_id WHERE c.id = $1`, targetID).
			Scan(&c.Text, &c.TimeMs, &c.PublicationTitle, &c.Removed, &c.Deleted)
		if err == nil {
			detail.Comment = &c
		}
	case TargetProfile:
		var p ReportedProfile
		err = s.pool.QueryRow(ctx,
			`SELECT kullanici_adi, gorunen_ad, bio FROM sosyal.profil WHERE kullanici_id = $1`, targetID).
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
		SELECT r.bildiren_id::text, p.kullanici_adi, r.neden, r.aciklama, r.olusturma
		  FROM (SELECT * FROM sosyal.sikayet WHERE `+reportFilter+`) r
		  LEFT JOIN sosyal.profil p ON p.kullanici_id = r.bildiren_id
		 ORDER BY r.olusturma, r.id`, args...)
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
		SELECT EXISTS (SELECT 1 FROM sosyal.askiya_alma WHERE kullanici_id = $1),
		       (SELECT count(*) FROM sosyal.sikayet r
		         WHERE (r.hedef_turu = 'profil' AND r.hedef_id = $1)
		            OR (r.hedef_turu = 'yayin' AND EXISTS (SELECT 1 FROM sosyal.yayin y WHERE y.id = r.hedef_id AND y.sahip_id = $1))
		            OR (r.hedef_turu = 'yorum' AND EXISTS (SELECT 1 FROM sosyal.yorum c WHERE c.id = r.hedef_id AND c.yazar_id = $1))),
		       (SELECT count(*) FROM sosyal.moderasyon_kaydi m
		         WHERE m.hedef_kullanici_id = $1 AND m.eylem IN ('kaldir', 'profil_temizle', 'kullanici_adi_sifirla'))`,
		userID).Scan(&suspended, &received, &removals)
	if err != nil {
		return false, 0, 0, fmt.Errorf("could not read the owner's moderation history: %w", err)
	}
	return suspended, received, removals, nil
}
