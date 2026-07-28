package coach

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/domain"
	"github.com/pairly/fit-backend/internal/platform/httpx"
	"github.com/pairly/fit-backend/internal/platform/validator"
)

// Handler exposes coach endpoints via Gin.
type Handler struct {
	svc ServiceI
}

// NewHandler creates a new coach Handler.
func NewHandler(svc ServiceI) *Handler {
	return &Handler{svc: svc}
}

// Register registers the coach routes.
func (h *Handler) Register(rg *gin.RouterGroup) {
	coaches := rg.Group("/coaches")
	{
		coaches.GET("", h.list)
		coaches.GET("/:id", h.get)
		coaches.GET("/:id/packages", h.listCoachPackages)
		coaches.GET("/me/packages", h.listMyPackages)
		coaches.PATCH("/me", h.updateProfile)
		coaches.PUT("/me/availability", h.setAvailability)
		coaches.POST("/me/packages", h.createPackage)
		coaches.PATCH("/me/packages/:package_id", h.updatePackage)
		coaches.DELETE("/me/packages/:package_id", h.deletePackage)
	}
}

// list handles GET /api/v1/coaches.
func (h *Handler) list(c *gin.Context) {
	specialty := c.Query("specialty")
	sessionMode := c.Query("session_mode")
	var maxPrice *int
	if mp := c.Query("max_price"); mp != "" {
		v, err := strconv.Atoi(mp)
		if err == nil {
			maxPrice = &v
		}
	}

	limit := 20
	if v, err := strconv.Atoi(c.Query("limit")); err == nil && v > 0 {
		limit = v
	}
	if limit > 100 {
		limit = 100
	}
	offset := 0
	if v, err := strconv.Atoi(c.Query("offset")); err == nil && v > 0 {
		offset = v
	}

	coaches, err := h.svc.ListCoaches(c.Request.Context(), specialty, sessionMode, maxPrice, limit, offset)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": coaches, "meta": gin.H{"limit": limit, "offset": offset}})
}

// get handles GET /api/v1/coaches/:id.
func (h *Handler) get(c *gin.Context) {
	idStr := c.Param("id")
	coachID, err := uuid.Parse(idStr)
	if err != nil {
		httpx.BadRequest(c, "invalid coach id", nil)
		return
	}

	profile, err := h.svc.GetProfile(c.Request.Context(), coachID)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	if profile == nil {
		httpx.NotFound(c, "coach not found")
		return
	}
	httpx.OK(c, profile)
}

// updateProfile handles PATCH /api/v1/coaches/me.
func (h *Handler) updateProfile(c *gin.Context) {
	role, _ := c.Get("userRole")
	if r, ok := role.(domain.Role); !ok || r != domain.RoleCoach {
		httpx.Forbidden(c, "must be a coach")
		return
	}

	userIDStr, _ := c.Get("userID")
	coachID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid user id in token")
		return
	}

	var req UpdateProfileRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	if err := h.svc.UpdateProfile(c.Request.Context(), coachID, req); err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.NoContent(c)
}

// setAvailability handles PUT /api/v1/coaches/me/availability.
func (h *Handler) setAvailability(c *gin.Context) {
	role, _ := c.Get("userRole")
	if r, ok := role.(domain.Role); !ok || r != domain.RoleCoach {
		httpx.Forbidden(c, "must be a coach")
		return
	}

	userIDStr, _ := c.Get("userID")
	coachID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid user id in token")
		return
	}

	var req SetAvailabilityRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	if err := h.svc.SetAvailability(c.Request.Context(), coachID, req); err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.NoContent(c)
}

// listCoachPackages handles GET /api/v1/coaches/:id/packages.
//
// @Summary List a coach's published packages
// @Description Published packages only. Always 200 []; never 404, even for a nonexistent coach id.
// @Tags coach
// @Produce json
// @Security BearerAuth
// @Param id path string true "Coach ID"
// @Success 200 {object} object "{"data": []CoachPackageResponse}"
// @Router /coaches/{id}/packages [get]
func (h *Handler) listCoachPackages(c *gin.Context) {
	coachID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.BadRequest(c, "invalid coach id", nil)
		return
	}
	pkgs, err := h.svc.ListPublishedPackages(c.Request.Context(), coachID)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.OK(c, pkgs)
}

