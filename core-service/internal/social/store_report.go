package social

import (
	"context"
	"fmt"
)

// ReportStore covers the operations on sosyal.sikayet (spec §4.7).
type ReportStore interface {
	// InsertReport writes the report. A repeat by the same reporter on the
	// same target creates no new row and is not an error.
	InsertReport(ctx context.Context, report ReportInsert) error
}

func (s *PostgresStore) InsertReport(ctx context.Context, report ReportInsert) error {
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO sosyal.sikayet (id, bildiren_id, hedef_turu, hedef_id, yayin_id, neden, aciklama)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (bildiren_id, hedef_turu, hedef_id) WHERE durum = 'acik' DO NOTHING`,
		report.ID, report.ReporterID, report.TargetType, report.TargetID, nilIfEmpty(report.PublicationID), report.Reason, report.Description); err != nil {
		return fmt.Errorf("could not add the report: %w", err)
	}
	return nil
}

// nilIfEmpty maps "" to a NULL parameter (a profile report has no publication).
func nilIfEmpty(v string) any {
	if v == "" {
		return nil
	}
	return v
}
