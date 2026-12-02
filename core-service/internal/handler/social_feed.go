package handler

import (
	"github.com/gofiber/fiber/v2"
	"github.com/makeasinger/api/internal/i18n"
	"github.com/makeasinger/api/internal/social"
	"github.com/makeasinger/api/pkg/response"
)

// Feed handles GET /api/social/feed?tab=for-you|takip|yeni&cursor=&limit=
func (h *SocialHandler) Feed(c *fiber.Ctx) error {
	userID, ok := requestOwner(c)
	if !ok {
		return response.Unauthorized(c, i18n.KeyUnauthenticated)
	}
	page, err := h.service.Feed(c.Context(), userID, c.Query("tab"), c.Query("cursor"), social.PageSize(c.Query("limit")))
	if err != nil {
		return socialError(c, err)
	}
	return response.OK(c, page)
}

// ProfilePublications handles GET /api/social/profiles/:username/publications?kind=songs|covers
func (h *SocialHandler) ProfilePublications(c *fiber.Ctx) error {
	userID, ok := requestOwner(c)
	if !ok {
		return response.Unauthorized(c, i18n.KeyUnauthenticated)
	}
	page, err := h.service.ProfilePublications(c.Context(), userID, c.Params("username"), c.Query("kind"),
		c.Query("cursor"), social.PageSize(c.Query("limit")))
	if err != nil {
		return socialError(c, err)
	}
	return response.OK(c, page)
}

// Like handles PUT /api/social/publications/:id/like
func (h *SocialHandler) Like(c *fiber.Ctx) error {
	return h.setLike(c, true)
}

// Unlike handles DELETE /api/social/publications/:id/like
func (h *SocialHandler) Unlike(c *fiber.Ctx) error {
	return h.setLike(c, false)
}

func (h *SocialHandler) setLike(c *fiber.Ctx, like bool) error {
	userID, ok := requestOwner(c)
	if !ok {
		return response.Unauthorized(c, i18n.KeyUnauthenticated)
	}
	likeStatus, err := h.service.SetLike(c.Context(), userID, c.Params("id"), like)
	if err != nil {
		return socialError(c, err)
	}
	return response.OK(c, likeStatus)
}
