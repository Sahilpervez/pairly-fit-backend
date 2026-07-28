package nutritionist

import (
	"errors"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/domain"
	"github.com/pairly/fit-backend/internal/platform/httpx"
	"github.com/pairly/fit-backend/internal/platform/validator"
)

// Handler exposes nutritionist endpoints via Gin.
type Handler struct{ svc *Service }

// NewHandler creates a new nutritionist Handler.
func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

func (h *Handler) getUserID(c *gin.Context) (uuid.UUID, error) {
	userIDStr, _ := c.Get("userID")
	userID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		return uuid.Nil, httpx.ErrUnauthorized
	}
	return userID, nil
}

// writeNutritionistError maps nutritionist domain sentinels to httpx errors.
func writeNutritionistError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, ErrNutritionistNotFound), errors.Is(err, ErrDietPlanNotFound):
		httpx.WriteError(c, httpx.ErrNotFound)
	case errors.Is(err, ErrNotOwner), errors.Is(err, ErrAccessDenied):
		httpx.WriteError(c, httpx.ErrForbidden)
	default:
		httpx.WriteError(c, err) // unknown / infra → 500
	}
}

// Register mounts nutritionist and diet-plan routes under the authed group.
func (h *Handler) Register(authed *gin.RouterGroup) {
	n := authed.Group("/nutritionists")
	{
		n.GET("", h.list)
		n.GET("/:id", h.get)
		n.GET("/:id/diet-plans", h.listPublishedPlans)
		n.PATCH("/me", h.updateProfile)
	}
	d := authed.Group("/diet-plans")
	{
		d.GET("", h.listMyPlans)
		d.POST("", h.createPlan)
		d.PATCH("/:id", h.updatePlan)
		d.DELETE("/:id", h.deletePlan)
		d.GET("/:id/content", h.getPlanContent)
	}
}

// list handles GET /nutritionists.
//
//	@Summary		List nutritionists
//	@Description	Returns all active nutritionists.
//	@Tags			nutritionist
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	[]NutritionistListResponse
//	@Failure		401	{object}	httpx.AppError
//	@Router			/nutritionists [get]
func (h *Handler) list(c *gin.Context) {
	data, err := h.svc.ListNutritionists(c.Request.Context())
	if err != nil {
		writeNutritionistError(c, err)
		return
	}
	httpx.OK(c, data)
}

// get handles GET /nutritionists/:id.
//
//	@Summary		Get nutritionist detail
//	@Description	Returns a single nutritionist profile by user ID.
//	@Tags			nutritionist
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string	true	"Nutritionist user ID (UUID)"
//	@Success		200	{object}	NutritionistDetailResponse
//	@Failure		400	{object}	httpx.AppError
//	@Failure		401	{object}	httpx.AppError
//	@Failure		404	{object}	httpx.AppError
//	@Router			/nutritionists/{id} [get]
func (h *Handler) get(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.BadRequest(c, "invalid nutritionist id", nil)
		return
	}
	data, err := h.svc.GetProfile(c.Request.Context(), id)
	if err != nil {
		writeNutritionistError(c, err)
		return
	}
	httpx.OK(c, data)
}

// listPublishedPlans handles GET /nutritionists/:id/diet-plans.
//
//	@Summary		List a nutritionist's published diet plans
//	@Description	Any authed role. Published plans only; content_url is never included. 404 for unknown nutritionist, empty array for none.
//	@Tags			nutritionist
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string	true	"Nutritionist user ID (UUID)"
//	@Success		200	{object}	[]PublicDietPlanResponse
//	@Failure		400	{object}	httpx.AppError
//	@Failure		401	{object}	httpx.AppError
//	@Failure		404	{object}	httpx.AppError
//	@Router			/nutritionists/{id}/diet-plans [get]
func (h *Handler) listPublishedPlans(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.BadRequest(c, "invalid nutritionist id", nil)
		return
	}
	data, err := h.svc.ListPublishedDietPlans(c.Request.Context(), id)
	if err != nil {
		writeNutritionistError(c, err)
		return
	}
	httpx.OK(c, data)
}

// updateProfile handles PATCH /nutritionists/me.
//
//	@Summary		Update own nutritionist profile
//	@Description	Updates the calling nutritionist's profile. Caller must have the nutritionist role.
//	@Tags			nutritionist
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body	UpdateProfileRequest	true	"Profile update"
//	@Success		204
//	@Failure		400	{object}	httpx.AppError
//	@Failure		401	{object}	httpx.AppError
//	@Failure		403	{object}	httpx.AppError
//	@Failure		422	{object}	httpx.AppError
//	@Router			/nutritionists/me [patch]
func (h *Handler) updateProfile(c *gin.Context) {
	role, _ := c.Get("userRole")
	if r, ok := role.(domain.Role); !ok || r != domain.RoleNutritionist {
		httpx.Forbidden(c, "must be a nutritionist")
		return
	}
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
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
	if err := h.svc.UpdateProfile(c.Request.Context(), userID, req); err != nil {
		writeNutritionistError(c, err)
		return
	}
	httpx.NoContent(c)
}

