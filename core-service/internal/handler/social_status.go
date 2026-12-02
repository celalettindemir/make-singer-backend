package handler

import (
	"github.com/gofiber/fiber/v2"
	"github.com/makeasinger/api/internal/i18n"
	"github.com/makeasinger/api/pkg/response"
)

// Status handles GET /api/social/status
func (h *SocialHandler) Status(c *fiber.Ctx) error {
	userID, ok := requestOwner(c)
	if !ok {
		return response.Unauthorized(c, i18n.KeyUnauthenticated)
	}
	st, err := h.service.Status(c.Context(), userID)
	if err != nil {
		return socialError(c, err)
	}
	return response.OK(c, st)
}

// AcceptTerms handles POST /api/social/terms-acceptance
func (h *SocialHandler) AcceptTerms(c *fiber.Ctx) error {
	userID, ok := requestOwner(c)
	if !ok {
		return response.Unauthorized(c, i18n.KeyUnauthenticated)
	}
	var body struct {
		Version string `json:"version"`
	}
	if err := c.BodyParser(&body); err != nil {
		return badBodyError(c)
	}
	if err := h.service.AcceptTerms(c.Context(), userID, body.Version); err != nil {
		return socialError(c, err)
	}
	return response.NoContent(c)
}
