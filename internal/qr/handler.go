package qr

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/platform/httpx"
	"github.com/pairly/fit-backend/internal/platform/validator"
)

// Handler exposes QR meetup endpoints via Gin.
type Handler struct {
	svc *Service
}

// NewHandler creates a new qr Handler.
func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

// Register registers the QR meetup routes under the given v1 group.
func (h *Handler) Register(rg *gin.RouterGroup) {
	meetups := rg.Group("/meetups")
	{
		meetups.GET("/:id/qr", h.getQRImage)
		meetups.POST("/verify", h.verifyQR)
	}
}

// getQRImage returns a QR PNG image for a meetup (attendee only).
//
// @Summary Get meetup QR image
// @Description Returns a PNG QR code image for the meetup
// @Tags meetups
// @Produce image/png
// @Security BearerAuth
// @Param id path string true "Meetup ID"
// @Success 200 {file} binary "PNG image"
// @Failure 403 {object} httpx.AppError
// @Failure 404 {object} httpx.AppError
// @Router /api/v1/meetups/{id}/qr [get]
func (h *Handler) getQRImage(c *gin.Context) {
	userIDStr, _ := c.Get("userID")
	userID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid user id in token")
		return
	}

	meetupIDStr := c.Param("id")
	meetupID, err := uuid.Parse(meetupIDStr)
	if err != nil {
		httpx.BadRequest(c, "invalid meetup id", nil)
		return
	}

	data, token, err := h.svc.GetQRImage(c.Request.Context(), meetupID, userID)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	c.Header("Content-Type", "image/png")
	c.Header("X-QR-Token", token)
	c.Data(http.StatusOK, "image/png", data)
}

// verifyQR verifies a QR token as a host.
//
// @Summary Verify meetup QR
// @Description Host verifies an attendee's QR token
// @Tags meetups
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param request body VerifyQRRequest true "QR token payload"
// @Success 200 {object} QRResponse
// @Failure 403 {object} httpx.AppError
// @Failure 404 {object} httpx.AppError
// @Router /api/v1/meetups/verify [post]
func (h *Handler) verifyQR(c *gin.Context) {
	hostIDStr, _ := c.Get("userID")
	hostID, err := uuid.Parse(hostIDStr.(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid user id in token")
		return
	}

	var req VerifyQRRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	resp, err := h.svc.VerifyQR(c.Request.Context(), hostID, req.QRToken)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.OK(c, resp)
}

var _ = http.StatusOK