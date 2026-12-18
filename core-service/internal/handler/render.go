package handler

import (
	"errors"
	"regexp"
	"strings"

	"github.com/go-playground/validator/v10"
	"github.com/gofiber/fiber/v2"
	"github.com/makeasinger/api/internal/credit"
	"github.com/makeasinger/api/internal/i18n"
	"github.com/makeasinger/api/internal/model"
	"github.com/makeasinger/api/internal/service"
	"github.com/makeasinger/api/pkg/response"
)

type RenderHandler struct {
	service   *service.RenderService
	validator *validator.Validate
}

func NewRenderHandler(svc *service.RenderService, v *validator.Validate) *RenderHandler {
	return &RenderHandler{
		service:   svc,
		validator: v,
	}
}

// Start handles POST /api/render/start
// @Summary      Start render job
// @Description  Start an asynchronous render job for a song arrangement
// @Tags         Render
// @Accept       json
// @Produce      json
// @Param        request body model.RenderStartRequest true "Render start request"
// @Success      202 {object} model.RenderStartResponse
// @Failure      400 {object} response.ErrorResponse
// @Failure      401 {object} response.ErrorResponse
// @Failure      402 {object} response.ErrorResponse
// @Failure      404 {object} response.ErrorResponse
// @Failure      429 {object} response.ErrorResponse
// @Failure      500 {object} response.ErrorResponse
// @Security     BearerAuth
// @Router       /api/render/start [post]
func (h *RenderHandler) Start(c *fiber.Ctx) error {
	userID, ok := requestOwner(c)
	if !ok {
		return response.Unauthorized(c, i18n.KeyUnauthenticated)
	}

	var req model.RenderStartRequest
	if err := c.BodyParser(&req); err != nil {
		return response.ValidationError(c, i18n.KeyInvalidBody, nil)
	}

	// The title is trimmed before its 80-character limit applies.
	if req.Vocal != nil {
		req.Vocal.Title = strings.TrimSpace(req.Vocal.Title)
	}

	if err := h.validator.Struct(&req); err != nil {
		return response.ValidationError(c, i18n.KeyValidationFailed, formatValidationErrors(err))
	}

	result, err := h.service.StartRender(c.Context(), userID, &req)
	if err != nil {
		if errors.Is(err, model.ErrInvalidStemSettings) {
			return response.ValidationError(c, i18n.KeyStemSettingsInvalid, nil)
		}
		if errors.Is(err, model.ErrInvalidLyrics) {
			return response.ValidationError(c, i18n.KeyGuideLyricsInvalid, nil)
		}
		if errors.Is(err, service.ErrHumNotFound) {
			return response.NotFound(c, i18n.KeyHumNotFound)
		}
		if errors.Is(err, service.ErrHumNeedsVocal) {
			return response.ValidationError(c, i18n.KeyHumNeedsLyrics, nil)
		}
		if errors.Is(err, service.ErrPlanRequired) {
			return response.PlanRequired(c, string(credit.TierPro))
		}
		var insufficient *credit.InsufficientError
		if errors.As(err, &insufficient) {
			return response.InsufficientCredits(c, insufficient.Required, insufficient.Balance, insufficient.Debt)
		}
		return internalError(c, err)
	}

	return response.Accepted(c, result)
}

// Status handles GET /api/render/status/:jobId
// @Summary      Get render job status
// @Description  Get the current status and progress of a render job
// @Tags         Render
// @Produce      json
// @Param        jobId path string true "Job ID"
// @Success      200 {object} model.RenderStatusResponse
// @Failure      400 {object} response.ErrorResponse
// @Failure      401 {object} response.ErrorResponse
// @Failure      404 {object} response.ErrorResponse
// @Failure      500 {object} response.ErrorResponse
// @Security     BearerAuth
// @Router       /api/render/status/{jobId} [get]
func (h *RenderHandler) Status(c *fiber.Ctx) error {
	userID, ok := requestOwner(c)
	if !ok {
		return response.Unauthorized(c, i18n.KeyUnauthenticated)
	}

	jobID := c.Params("jobId")
	if jobID == "" {
		return response.ValidationError(c, i18n.KeyJobIDRequired, nil)
	}

	result, err := h.service.GetStatus(c.Context(), userID, jobID)
	if err != nil {
		if errors.Is(err, service.ErrJobNotFound) {
			return response.NotFound(c, i18n.KeyJobNotFound)
		}
		return internalError(c, err)
	}

	return response.OK(c, result)
}

// Result handles GET /api/render/result/:jobId
// @Summary      Get render job result
// @Description  Get the result of a completed render job including stems
// @Tags         Render
// @Produce      json
// @Param        jobId path string true "Job ID"
// @Success      200 {object} model.RenderResultResponse
// @Failure      400 {object} response.ErrorResponse
// @Failure      401 {object} response.ErrorResponse
// @Failure      404 {object} response.ErrorResponse
// @Failure      500 {object} response.ErrorResponse
// @Security     BearerAuth
// @Router       /api/render/result/{jobId} [get]
func (h *RenderHandler) Result(c *fiber.Ctx) error {
	userID, ok := requestOwner(c)
	if !ok {
		return response.Unauthorized(c, i18n.KeyUnauthenticated)
	}

	jobID := c.Params("jobId")
	if jobID == "" {
		return response.ValidationError(c, i18n.KeyJobIDRequired, nil)
	}

	result, err := h.service.GetResult(c.Context(), userID, jobID)
	if err != nil {
		if errors.Is(err, service.ErrJobNotFound) {
			return response.NotFound(c, i18n.KeyJobNotFound)
		}
		if errors.Is(err, service.ErrJobNotCompleted) {
			return response.ValidationError(c, i18n.KeyJobNotCompleted, nil)
		}
		return internalError(c, err)
	}

	return response.OK(c, result)
}

