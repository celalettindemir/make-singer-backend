package social

import (
	"errors"

	"github.com/makeasinger/api/internal/i18n"
)

// Service errors. The HTTP layer maps them to the lowercase codes of the
// contract (handler/social.go): ErrNotFound -> 404 NOT_FOUND,
// ErrNoProfile -> 404 or 409 no_profile (depending on the endpoint), and so
// on. The client-facing message comes from the localized i18n key in that
// mapping; these texts only reach logs. They carry no values (URLs, keys).
var (
	ErrNotFound         = errors.New("not found")
	ErrNoProfile        = errors.New("profile not created yet")
	ErrInvalidUsername  = errors.New("invalid username")
	ErrUsernameTaken    = errors.New("username already taken")
	ErrValidation       = errors.New("validation error")
	ErrOwnership        = errors.New("file does not belong to this user")
	ErrSourceNotFound   = errors.New("source publication not found")
	ErrBackingDisabled  = errors.New("source publication backing track is disabled")
	ErrNoStems          = errors.New("publication has no stem copy")
	ErrInvalidStatus    = errors.New("publication is not in a valid state for this operation")
	ErrInvalidIdentity  = errors.New("invalid identity")
	ErrSelfFollow       = errors.New("you cannot follow yourself")
	ErrSelfBlock        = errors.New("you cannot block yourself")
	ErrBlockLimit       = errors.New("block limit reached")
	ErrCommentsDisabled = errors.New("comments are disabled for this publication")
	ErrForbidden        = errors.New("you are not allowed to do this")
	ErrSuspended        = errors.New("account is suspended from Discover")
	// Admin moderation conflicts (409 NO_OPEN_REPORTS, TARGET_PRESENT, TARGET_DELETED).
	ErrNoOpenReports = errors.New("no open reports on the target")
	ErrTargetPresent = errors.New("the target still exists")
	ErrTargetDeleted = errors.New("the target was deleted")
	// ErrImportNotPublishable: works made from an imported track are personal-use only.
	ErrImportNotPublishable = errors.New("works made from imported tracks cannot be published")
)

// ValidationError is a field-level validation failure. errors.Is matches
// it against ErrValidation (422 VALIDATION_ERROR); the HTTP layer renders Key
// with Args in the request's language.
type ValidationError struct {
	Key  i18n.Key
	Args []any
}

func (e *ValidationError) Error() string {
	return ErrValidation.Error() + ": " + i18n.Message(i18n.EN, e.Key, e.Args...)
}

func (e *ValidationError) Unwrap() error { return ErrValidation }

// invalid returns a *ValidationError for key.
func invalid(key i18n.Key, args ...any) error {
	return &ValidationError{Key: key, Args: args}
}

// ContentError reports offensive text in a field. Field is the wire name of
// the field (username, displayName, bio, title, description, text). It is
// not an ErrValidation: the HTTP layer maps it to 422 inappropriate_content.
type ContentError struct{ Field string }

func (e *ContentError) Error() string { return "offensive content in field " + e.Field }
