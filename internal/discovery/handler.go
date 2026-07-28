package discovery

import (
	"errors"
	"fmt"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/platform/httpx"
	"github.com/pairly/fit-backend/internal/platform/validator"
)

// HTTP projections of the service sentinels. Distinct error.code strings so the
// client can branch without parsing messages.
var (
	errPremiumRequiredHTTP    = httpx.Coded("premium_required", fmt.Errorf("%w: premium subscription required", httpx.ErrForbidden))
	errBoostAlreadyActiveHTTP = httpx.Coded("boost_already_active", fmt.Errorf("%w: a boost is already active", httpx.ErrConflict))
)

// Handler exposes discovery endpoints via Gin.
type Handler struct {
	svc *Service
}

// NewHandler creates a new discovery Handler.
func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

// Register registers the discovery routes under the given v1 group.
func (h *Handler) Register(rg *gin.RouterGroup) {
	disc := rg.Group("/discovery")
	{
		disc.GET("/feed", h.getFeed)
		disc.POST("/swipe", h.swipe)
		disc.GET("/who-liked-me", h.whoLikedMe)
		disc.POST("/boost", h.activateBoost)
		disc.GET("/boost", h.getBoostStatus)
	}
}

// getFeed returns discovery cards.
//
// @Summary Get discovery feed
// @Description Returns discovery cards filtered by location, age, and interests
// @Tags discovery
// @Produce json
// @Security BearerAuth
// @Param radius_km query number false "Search radius in km"
// @Param min_age query integer false "Minimum age filter"
// @Param max_age query integer false "Maximum age filter"
// @Param interests query string false "Comma-separated interests"
// @Param cursor query string false "Pagination cursor"
// @Param limit query integer false "Number of results"
// @Success 200 {object} []DiscoveryCard
// @Router /discovery/feed [get]
func (h *Handler) getFeed(c *gin.Context) {
	userIDStr, _ := c.Get("userID")
	viewerID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid user id in token")
		return
	}

	radiusKmStr := c.Query("radius_km")
	radiusKm, _ := strconv.ParseFloat(radiusKmStr, 64)
	if radiusKm <= 0 {
		radiusKm = 25 // default
	}

	var minAge, maxAge *int
	if ma := c.Query("min_age"); ma != "" {
		v, _ := strconv.Atoi(ma)
		minAge = &v
	}
	if ma := c.Query("max_age"); ma != "" {
		v, _ := strconv.Atoi(ma)
		maxAge = &v
	}

	interests := c.Query("interests")
	var interestList []string
	if interests != "" {
		interestList = splitCSV(interests)
	}

	cursor := c.Query("cursor")
	limitStr := c.Query("limit")
	limit := 20
	if limitStr != "" {
		if l, err := strconv.Atoi(limitStr); err == nil && l > 0 {
			limit = l
		}
	}

	params := FeedParams{
		RadiusKm:  radiusKm,
		MinAge:    minAge,
		MaxAge:    maxAge,
		Interests: interestList,
		Cursor:    cursor,
		Limit:     limit,
	}

	cards, err := h.svc.GetFeed(c.Request.Context(), viewerID, params)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.OK(c, cards)
}

// swipe records a swipe action.
//
// @Summary Swipe on a user
// @Description Records a like, pass, or superlike action
// @Tags discovery
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param request body SwipeRequest true "Swipe payload"
// @Success 200 {object} SwipeResponse
// @Failure 429 {object} httpx.AppError "daily swipe limit reached"
// @Failure 409 {object} httpx.AppError "already swiped"
// @Failure 422 {object} httpx.AppError
// @Router /discovery/swipe [post]
func (h *Handler) swipe(c *gin.Context) {
	userIDStr, _ := c.Get("userID")
	viewerID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid user id in token")
		return
	}

	var req SwipeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	resp, err := h.svc.Swipe(c.Request.Context(), viewerID, req)
	if err != nil {
		switch err {
		case ErrAlreadySwiped:
			httpx.WriteError(c, httpx.ErrConflict)
		case ErrSelfSwipe:
			httpx.BadRequest(c, "cannot swipe on yourself", nil)
		case ErrQuotaExceeded:
			httpx.WriteError(c, httpx.ErrQuotaExceeded)
		default:
			httpx.WriteError(c, err)
		}
		return
	}
	httpx.OK(c, resp)
}

// whoLikedMe lists unanswered inbound likes (premium only).
//
// @Summary Who liked me
// @Description Users who liked or superliked the caller and whom the caller has not swiped on yet. Premium only.
// @Tags discovery
// @Produce json
// @Security BearerAuth
// @Success 200 {object} []DiscoveryCard
// @Failure 403 {object} httpx.AppError "premium_required"
// @Router /discovery/who-liked-me [get]
func (h *Handler) whoLikedMe(c *gin.Context) {
	userIDStr, _ := c.Get("userID")
	viewerID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid user id in token")
		return
	}

	cards, err := h.svc.WhoLikedMe(c.Request.Context(), viewerID)
	if err != nil {
		if errors.Is(err, ErrPremiumRequired) {
			httpx.WriteError(c, errPremiumRequiredHTTP)
			return
		}
		httpx.WriteError(c, err)
		return
	}
	httpx.OK(c, cards)
}

// activateBoost activates a discovery boost.
//
// @Summary Activate discovery boost
// @Description Activates a 15-minute or 30-minute boost (premium only)
// @Tags discovery
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param request body BoostRequest true "Boost kind"
// @Success 200 {object} map[string]string
// @Failure 403 {object} httpx.AppError "premium_required"
// @Failure 409 {object} httpx.AppError "boost_already_active"
// @Failure 422 {object} httpx.AppError
// @Router /discovery/boost [post]
func (h *Handler) activateBoost(c *gin.Context) {
	userIDStr, _ := c.Get("userID")
	viewerID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid user id in token")
		return
	}

	var req BoostRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	if err := h.svc.ActivateBoost(c.Request.Context(), viewerID, req); err != nil {
		switch {
		case errors.Is(err, ErrPremiumRequired):
			httpx.WriteError(c, errPremiumRequiredHTTP)
		case errors.Is(err, ErrBoostAlreadyActive):
			// GAPS #11: this used to answer with ErrNoActiveBoost, whose
			// message ("no active boost") said the exact opposite of what
			// happened.
			httpx.WriteError(c, errBoostAlreadyActiveHTTP)
		default:
			httpx.WriteError(c, err)
		}
		return
	}
	httpx.OK(c, gin.H{"status": "boost activated"})
}

// getBoostStatus returns the caller's own active boost, if any.
//
// @Summary Get my active boost status
// @Description Returns the active boost (kind, expires_at) or 404 when none is active.
// @Tags discovery
// @Produce json
// @Security BearerAuth
// @Success 200 {object} BoostStatusResponse
// @Failure 404 {object} httpx.AppError
// @Router /discovery/boost [get]
func (h *Handler) getBoostStatus(c *gin.Context) {
	userIDStr, _ := c.Get("userID")
	viewerID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid user id in token")
		return
	}

	boost, err := h.svc.GetBoostStatus(c.Request.Context(), viewerID)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	if boost == nil {
		httpx.NotFound(c, "no active boost")
		return
	}
	httpx.OK(c, BoostStatusResponse{ID: boost.ID, Kind: boost.Kind, ExpiresAt: boost.ExpiresAt})
}

func splitCSV(s string) []string {
	if s == "" {
		return nil
	}
	var result []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == ',' {
			result = append(result, s[start:i])
			start = i + 1
		}
	}
	result = append(result, s[start:])
	return result
}
