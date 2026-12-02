package handler

import (
	"context"
	"errors"
	"log"

	"github.com/gofiber/fiber/v2"
	"github.com/makeasinger/api/internal/i18n"
	"github.com/makeasinger/api/internal/social"
	"github.com/makeasinger/api/pkg/response"
)

// SocialService is the service surface used by the Discover endpoints
// (implemented by *social.Service). The interface lets handler tests swap the
// service for a hand-written fake.
type SocialService interface {
	MyProfile(ctx context.Context, userID string) (*social.Profile, error)
	SaveProfile(ctx context.Context, userID string, input social.ProfileInput) (*social.Profile, error)
	CheckUsername(ctx context.Context, userID, username string) (*social.UsernameAvailability, error)
	Profile(ctx context.Context, viewerID, username string) (*social.Profile, error)

	CreatePublication(ctx context.Context, userID string, req social.PublicationRequest) (*social.PublicationResponse, error)
	Publication(ctx context.Context, userID, publicationID string) (*social.PublicationDetail, error)
	PublicationBySlug(ctx context.Context, userID, slug string) (*social.PublicationDetail, error)
	UpdatePublication(ctx context.Context, userID, publicationID string, patch social.PublicationPatch) (*social.PublicationDetail, error)
	DeletePublication(ctx context.Context, userID, publicationID string) error
	Retry(ctx context.Context, userID, publicationID string) (*social.PublicationResponse, error)
	Files(ctx context.Context, userID, publicationID string) (*social.PublicationFiles, error)

	Feed(ctx context.Context, userID, tab, cursor string, limit int) (*social.Page[social.PublicationSummary], error)
	ProfilePublications(ctx context.Context, viewerID, username, kind, cursor string, limit int) (*social.Page[social.PublicationSummary], error)
	SetLike(ctx context.Context, userID, publicationID string, like bool) (*social.LikeStatus, error)

	SetBlock(ctx context.Context, userID, username string, block bool) error
	Blocked(ctx context.Context, userID, cursor string) (*social.Page[social.BlockedProfile], error)

	Status(ctx context.Context, userID string) (*social.SocialStatus, error)
	AcceptTerms(ctx context.Context, userID, version string) error

	SetFollow(ctx context.Context, userID, username string, follow bool) (*social.FollowStatus, error)
	Suggestions(ctx context.Context, userID string) ([]social.ProfileSummary, error)

	Comments(ctx context.Context, userID, publicationID, cursor string, limit int) (*social.Page[social.Comment], error)
	PostComment(ctx context.Context, userID, publicationID string, input social.CommentInput) (*social.Comment, error)
	DeleteComment(ctx context.Context, userID, commentID string) error

	Report(ctx context.Context, userID string, input social.ReportInput) error

	Covers(ctx context.Context, userID, publicationID, cursor string, limit int) (*social.Page[social.PublicationSummary], error)
	StartCover(ctx context.Context, userID, publicationID string) (*social.CoverStart, error)

	Preview(ctx context.Context, slug string) (*social.Preview, error)
}

var _ SocialService = (*social.Service)(nil)

// SocialHandler serves the endpoints under /api/social.
type SocialHandler struct {
	service SocialService
}

func NewSocialHandler(service SocialService) *SocialHandler {
	return &SocialHandler{service: service}
}

// SocialLimits holds the per-user limits applied to individual endpoints.
// All of them must be set.
type SocialLimits struct {
	Publication fiber.Handler // POST /publications (hourly)
	Comment     fiber.Handler // POST /publications/:id/comments (per minute, 429 RATE_LIMITED)
	Cover       fiber.Handler // POST /publications/:id/cover-start (hourly)
	Block       fiber.Handler // PUT/DELETE /profiles/:username/block (per minute, 429 RATE_LIMITED)
}

// Routes binds the endpoints to the given group; each limit applies only to
// its own endpoint. A missing limiter panics at registration: Fiber does not
// check for a nil handler, so it would otherwise be a 500 on the first request.
func (h *SocialHandler) Routes(r fiber.Router, l SocialLimits) {
	if l.Publication == nil || l.Comment == nil || l.Cover == nil || l.Block == nil {
		panic("handler: SocialLimits is incomplete; the Publication, Comment, Cover and Block limiters must all be set")
	}
	r.Get("/profile/me", h.MyProfile)
	r.Put("/profile/me", h.SaveProfile)
	r.Get("/profile/username-availability", h.CheckUsername)
	r.Get("/profiles/:username", h.Profile)
	r.Get("/profiles/:username/publications", h.ProfilePublications)
	r.Get("/feed", h.Feed)

	r.Post("/publications", l.Publication, h.CreatePublication)
	r.Get("/publications/:id", h.Publication)
	r.Patch("/publications/:id", h.UpdatePublication)
	r.Delete("/publications/:id", h.DeletePublication)
	r.Post("/publications/:id/retry", h.Retry)
	r.Post("/publications/:id/files", h.Files)
	r.Get("/s/:slug", h.PublicationBySlug)
	r.Put("/publications/:id/like", h.Like)
	r.Delete("/publications/:id/like", h.Unlike)

	r.Put("/profiles/:username/follow", h.Follow)
	r.Delete("/profiles/:username/follow", h.Unfollow)
	r.Get("/suggestions", h.Suggestions)

	r.Put("/profiles/:username/block", l.Block, h.Block)
	r.Delete("/profiles/:username/block", l.Block, h.Unblock)
	r.Get("/blocked", h.Blocked)

	r.Get("/status", h.Status)
	r.Post("/terms-acceptance", h.AcceptTerms)

	r.Get("/publications/:id/comments", h.Comments)
	r.Post("/publications/:id/comments", l.Comment, h.PostComment)
	r.Delete("/comments/:id", h.DeleteComment)

	r.Post("/reports", h.Report)

	r.Get("/publications/:id/covers", h.Covers)
	r.Post("/publications/:id/cover-start", l.Cover, h.StartCover)
}

