package user

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/platform/httpx"
	"github.com/pairly/fit-backend/internal/platform/validator"
)

// Handler exposes user profile endpoints via Gin.
type Handler struct {
	svc *Service
}

// NewHandler creates a new user Handler.
func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

// writeUserError translates user domain sentinels to httpx errors.
func writeUserError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, ErrPhotoLimitReached), errors.Is(err, ErrInvalidContentType):
		httpx.WriteError(c, httpx.ErrValidation)
	default:
		httpx.WriteError(c, err)
	}
}

// Register registers the user routes under the given v1 group.
func (h *Handler) Register(rg *gin.RouterGroup) {
	// Self-deletion — top-level /users/me
	users := rg.Group("/users")
	{
		users.DELETE("/me", h.deleteMe)
	}

	// Onboarding
	onboarding := rg.Group("/onboarding")
	{
		onboarding.POST("/profile", h.onboardingProfile)
		onboarding.POST("/interests", h.onboardingInterests)
		onboarding.POST("/timings", h.onboardingTimings)
		onboarding.POST("/goals", h.onboardingGoals)
		onboarding.POST("/photos", h.onboardingPhotos)
		onboarding.POST("/complete", h.onboardingComplete)
	}

	// Profile
	profile := rg.Group("/profile")
	profile.Use() // authenticated routes below
	{
		profile.GET("/me", h.getMe)
		profile.PATCH("/me", h.patchMe)
		profile.PUT("/me/location", h.putLocation)
		profile.PATCH("/me/women-only", h.patchWomenOnly)
		profile.GET("/:id", h.getProfile)
		profile.POST("/me/photos/presign", h.presignPhotoUpload)
		profile.DELETE("/me/photos/:photoId", h.deletePhoto)
		profile.PATCH("/me/photos/reorder", h.reorderPhotos)
	}

	// Interests (public)
	rg.GET("/interests", h.getInterests)
}

// deleteMe handles DELETE /api/v1/users/me.
//
// @Summary      Delete own account
// @Description  Soft-deletes the authenticated user's account (App Store / Play Store compliance). Sets deleted_at, nulls email and phone, revokes all refresh tokens. Idempotent: re-calling on an already-deleted account returns 204. Hard-delete cascade across Supabase is deferred — see deferred features doc.
// @Tags         users
// @Security     BearerAuth
// @Success      204
// @Failure      401  {object}  httpx.AppError
// @Router       /users/me [delete]
func (h *Handler) deleteMe(c *gin.Context) {
	userIDStr, _ := c.Get("userID")
	userID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid user id in token")
		return
	}

	if err := h.svc.DeleteAccount(c.Request.Context(), userID); err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.NoContent(c)
}

func (h *Handler) getUserID(c *gin.Context) (uuid.UUID, string, error) {
	userIDValue, ok := c.Get("userID")
	if !ok {
		return uuid.Nil, "", httpx.ErrUnauthorized
	}
	userIDStr, ok := userIDValue.(string)
	if !ok {
		return uuid.Nil, "", httpx.ErrUnauthorized
	}
	userID, err := uuid.Parse(userIDStr)
	if err != nil {
		return uuid.Nil, "", httpx.ErrUnauthorized
	}
	verifiedGender, _ := c.Get("genderVerified")
	gv, ok := verifiedGender.(bool)
	if !ok {
		return uuid.Nil, "", httpx.ErrUnauthorized
	}
	var genderStr string
	if gv {
		// We'll get actual gender from context or user record
		genderStr = "verified"
	}
	return userID, genderStr, nil
}

// onboardingProfile handles POST /onboarding/profile.
func (h *Handler) onboardingProfile(c *gin.Context) {
	userID, _, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	var req OnboardingProfileRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	if err := h.svc.UpdateProfile(c.Request.Context(), userID, &req); err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.NoContent(c)
}

// onboardingInterests handles POST /onboarding/interests.
func (h *Handler) onboardingInterests(c *gin.Context) {
	userID, _, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	var req InterestsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	if err := h.svc.SetInterests(c.Request.Context(), userID, req.InterestIDs); err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.NoContent(c)
}

// onboardingTimings handles POST /onboarding/timings.
func (h *Handler) onboardingTimings(c *gin.Context) {
	userID, _, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	var req TimingsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	if err := h.svc.SetWorkoutTimings(c.Request.Context(), userID, req.Slots); err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.NoContent(c)
}

// onboardingGoals handles POST /onboarding/goals.
func (h *Handler) onboardingGoals(c *gin.Context) {
	userID, _, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	var req GoalsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	if err := h.svc.SetFitnessGoals(c.Request.Context(), userID, req.Goals); err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.NoContent(c)
}

// onboardingPhotos handles POST /onboarding/photos.
func (h *Handler) onboardingPhotos(c *gin.Context) {
	userID, _, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	var req PhotoUploadRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	if err := h.svc.AddPhoto(c.Request.Context(), userID, req.URL, req.Position); err != nil {
		writeUserError(c, err)
		return
	}
	httpx.NoContent(c)
}