// listMyPlans handles GET /diet-plans.
//
//	@Summary		List own diet plans
//	@Description	Returns the calling nutritionist's diet plans (including unpublished). Caller must have the nutritionist role.
//	@Tags			nutritionist
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	[]DietPlanResponse
//	@Failure		401	{object}	httpx.AppError
//	@Failure		403	{object}	httpx.AppError
//	@Router			/diet-plans [get]
func (h *Handler) listMyPlans(c *gin.Context) {
	role, _ := c.Get("userRole")
	if r, ok := role.(domain.Role); !ok || r != domain.RoleNutritionist {
		httpx.Forbidden(c, "must be a nutritionist")
		return
	}
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	data, err := h.svc.ListDietPlans(c.Request.Context(), userID, true)
	if err != nil {
		writeNutritionistError(c, err)
		return
	}
	httpx.OK(c, data)
}

// createPlan handles POST /diet-plans.
//
//	@Summary		Create a diet plan
//	@Description	Creates a new diet plan owned by the calling nutritionist. Caller must have the nutritionist role.
//	@Tags			nutritionist
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		CreateDietPlanRequest	true	"Diet plan to create"
//	@Success		201		{object}	DietPlanResponse
//	@Failure		400		{object}	httpx.AppError
//	@Failure		401		{object}	httpx.AppError
//	@Failure		403		{object}	httpx.AppError
//	@Failure		422		{object}	httpx.AppError
//	@Router			/diet-plans [post]
func (h *Handler) createPlan(c *gin.Context) {
	role, _ := c.Get("userRole")
	if r, ok := role.(domain.Role); !ok || r != domain.RoleNutritionist {
		httpx.Forbidden(c, "must be a nutritionist")
		return
	}
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	var req CreateDietPlanRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}
	data, err := h.svc.CreateDietPlan(c.Request.Context(), userID, req)
	if err != nil {
		writeNutritionistError(c, err)
		return
	}
	httpx.Created(c, data)
}

// updatePlan handles PATCH /diet-plans/:id.
//
//	@Summary		Update a diet plan
//	@Description	Updates a diet plan owned by the calling nutritionist.
//	@Tags			nutritionist
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string	true	"Diet plan ID (UUID)"
//	@Param			body	body		UpdateDietPlanRequest	true	"Fields to update"
//	@Success		200		{object}	DietPlanResponse
//	@Failure		400		{object}	httpx.AppError
//	@Failure		401		{object}	httpx.AppError
//	@Failure		403		{object}	httpx.AppError
//	@Failure		404		{object}	httpx.AppError
//	@Failure		422		{object}	httpx.AppError
//	@Router			/diet-plans/{id} [patch]
func (h *Handler) updatePlan(c *gin.Context) {
	role, _ := c.Get("userRole")
	if r, ok := role.(domain.Role); !ok || r != domain.RoleNutritionist {
		httpx.Forbidden(c, "must be a nutritionist")
		return
	}
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	planID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.BadRequest(c, "invalid diet plan id", nil)
		return
	}
	var req UpdateDietPlanRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}
	data, err := h.svc.UpdateDietPlan(c.Request.Context(), userID, planID, req)
	if err != nil {
		writeNutritionistError(c, err)
		return
	}
	httpx.OK(c, data)
}

// deletePlan handles DELETE /diet-plans/:id.
//
//	@Summary		Delete a diet plan
//	@Description	Soft-deletes (unpublishes) a diet plan owned by the calling nutritionist.
//	@Tags			nutritionist
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path	string	true	"Diet plan ID (UUID)"
//	@Success		204
//	@Failure		400	{object}	httpx.AppError
//	@Failure		401	{object}	httpx.AppError
//	@Failure		403	{object}	httpx.AppError
//	@Failure		404	{object}	httpx.AppError
//	@Router			/diet-plans/{id} [delete]
func (h *Handler) deletePlan(c *gin.Context) {
	role, _ := c.Get("userRole")
	if r, ok := role.(domain.Role); !ok || r != domain.RoleNutritionist {
		httpx.Forbidden(c, "must be a nutritionist")
		return
	}
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	planID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.BadRequest(c, "invalid diet plan id", nil)
		return
	}
	if err := h.svc.DeleteDietPlan(c.Request.Context(), userID, planID); err != nil {
		writeNutritionistError(c, err)
		return
	}
	httpx.NoContent(c)
}

// getPlanContent handles GET /diet-plans/:id/content.
//
//	@Summary		Get diet plan content (purchase-gated)
//	@Description	Returns the diet plan content URL. Requires a confirmed/completed diet_plan booking with the owning nutritionist; otherwise 403.
//	@Tags			nutritionist
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string	true	"Diet plan ID (UUID)"
//	@Success		200	{object}	DietPlanResponse
//	@Failure		400	{object}	httpx.AppError
//	@Failure		401	{object}	httpx.AppError
//	@Failure		403	{object}	httpx.AppError
//	@Failure		404	{object}	httpx.AppError
//	@Router			/diet-plans/{id}/content [get]
func (h *Handler) getPlanContent(c *gin.Context) {
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	planID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.BadRequest(c, "invalid diet plan id", nil)
		return
	}
	data, err := h.svc.GetDietPlanContent(c.Request.Context(), userID, planID)
	if err != nil {
		writeNutritionistError(c, err)
		return
	}
	httpx.OK(c, data)
}
