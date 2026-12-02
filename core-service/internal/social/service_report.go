package social

import (
	"context"
	"github.com/makeasinger/api/internal/i18n"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
)

// Report targets and reasons (spec §3 sikayet).
const (
	TargetPublication = "publication"
	TargetComment     = "comment"
	TargetProfile     = "profile"

	ReportReasonSpam          = "spam"
	ReportReasonHarassment    = "harassment"
	ReportReasonCopyright     = "copyright"
	ReportReasonInappropriate = "inappropriate"
	ReportReasonOther         = "other"

	maxReportDescriptionLen = 300
)

var reportReasons = map[string]bool{
	ReportReasonSpam: true, ReportReasonHarassment: true, ReportReasonCopyright: true,
	ReportReasonInappropriate: true, ReportReasonOther: true,
}

// ReportInput is the POST /reports body. description is optional.
type ReportInput struct {
	TargetType  string `json:"targetType"`
	TargetID    string `json:"targetId"`
	Reason      string `json:"reason"`
	Description string `json:"description"`
}

// ReportInsert is a validated report to be written to the store.
// PublicationID is the publication the target belongs to (for a comment
// target, the comment's publication); empty for a profile target.
type ReportInsert struct {
	ID            string
	ReporterID    string
	TargetType    string
	TargetID      string
	PublicationID string
	Reason        string
	Description   string
}

// Report is POST /reports (201). The target must be visible to the
// reporter: a publication by the detail rule, a comment that is not deleted
// and whose publication is visible. Otherwise, or with a malformed ID, it is
// ErrNotFound. Reporting again is not an error. No profile is needed;
// reporting one's own content is not rejected.
func (s *Service) Report(ctx context.Context, userID string, input ReportInput) error {
	id, err := parseUserID(userID)
	if err != nil {
		return err
	}
	if input.TargetType != TargetPublication && input.TargetType != TargetComment && input.TargetType != TargetProfile {
		return invalid(i18n.KeyReportTargetInvalid)
	}
	if !reportReasons[input.Reason] {
		return invalid(i18n.KeyReportReasonInvalid)
	}
	description := strings.TrimSpace(input.Description)
	if utf8.RuneCountInString(description) > maxReportDescriptionLen {
		return invalid(i18n.KeyDescriptionLength)
	}
	if containsNUL(description) {
		return invalid(i18n.KeyDescriptionInvalidChars)
	}
	targetID, ok := parseID(input.TargetID)
	if !ok {
		return ErrNotFound
	}

	if input.TargetType == TargetProfile {
		// The target is a user ID; it must exist and pass the relation gate
		// (no block either way, not suspended). Own profile is accepted.
		if _, err := s.store.GetVisibleProfile(ctx, targetID, id); err != nil {
			return err
		}
		return s.store.InsertReport(ctx, ReportInsert{
			ID: uuid.NewString(), ReporterID: id, TargetType: input.TargetType, TargetID: targetID,
			Reason: input.Reason, Description: description,
		})
	}

	pubID := targetID
	if input.TargetType == TargetComment {
		comment, err := s.store.GetComment(ctx, targetID, id)
		if err != nil {
			return err
		}
		if comment.Deleted || comment.Removed || comment.AuthorBlocked || comment.AuthorSuspended {
			return ErrNotFound
		}
		pubID = comment.PublicationID
	}
	rec, err := s.visiblePublication(ctx, id, pubID)
	if err != nil {
		return err
	}
	return s.store.InsertReport(ctx, ReportInsert{
		ID: uuid.NewString(), ReporterID: id, TargetType: input.TargetType, TargetID: targetID,
		PublicationID: rec.ID, Reason: input.Reason, Description: description,
	})
}

// Report status and close results (migration 003).
const (
	ReportOpen                = "open"
	ReportClosed              = "closed"
	ReportResultRemoved       = "removed"
	ReportResultDismissed     = "dismissed"
	ReportResultTargetDeleted = "target_deleted"
)

// Moderation log actions (admin_log.action).
const (
	ModerationRemove        = "remove"
	ModerationDismissed     = "dismissed"
	ModerationClose         = "close"
	ModerationCleanProfile  = "clean_profile"
	ModerationResetUsername = "reset_username"
	ModerationSuspend       = "suspend"
	ModerationUnsuspend     = "unsuspend"
)

// TermsVersion is the current terms version users accept.
const TermsVersion = "2026-11"