// Cancel handles POST /api/render/cancel/:jobId
// @Summary      Cancel render job
// @Description  Cancel a running or queued render job
// @Tags         Render
// @Produce      json
// @Param        jobId path string true "Job ID"
// @Success      200 {object} model.RenderCancelResponse
// @Failure      400 {object} response.ErrorResponse
// @Failure      401 {object} response.ErrorResponse
// @Failure      404 {object} response.ErrorResponse
// @Failure      500 {object} response.ErrorResponse
// @Security     BearerAuth
// @Router       /api/render/cancel/{jobId} [post]
func (h *RenderHandler) Cancel(c *fiber.Ctx) error {
	userID, ok := requestOwner(c)
	if !ok {
		return response.Unauthorized(c, i18n.KeyUnauthenticated)
	}

	jobID := c.Params("jobId")
	if jobID == "" {
		return response.ValidationError(c, i18n.KeyJobIDRequired, nil)
	}

	result, err := h.service.CancelRender(c.Context(), userID, jobID)
	if err != nil {
		if errors.Is(err, service.ErrJobNotFound) {
			return response.NotFound(c, i18n.KeyJobNotFound)
		}
		if errors.Is(err, service.ErrJobAlreadyCompleted) {
			return response.ValidationError(c, i18n.KeyJobAlreadyCompleted, nil)
		}
		return internalError(c, err)
	}

	return response.OK(c, result)
}

var lyricsHashPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// QuoteAlternate handles GET /api/render/alternate/:jobId
// @Summary      Quote the first extra version of a render
// @Description  Says whether the unused second Suno track of a paid mix+vocal render is offered, and at what price. Spends nothing.
// @Tags         Render
// @Produce      json
// @Param        jobId path string true "Source render job ID"
// @Param        lyricsHash query string true "SHA-256 hex of the current canonical lyrics"
// @Success      200 {object} model.RenderAlternateQuote
// @Failure      400 {object} response.ErrorResponse
// @Failure      401 {object} response.ErrorResponse
// @Failure      404 {object} response.ErrorResponse
// @Failure      500 {object} response.ErrorResponse
// @Security     BearerAuth
// @Router       /api/render/alternate/{jobId} [get]
func (h *RenderHandler) QuoteAlternate(c *fiber.Ctx) error {
	userID, ok := requestOwner(c)
	if !ok {
		return response.Unauthorized(c, i18n.KeyUnauthenticated)
	}
	jobID := c.Params("jobId")
	if jobID == "" {
		return response.ValidationError(c, i18n.KeyJobIDRequired, nil)
	}
	hash := c.Query("lyricsHash")
	if !lyricsHashPattern.MatchString(hash) {
		return response.ValidationError(c, i18n.KeyValidationFailed, map[string]string{"lyricsHash": "pattern"})
	}
	quote, err := h.service.QuoteAlternate(c.Context(), userID, jobID, hash)
	if err != nil {
		if errors.Is(err, service.ErrJobNotFound) {
			return response.NotFound(c, i18n.KeyJobNotFound)
		}
		return internalError(c, err)
	}
	return response.OK(c, quote)
}

// StartAlternate handles POST /api/render/alternate/:jobId
// @Summary      Start the first extra version of a render
// @Description  Separates the unused second Suno track of the source render (no new generation) and debits costs.render.alternate before the job exists.
// @Tags         Render
// @Accept       json
// @Produce      json
// @Param        jobId path string true "Source render job ID"
// @Param        request body model.RenderAlternateRequest true "Alternate request"
// @Success      202 {object} model.RenderStartResponse
// @Failure      400 {object} response.ErrorResponse
// @Failure      401 {object} response.ErrorResponse
// @Failure      402 {object} response.ErrorResponse
// @Failure      404 {object} response.ErrorResponse
// @Failure      409 {object} response.ErrorResponse
// @Failure      429 {object} response.ErrorResponse
// @Failure      500 {object} response.ErrorResponse
// @Security     BearerAuth
// @Router       /api/render/alternate/{jobId} [post]
func (h *RenderHandler) StartAlternate(c *fiber.Ctx) error {
	userID, ok := requestOwner(c)
	if !ok {
		return response.Unauthorized(c, i18n.KeyUnauthenticated)
	}
	jobID := c.Params("jobId")
	if jobID == "" {
		return response.ValidationError(c, i18n.KeyJobIDRequired, nil)
	}
	var req model.RenderAlternateRequest
	if err := c.BodyParser(&req); err != nil {
		return response.ValidationError(c, i18n.KeyInvalidBody, nil)
	}
	req.ProjectName = strings.TrimSpace(req.ProjectName)
	if err := h.validator.Struct(&req); err != nil {
		return response.ValidationError(c, i18n.KeyValidationFailed, formatValidationErrors(err))
	}
	if !lyricsHashPattern.MatchString(req.LyricsHash) {
		return response.ValidationError(c, i18n.KeyValidationFailed, map[string]string{"lyricsHash": "pattern"})
	}

	result, err := h.service.StartAlternate(c.Context(), userID, jobID, &req)
	if err != nil {
		if errors.Is(err, service.ErrJobNotFound) {
			return response.NotFound(c, i18n.KeyJobNotFound)
		}
		var unavailable service.ErrAlternateUnavailable
		if errors.As(err, &unavailable) {
			return response.AlternateUnavailable(c, unavailable.Reason, unavailable.Cost)
		}
		var insufficient *credit.InsufficientError
		if errors.As(err, &insufficient) {
			return response.InsufficientCredits(c, insufficient.Required, insufficient.Balance, insufficient.Debt)
		}
		return internalError(c, err)
	}
	return response.Accepted(c, result)
}
