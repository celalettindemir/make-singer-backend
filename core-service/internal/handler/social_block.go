package handler

import (
	"github.com/gofiber/fiber/v2"
	"github.com/makeasinger/api/internal/i18n"
	"github.com/makeasinger/api/pkg/response"
)

// Block handles PUT /api/social/profiles/:username/block
func (h *SocialHandler) Block(c *fiber.Ctx) error {
	return h.setBlock(c, true)
}

// Unblock handles DELETE /api/social/profiles/:username/block
func (h *SocialHandler) Unblock(c *fiber.Ctx) error {
	return h.setBlock(c, false)
}

func (h *SocialHandler) setBlock(c *fiber.Ctx, block bool) error {
	userID, ok := requestOwner(c)
	if !ok {
		return response.Unauthorized(c, i18n.KeyUnauthenticated)
	}
	if err := h.service.SetBlock(c.Context(), userID, c.Params("username"), block); err != nil {
		return socialError(c, err)
	}
	return response.NoContent(c)
}

// Blocked handles GET /api/social/blocked?cursor=
func (h *SocialHandler) Blocked(c *fiber.Ctx) error {
	userID, ok := requestOwner(c)
	if !ok {
		return response.Unauthorized(c, i18n.KeyUnauthenticated)
	}
	page, err := h.service.Blocked(c.Context(), userID, c.Query("cursor"))
	if err != nil {
		return socialError(c, err)
	}
	return response.OK(c, page)
}
