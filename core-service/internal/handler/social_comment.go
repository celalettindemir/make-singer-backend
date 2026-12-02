package handler

import (
	"github.com/gofiber/fiber/v2"
	"github.com/makeasinger/api/internal/i18n"
	"github.com/makeasinger/api/internal/social"
	"github.com/makeasinger/api/pkg/response"
)

// Comments handles GET /api/social/publications/:id/comments (paginated).
func (h *SocialHandler) Comments(c *fiber.Ctx) error {
	userID, ok := requestOwner(c)
	if !ok {
		return response.Unauthorized(c, i18n.KeyUnauthenticated)
	}
	page, err := h.service.Comments(c.Context(), userID, c.Params("id"), c.Query("cursor"), social.PageSize(c.Query("limit")))
	if err != nil {
		return socialError(c, err)
	}
	return response.OK(c, page)
}

// PostComment handles POST /api/social/publications/:id/comments (201 Comment).
// The per-user per-minute limit (429 RATE_LIMITED) is applied on the route.
func (h *SocialHandler) PostComment(c *fiber.Ctx) error {
	userID, ok := requestOwner(c)
	if !ok {
		return response.Unauthorized(c, i18n.KeyUnauthenticated)
	}
	var input social.CommentInput
	if err := c.BodyParser(&input); err != nil {
		return badBodyError(c)
	}
	comment, err := h.service.PostComment(c.Context(), userID, c.Params("id"), input)
	if err != nil {
		return socialError(c, err)
	}
	return response.Created(c, comment)
}

// DeleteComment handles DELETE /api/social/comments/:id (204).
func (h *SocialHandler) DeleteComment(c *fiber.Ctx) error {
	userID, ok := requestOwner(c)
	if !ok {
		return response.Unauthorized(c, i18n.KeyUnauthenticated)
	}
	if err := h.service.DeleteComment(c.Context(), userID, c.Params("id")); err != nil {
		return socialError(c, err)
	}
	return response.NoContent(c)
}
