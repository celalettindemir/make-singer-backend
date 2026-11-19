package handler

import (
	"context"
	"errors"

	"github.com/gofiber/fiber/v2"
	"github.com/makeasinger/api/internal/i18n"
	"github.com/makeasinger/api/internal/middleware"
	"github.com/makeasinger/api/internal/social"
	"github.com/makeasinger/api/pkg/response"
)

// AdminModeration is the report review and user moderation service the admin
// API uses (*social.Moderation).
type AdminModeration interface {
	Groups(ctx context.Context, status, cursor string) (*social.ReportGroupPage, error)
	ReportDetail(ctx context.Context, targetType, targetID string) (*social.ReportDetail, error)
	RemoveTarget(ctx context.Context, admin, targetType, targetID, note string) error
	Dismiss(ctx context.Context, admin, targetType, targetID, note string) error
	CloseDeletedTarget(ctx context.Context, admin, targetType, targetID, note string) error
	CleanProfile(ctx context.Context, admin, userID string, resetUsername bool, note string) error
	Suspend(ctx context.Context, admin, userID, note string) error
	Unsuspend(ctx context.Context, admin, userID, note string) error
	UserModeration(ctx context.Context, userID string) (*social.UserModeration, error)
}

// WithModeration enables the report and user moderation routes.
func (h *AdminHandler) WithModeration(m AdminModeration) *AdminHandler {
	h.moderation = m
	return h
}

func (h *AdminHandler) moderationRoutes(r fiber.Router) {
	if h.moderation == nil {
		return
	}
	r.Get("/reports", h.ListReports)
	r.Get("/reports/:targetType/:targetId", h.GetReport)
	r.Post("/reports/:targetType/:targetId/remove", h.noteAction("remove report target", func(c *fiber.Ctx, by, note string) error {
		if c.Params("targetType") == social.TargetProfile {
			return errTargetTypeInvalid
		}
		return h.moderation.RemoveTarget(c.UserContext(), by, c.Params("targetType"), c.Params("targetId"), note)
	}))
	r.Post("/reports/:targetType/:targetId/dismiss", h.noteAction("dismiss reports", func(c *fiber.Ctx, by, note string) error {
		return h.moderation.Dismiss(c.UserContext(), by, c.Params("targetType"), c.Params("targetId"), note)
	}))
	r.Post("/reports/:targetType/:targetId/close", h.noteAction("close reports", func(c *fiber.Ctx, by, note string) error {
		return h.moderation.CloseDeletedTarget(c.UserContext(), by, c.Params("targetType"), c.Params("targetId"), note)
	}))
	r.Post("/reports/:targetType/:targetId/profile-clean", h.CleanReportedProfile)
	r.Get("/users/:id/moderation", h.GetUserModeration)
	r.Post("/users/:id/suspend", h.noteAction("suspend user", func(c *fiber.Ctx, by, note string) error {
		return h.moderation.Suspend(c.UserContext(), by, c.Params("id"), note)
	}))
	r.Post("/users/:id/unsuspend", h.noteAction("unsuspend user", func(c *fiber.Ctx, by, note string) error {
		return h.moderation.Unsuspend(c.UserContext(), by, c.Params("id"), note)
	}))
}

var errTargetTypeInvalid = errors.New("target type invalid for this action")

func validTargetType(t string) bool {
	return t == social.TargetPublication || t == social.TargetComment || t == social.TargetProfile
}

// moderationFailure maps the moderation errors; field names the failed field
// of a validation error.
func moderationFailure(c *fiber.Ctx, op, field string, err error) error {
	switch {
	case errors.Is(err, errTargetTypeInvalid):
		return invalidField(c, "targetType")
	case errors.Is(err, social.ErrNotFound):
		return response.NotFound(c, i18n.KeyAdminNotFound)
	case errors.Is(err, social.ErrNoOpenReports):
		return response.ModerationConflict(c, response.CodeNoOpenReports, i18n.KeyNoOpenReports)
	case errors.Is(err, social.ErrTargetPresent):
		return response.ModerationConflict(c, response.CodeTargetPresent, i18n.KeyTargetPresent)
	case errors.Is(err, social.ErrTargetDeleted):
		return response.ModerationConflict(c, response.CodeTargetDeleted, i18n.KeyTargetDeleted)
	case errors.Is(err, social.ErrValidation):
		return invalidField(c, field)
	}
	return adminFailure(c, op, err)
}