// presignPhotoUpload handles POST /profile/me/photos/presign.
//
//	@Summary		Presign profile photo upload URL
//	@Description	Returns a presigned URL for uploading a profile photo to Supabase Storage.
//	@Description	Mobile PUTs bytes directly to upload_url, then passes public_url to POST /onboarding/photos.
//	@Tags			profile
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		PhotoPresignRequest	true	"Presign request"
//	@Success		200		{object}	PhotoPresignResponse
//	@Failure		400		{object}	httpx.AppError
//	@Failure		401		{object}	httpx.AppError
//	@Failure		422		{object}	httpx.AppError
//	@Failure		500		{object}	httpx.AppError
//	@Router			/profile/me/photos/presign [post]
func (h *Handler) presignPhotoUpload(c *gin.Context) {
	userID, _, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	var req PhotoPresignRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	resp, err := h.svc.PresignPhotoUpload(c.Request.Context(), userID, req.ContentType)
	if err != nil {
		writeUserError(c, err)
		return
	}

	httpx.OK(c, resp)
}

// onboardingComplete handles POST /onboarding/complete.
func (h *Handler) onboardingComplete(c *gin.Context) {
	userID, _, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	if err := h.svc.CompleteOnboarding(c.Request.Context(), userID); err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.NoContent(c)
}

// getMe handles GET /profile/me.
func (h *Handler) getMe(c *gin.Context) {
	userIDStr, _ := c.Get("userID")
	userID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid user id in token")
		return
	}
	verifiedGender, _ := c.Get("genderVerified")
	gv, ok := verifiedGender.(bool)
	if !ok {
		httpx.Unauthorized(c, "invalid gender verified flag")
		return
	}
	var genderStr string
	if gv {
		// We need to fetch the actual verified gender from user record
		// For now, pass a placeholder and let the service handle it
		genderStr = "verified"
	}

	resp, err := h.svc.GetProfile(c.Request.Context(), userID, genderStr)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			httpx.NotFound(c, "profile not found")
			return
		}
		httpx.WriteError(c, err)
		return
	}
	httpx.OK(c, resp)
}

// patchMe handles PATCH /profile/me.
func (h *Handler) patchMe(c *gin.Context) {
	userID, _, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	var req OnboardingProfileRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	if err := h.svc.UpdateProfile(c.Request.Context(), userID, &req); err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.NoContent(c)
}

// putLocation handles PUT /profile/me/location.
func (h *Handler) putLocation(c *gin.Context) {
	userID, _, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	var req LocationRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	if err := h.svc.SetLocation(c.Request.Context(), userID, req.Lat, req.Lng); err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.NoContent(c)
}

// patchWomenOnly handles PATCH /profile/me/women-only.
func (h *Handler) patchWomenOnly(c *gin.Context) {
	userIDStr, _ := c.Get("userID")
	userID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid user id in token")
		return
	}

	var req WomenOnlyModeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}

	if err := h.svc.SetWomenOnlyMode(c.Request.Context(), userID, req.Enabled); err != nil {
		if errors.Is(err, ErrForbidden) {
			httpx.Forbidden(c, "women-only mode is only available for female users")
			return
		}
		httpx.WriteError(c, err)
		return
	}
	httpx.NoContent(c)
}

// getProfile handles GET /profile/:id.
func (h *Handler) getProfile(c *gin.Context) {
	viewerIDStr, _ := c.Get("userID")
	viewerID, err := uuid.Parse(viewerIDStr.(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid user id in token")
		return
	}

	targetIDStr := c.Param("id")
	targetID, err := uuid.Parse(targetIDStr)
	if err != nil {
		httpx.BadRequest(c, "invalid target user id", nil)
		return
	}

	resp, err := h.svc.GetPublicProfile(c.Request.Context(), viewerID, targetID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			httpx.NotFound(c, "profile not found")
			return
		}
		httpx.WriteError(c, err)
		return
	}
	httpx.OK(c, resp)
}

// deletePhoto handles DELETE /profile/me/photos/:photoId.
func (h *Handler) deletePhoto(c *gin.Context) {
	userID, _, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	photoIDStr := c.Param("photoId")
	photoID, err := uuid.Parse(photoIDStr)
	if err != nil {
		httpx.BadRequest(c, "invalid photo id", nil)
		return
	}

	if err := h.svc.DeletePhoto(c.Request.Context(), photoID, userID); err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.NoContent(c)
}

// reorderPhotos handles PATCH /profile/me/photos/reorder.
func (h *Handler) reorderPhotos(c *gin.Context) {
	userID, _, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}

	var req []PhotoReorderRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	positions := make(map[uuid.UUID]int)
	for _, item := range req {
		positions[item.PhotoID] = item.Position
	}

	if err := h.svc.ReorderPhotos(c.Request.Context(), userID, positions); err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.NoContent(c)
}

// getInterests handles GET /interests.
func (h *Handler) getInterests(c *gin.Context) {
	interests, err := h.svc.GetInterestsAll(c.Request.Context())
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.OK(c, interests)
}

// healthCheck is a placeholder to make the package importable for testing.
var _ = http.StatusOK
