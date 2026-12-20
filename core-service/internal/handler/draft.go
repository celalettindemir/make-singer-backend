package handler

import (
	"errors"

	"github.com/go-playground/validator/v10"
	"github.com/gofiber/fiber/v2"
	"github.com/makeasinger/api/internal/i18n"
	"github.com/makeasinger/api/internal/model"
	"github.com/makeasinger/api/internal/service"
	"github.com/makeasinger/api/pkg/response"
)

// DraftHandler serves POST /api/songs/draft (spec 19 section 5.1). A draft
// is free: the handler never touches credits.
type DraftHandler struct {
	service   *service.DraftService
	validator *validator.Validate
}

func NewDraftHandler(svc *service.DraftService, v *validator.Validate) *DraftHandler {
	return &DraftHandler{service: svc, validator: v}
}

// Create handles POST /api/songs/draft
// @Summary      Draft a quick song
// @Description  Picks title, genre, instruments, density and groove from an idea, or splits pasted lyrics into sections. The length is the optional request field structure (the user picks it; absent, the AI picks). Free. Never fails for an AI reason: source is "fallback" then.
// @Tags         Songs
// @Accept       json
// @Produce      json
// @Param        request body model.SongDraftRequest true "Draft request"
// @Success      200 {object} model.SongDraft
// @Failure      400 {object} response.ErrorResponse
// @Failure      401 {object} response.ErrorResponse
// @Failure      429 {object} response.ErrorResponse
// @Security     BearerAuth
// @Router       /api/songs/draft [post]
func (h *DraftHandler) Create(c *fiber.Ctx) error {
	if _, ok := requestOwner(c); !ok {
		return response.Unauthorized(c, i18n.KeyUnauthenticated)
	}
	var req model.SongDraftRequest
	if err := c.BodyParser(&req); err != nil {
		return response.ValidationError(c, i18n.KeyInvalidBody, nil)
	}
	out, err := h.service.Draft(c.UserContext(), &req)
	if err != nil {
		var inv *service.DraftInvalidError
		if errors.As(err, &inv) {
			return response.ValidationError(c, i18n.KeyValidationFailed, inv.Details)
		}
		return response.Error(c, fiber.StatusInternalServerError, response.CodeServiceError, i18n.KeyInternal, nil)
	}
	return c.JSON(out)
}