// listMyPackages handles GET /api/v1/coaches/me/packages.
//
// @Summary List my own packages
// @Description Coach-only. Includes unpublished packages.
// @Tags coach
// @Produce json
// @Security BearerAuth
// @Success 200 {object} object "{"data": []CoachPackageResponse}"
// @Failure 403 {object} httpx.AppError
// @Router /coaches/me/packages [get]
func (h *Handler) listMyPackages(c *gin.Context) {
	role, _ := c.Get("userRole")
	if r, ok := role.(domain.Role); !ok || r != domain.RoleCoach {
		httpx.Forbidden(c, "must be a coach")
		return
	}
	coachID, err := uuid.Parse(c.MustGet("userID").(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid user id in token")
		return
	}
	pkgs, err := h.svc.ListMyPackages(c.Request.Context(), coachID)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.OK(c, pkgs)
}

// createPackage handles POST /api/v1/coaches/me/packages.
//
// @Summary Create a training package
// @Tags coach
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param body body CreateCoachPackageRequest true "Package"
// @Success 201 {object} CoachPackageResponse
// @Failure 403 {object} httpx.AppError
// @Failure 422 {object} httpx.AppError
// @Router /coaches/me/packages [post]
func (h *Handler) createPackage(c *gin.Context) {
	role, _ := c.Get("userRole")
	if r, ok := role.(domain.Role); !ok || r != domain.RoleCoach {
		httpx.Forbidden(c, "must be a coach")
		return
	}
	coachID, err := uuid.Parse(c.MustGet("userID").(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid user id in token")
		return
	}

	var req CreateCoachPackageRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	pkg, err := h.svc.CreatePackage(c.Request.Context(), coachID, req)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.Created(c, pkg)
}

// updatePackage handles PATCH /api/v1/coaches/me/packages/:package_id.
//
// @Summary Update a training package
// @Description 404 (not 403) when package_id doesn't exist or isn't owned by the caller.
// @Tags coach
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param package_id path string true "Package ID"
// @Param body body UpdateCoachPackageRequest true "Fields to update"
// @Success 200 {object} CoachPackageResponse
// @Failure 403 {object} httpx.AppError
// @Failure 404 {object} httpx.AppError
// @Failure 422 {object} httpx.AppError
// @Router /coaches/me/packages/{package_id} [patch]
func (h *Handler) updatePackage(c *gin.Context) {
	role, _ := c.Get("userRole")
	if r, ok := role.(domain.Role); !ok || r != domain.RoleCoach {
		httpx.Forbidden(c, "must be a coach")
		return
	}
	coachID, err := uuid.Parse(c.MustGet("userID").(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid user id in token")
		return
	}
	packageID, err := uuid.Parse(c.Param("package_id"))
	if err != nil {
		httpx.BadRequest(c, "invalid package id", nil)
		return
	}

	var req UpdateCoachPackageRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	pkg, err := h.svc.UpdatePackage(c.Request.Context(), coachID, packageID, req)
	if err != nil {
		if errors.Is(err, ErrPackageNotFound) {
			httpx.NotFound(c, "package not found")
			return
		}
		httpx.WriteError(c, err)
		return
	}
	httpx.OK(c, pkg)
}

// deletePackage handles DELETE /api/v1/coaches/me/packages/:package_id.
//
// @Summary Delete a training package
// @Description Idempotent — 204 regardless of whether the package existed or was owned by the caller.
// @Tags coach
// @Security BearerAuth
// @Param package_id path string true "Package ID"
// @Success 204
// @Failure 403 {object} httpx.AppError
// @Router /coaches/me/packages/{package_id} [delete]
func (h *Handler) deletePackage(c *gin.Context) {
	role, _ := c.Get("userRole")
	if r, ok := role.(domain.Role); !ok || r != domain.RoleCoach {
		httpx.Forbidden(c, "must be a coach")
		return
	}
	coachID, err := uuid.Parse(c.MustGet("userID").(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid user id in token")
		return
	}
	packageID, err := uuid.Parse(c.Param("package_id"))
	if err != nil {
		httpx.BadRequest(c, "invalid package id", nil)
		return
	}

	if err := h.svc.DeletePackage(c.Request.Context(), coachID, packageID); err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.NoContent(c)
}

// Compile-time interface check
var _ = http.StatusOK