// socialErrors maps service errors to the status and code of the contract.
// Order matters: the first match wins.
var socialErrors = []struct {
	err     error
	status  int
	code    string
	message i18n.Key
}{
	{social.ErrNotFound, fiber.StatusNotFound, response.CodeNotFound, i18n.KeySocialNotFound},
	{social.ErrNoProfile, fiber.StatusConflict, "no_profile", i18n.KeySocialProfileMissing},
	{social.ErrInvalidUsername, fiber.StatusUnprocessableEntity, "invalid_username", i18n.KeySocialUsernameInvalid},
	{social.ErrUsernameTaken, fiber.StatusConflict, "username_taken", i18n.KeySocialUsernameTaken},
	{social.ErrValidation, fiber.StatusUnprocessableEntity, response.CodeValidationError, i18n.KeySocialValidation},
	{social.ErrOwnership, fiber.StatusForbidden, "not_owner", i18n.KeySocialOwnership},
	{social.ErrSourceNotFound, fiber.StatusNotFound, "source_not_found", i18n.KeySocialSourceNotFound},
	{social.ErrBackingDisabled, fiber.StatusForbidden, "backing_disabled", i18n.KeySocialBackingClosed},
	{social.ErrNoStems, fiber.StatusUnprocessableEntity, "no_stems", i18n.KeySocialNoStems},
	{social.ErrInvalidStatus, fiber.StatusConflict, "invalid_state", i18n.KeySocialBadStatus},
	{social.ErrSelfFollow, fiber.StatusUnprocessableEntity, "self_follow", i18n.KeySocialSelfFollow},
	{social.ErrSelfBlock, fiber.StatusUnprocessableEntity, "self_block", i18n.KeySocialSelfBlock},
	{social.ErrBlockLimit, fiber.StatusUnprocessableEntity, "block_limit", i18n.KeySocialBlockLimit},
	{social.ErrCommentsDisabled, fiber.StatusForbidden, "comments_disabled", i18n.KeySocialCommentsDisabled},
	{social.ErrImportNotPublishable, fiber.StatusUnprocessableEntity, response.CodeValidationError, i18n.KeyImportNotPublishable},
	{social.ErrForbidden, fiber.StatusForbidden, response.CodeForbidden, i18n.KeySocialForbidden},
	{social.ErrSuspended, fiber.StatusForbidden, "discover_suspended", i18n.KeySocialSuspended},
}

// socialError turns a service error into the contract body:
// {"error":{"code","message"}}. A field-level validation error carries its
// own message; the others take the message from the table. An
// unrecognized error becomes 500 SERVICE_ERROR and its detail is only
// written to the log.
func socialError(c *fiber.Ctx, err error) error {
	if errors.Is(err, social.ErrInvalidIdentity) {
		return response.Unauthorized(c, i18n.KeyUnauthenticated)
	}
	var content *social.ContentError
	if errors.As(err, &content) {
		return response.Error(c, fiber.StatusUnprocessableEntity, "inappropriate_content", i18n.KeySocialOffensive,
			fiber.Map{"field": content.Field})
	}
	var v *social.ValidationError
	if errors.As(err, &v) {
		return response.Error(c, fiber.StatusUnprocessableEntity, response.CodeValidationError, v.Key, nil, v.Args...)
	}
	for _, e := range socialErrors {
		if errors.Is(err, e.err) {
			return response.Error(c, e.status, e.code, e.message, nil)
		}
	}
	log.Printf("social: %s %s: %v", c.Method(), c.Route().Path, err)
	return response.Error(c, fiber.StatusInternalServerError, response.CodeServiceError, i18n.KeyInternal, nil)
}

// badBodyError answers an unparseable JSON body: on the social endpoints a
// validation error is 422 VALIDATION_ERROR, not 400.
func badBodyError(c *fiber.Ctx) error {
	return response.Error(c, fiber.StatusUnprocessableEntity, response.CodeValidationError, i18n.KeyInvalidBody, nil)
}
