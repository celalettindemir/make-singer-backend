package social

import (
	"context"
	"fmt"
)

// ReportStore covers the operations on social.reports (spec §4.7).
type ReportStore interface {
	// InsertReport writes the report. A repeat by the same reporter on the
	// same target creates no new row and is not an error.
	InsertReport(ctx context.Context, report ReportInsert) error
}

func (s *PostgresStore) InsertReport(ctx context.Context, report ReportInsert) error {
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO social.reports (id, reporter_id, target_type, target_id, publication_id, reason, description)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (reporter_id, target_type, target_id) WHERE status = 'open' DO NOTHING`,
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