type noteRequest struct {
	Note string `json:"note"`
}

// noteAction builds a handler for an action with a {note?} body that answers
// 200 {}.
func (h *AdminHandler) noteAction(op string, do func(c *fiber.Ctx, by, note string) error) fiber.Handler {
	return func(c *fiber.Ctx) error {
		if tt := c.Params("targetType"); tt != "" && !validTargetType(tt) {
			return response.NotFound(c, i18n.KeyAdminNotFound)
		}
		by := middleware.GetAdminEmail(c)
		if by == "" {
			return response.Unauthorized(c, i18n.KeyUnauthenticated)
		}
		var req noteRequest
		if len(c.Body()) > 0 && !decodeBody(c, &req) {
			return invalidField(c, "body")
		}
		if err := do(c, by, req.Note); err != nil {
			return moderationFailure(c, op, "note", err)
		}
		return response.OK(c, struct{}{})
	}
}

// ListReports handles GET /api/admin/reports.
func (h *AdminHandler) ListReports(c *fiber.Ctx) error {
	status := c.Query("status", "open")
	if status != "open" && status != "closed" {
		return invalidField(c, "status")
	}
	page, err := h.moderation.Groups(c.UserContext(), status, c.Query("cursor"))
	if errors.Is(err, social.ErrValidation) {
		return response.ValidationError(c, i18n.KeyCursorInvalid, map[string]string{"cursor": "invalid"})
	}
	if err != nil {
		return moderationFailure(c, "list reports", "cursor", err)
	}
	return response.OK(c, page)
}

// GetReport handles GET /api/admin/reports/:targetType/:targetId.
func (h *AdminHandler) GetReport(c *fiber.Ctx) error {
	if !validTargetType(c.Params("targetType")) {
		return response.NotFound(c, i18n.KeyAdminNotFound)
	}
	d, err := h.moderation.ReportDetail(c.UserContext(), c.Params("targetType"), c.Params("targetId"))
	if err != nil {
		return moderationFailure(c, "report detail", "targetType", err)
	}
	return response.OK(c, d)
}

type profileCleanRequest struct {
	ResetUsername *bool  `json:"resetUsername"`
	Note          string `json:"note"`
}

// CleanReportedProfile handles POST /api/admin/reports/:targetType/:targetId/profile-clean.
func (h *AdminHandler) CleanReportedProfile(c *fiber.Ctx) error {
	if c.Params("targetType") != social.TargetProfile {
		if !validTargetType(c.Params("targetType")) {
			return response.NotFound(c, i18n.KeyAdminNotFound)
		}
		return invalidField(c, "targetType")
	}
	by := middleware.GetAdminEmail(c)
	if by == "" {
		return response.Unauthorized(c, i18n.KeyUnauthenticated)
	}
	var req profileCleanRequest
	if !decodeBody(c, &req) {
		return invalidField(c, "body")
	}
	if req.ResetUsername == nil {
		return invalidField(c, "resetUsername")
	}
	if err := h.moderation.CleanProfile(c.UserContext(), by, c.Params("targetId"), *req.ResetUsername, req.Note); err != nil {
		return moderationFailure(c, "clean profile", "note", err)
	}
	return response.OK(c, struct{}{})
}

// GetUserModeration handles GET /api/admin/users/:id/moderation.
func (h *AdminHandler) GetUserModeration(c *fiber.Ctx) error {
	u, err := h.moderation.UserModeration(c.UserContext(), c.Params("id"))
	if err != nil {
		return moderationFailure(c, "user moderation", "id", err)
	}
	return response.OK(c, u)
}
