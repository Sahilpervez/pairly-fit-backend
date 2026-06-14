package auth

import (
	"errors"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/platform/httpx"
	"github.com/pairly/fit-backend/internal/platform/validator"
)

// Handler exposes auth endpoints via Gin.
type Handler struct {
	svc *Service
}

// NewHandler creates a new auth Handler.
func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

// writeAuthError maps auth domain sentinels to httpx errors. Without this,
// passing a package-local sentinel straight to httpx.WriteError falls through
// to the 500 default (auth.ErrUnauthorized != httpx.ErrUnauthorized).
func writeAuthError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, ErrUnauthorized), errors.Is(err, ErrNotFound):
		httpx.WriteError(c, httpx.ErrUnauthorized)
	case errors.Is(err, ErrConflict):
		httpx.WriteError(c, httpx.ErrConflict)
	case errors.Is(err, ErrBadRequest):
		httpx.WriteError(c, httpx.ErrBadRequest)
	default:
		httpx.WriteError(c, err)
	}
}

// RegisterPublic registers public auth routes (no JWT required).
// Mounted under a rate-limited group in main.go.
func (h *Handler) RegisterPublic(rg *gin.RouterGroup) {
	auth := rg.Group("/auth")
	{
		auth.POST("/signup", h.signUp)
		auth.POST("/login", h.login)
		auth.POST("/refresh", h.refresh)
		auth.POST("/oauth/google", h.oauthGoogle)
		auth.POST("/oauth/apple", h.oauthApple)
		auth.POST("/email/otp/request", h.requestEmailOTP)
		auth.POST("/email/otp/verify", h.verifyEmailOTP)
		auth.POST("/phone/firebase", h.phoneFirebase)
	}
}

// RegisterAuthed registers auth routes that require a valid JWT.
func (h *Handler) RegisterAuthed(rg *gin.RouterGroup) {
	auth := rg.Group("/auth")
	{
		auth.POST("/logout", h.logout)
		auth.POST("/face-scan/verify", h.verifyFaceScan)
		auth.GET("/me", h.me)
		auth.POST("/supabase-token", h.supabaseToken)
	}
}

// SignUp handles user registration.
//
// @Summary Register a new user
// @Description Creates a new user account and returns access and refresh tokens
// @Tags auth
// @Accept json
// @Produce json
// @Param request body SignUpRequest true "Sign up payload"
// @Success 201 {object} AuthResponse
// @Failure 422 {object} httpx.AppError
// @Failure 409 {object} httpx.AppError
// @Router /api/v1/auth/signup [post]
func (h *Handler) signUp(c *gin.Context) {
	var req SignUpRequest
	// fmt.Println("auth/signup request received")
	// body, _ := io.ReadAll(c.Request.Body)
	// fmt.Println("Request Body : " + string(body))

	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	resp, err := h.svc.SignUp(c.Request.Context(), req)
	if err != nil {
		writeAuthError(c, err)
		return
	}
	httpx.Created(c, resp)
}

// Login authenticates a user.
//
// @Summary Login
// @Description Authenticates a user with email and password, returns tokens
// @Tags auth
// @Accept json
// @Produce json
// @Param request body LoginRequest true "Login payload"
// @Success 200 {object} AuthResponse
// @Failure 401 {object} httpx.AppError
// @Failure 422 {object} httpx.AppError
// @Router /api/v1/auth/login [post]
func (h *Handler) login(c *gin.Context) {
	var req LoginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	resp, err := h.svc.Login(c.Request.Context(), req)
	if err != nil {
		writeAuthError(c, err)
		return
	}
	httpx.OK(c, resp)
}

// Refresh refreshes an access token.
//
// @Summary Refresh access token
// @Description Issues a new access token given a valid refresh token
// @Tags auth
// @Accept json
// @Produce json
// @Param request body RefreshRequest true "Refresh token payload"
// @Success 200 {object} AuthResponse
// @Failure 401 {object} httpx.AppError
// @Router /api/v1/auth/refresh [post]
func (h *Handler) refresh(c *gin.Context) {
	var req RefreshRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if req.RefreshToken == "" {
		httpx.BadRequest(c, "refresh_token is required", nil)
		return
	}

	ip := c.ClientIP()
	ua := c.GetHeader("User-Agent")
	resp, err := h.svc.RefreshToken(c.Request.Context(), req.RefreshToken, ip, ua)
	if err != nil {
		writeAuthError(c, err)
		return
	}
	httpx.OK(c, resp)
}

// Logout revokes the refresh token.
//
// @Summary Logout
// @Description Revokes the presented refresh token
// @Tags auth
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param request body RefreshRequest false "Optional refresh token to revoke"
// @Success 204
// @Failure 401 {object} httpx.AppError
// @Router /api/v1/auth/logout [post]
func (h *Handler) logout(c *gin.Context) {
	var req RefreshRequest
	_ = c.ShouldBindJSON(&req)

	if err := h.svc.Logout(c.Request.Context(), req.RefreshToken); err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.NoContent(c)
}

// oauthGoogle handles Google OAuth login.
//
// @Summary Login with Google
// @Description Authenticates or registers a user via Google ID token
// @Tags auth
// @Accept json
// @Produce json
// @Param request body OAuthRequest true "Google ID token payload"
// @Success 200 {object} AuthResponse
// @Failure 401 {object} httpx.AppError
// @Failure 422 {object} httpx.AppError
// @Router /api/v1/auth/oauth/google [post]
func (h *Handler) oauthGoogle(c *gin.Context) {
	var req OAuthRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}

	resp, err := h.svc.OAuthLogin(c.Request.Context(), "google", req)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.OK(c, resp)
}

// oauthApple handles Apple OAuth login.
//
// @Summary Login with Apple
// @Description Authenticates or registers a user via Apple ID token
// @Tags auth
// @Accept json
// @Produce json
// @Param request body OAuthRequest true "Apple ID token payload"
// @Success 200 {object} AuthResponse
// @Failure 401 {object} httpx.AppError
// @Failure 422 {object} httpx.AppError
// @Router /api/v1/auth/oauth/apple [post]
func (h *Handler) oauthApple(c *gin.Context) {
	var req OAuthRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}

	resp, err := h.svc.OAuthLogin(c.Request.Context(), "apple", req)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.OK(c, resp)
}

// verifyFaceScan verifies a face scan and updates gender verification.
//
// @Summary Verify face scan
// @Description Verifies a face scan proof and sets the user's verified gender
// @Tags auth
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param request body FaceScanRequest true "Face scan proof payload"
// @Success 200 {object} AuthResponse
// @Failure 401 {object} httpx.AppError
// @Failure 422 {object} httpx.AppError
// @Router /api/v1/auth/face-scan/verify [post]
func (h *Handler) verifyFaceScan(c *gin.Context) {
	userIDStr, _ := c.Get("userID")
	userID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid user id in token")
		return
	}

	var req FaceScanRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	resp, err := h.svc.VerifyFaceScan(c.Request.Context(), userID, req)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.OK(c, resp)
}

// me returns the current authenticated user.
//
// @Summary Get current user
// @Description Returns the user profile for the authenticated user
// @Tags auth
// @Produce json
// @Security BearerAuth
// @Success 200 {object} UserResponse
// @Failure 401 {object} httpx.AppError
// @Failure 404 {object} httpx.AppError
// @Router /api/v1/auth/me [get]
func (h *Handler) me(c *gin.Context) {
	userIDStr, _ := c.Get("userID")
	userID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid user id in token")
		return
	}

	user, err := h.svc.Me(c.Request.Context(), userID)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.OK(c, user.ToResponse())
}

// requestEmailOTP sends a one-time passcode to the provided email address.
//
// @Summary Request email OTP
// @Description Sends a verification code to the user's email. Always returns 200 to prevent email enumeration.
// @Tags auth
// @Accept json
// @Produce json
// @Param request body RequestEmailOTPRequest true "Email address"
// @Success 200 {object} map[string]any
// @Failure 422 {object} httpx.AppError
// @Router /api/v1/auth/email/otp/request [post]
func (h *Handler) requestEmailOTP(c *gin.Context) {
	var req RequestEmailOTPRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}
	if err := h.svc.RequestEmailOTP(c.Request.Context(), req.Email); err != nil {
		writeAuthError(c, err)
		return
	}
	httpx.OK(c, gin.H{}) // always 200 {} — anti-enumeration
}

// verifyEmailOTP verifies the submitted OTP and issues auth tokens on success.
//
// @Summary Verify email OTP
// @Description Verifies the one-time passcode sent to the user's email and returns auth tokens
// @Tags auth
// @Accept json
// @Produce json
// @Param request body VerifyEmailOTPRequest true "Email + OTP code"
// @Success 200 {object} AuthResponse
// @Failure 400 {object} httpx.AppError
// @Failure 422 {object} httpx.AppError
// @Router /api/v1/auth/email/otp/verify [post]
func (h *Handler) verifyEmailOTP(c *gin.Context) {
	var req VerifyEmailOTPRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}
	resp, err := h.svc.VerifyEmailOTP(c.Request.Context(), req.Email, req.Code)
	if err != nil {
		writeAuthError(c, err)
		return
	}
	httpx.OK(c, resp)
}

// phoneFirebase authenticates a user via a Firebase phone ID token.
//
// @Summary Login with Firebase phone
// @Description Verifies a Firebase phone ID token and returns auth tokens, creating an account if needed
// @Tags auth
// @Accept json
// @Produce json
// @Param request body PhoneFirebaseRequest true "Firebase ID token"
// @Success 200 {object} AuthResponse
// @Failure 400 {object} httpx.AppError
// @Failure 401 {object} httpx.AppError
// @Failure 422 {object} httpx.AppError
// @Router /api/v1/auth/phone/firebase [post]
func (h *Handler) phoneFirebase(c *gin.Context) {
	var req PhoneFirebaseRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}
	resp, err := h.svc.PhoneFirebaseLogin(c.Request.Context(), req.IDToken)
	if err != nil {
		writeAuthError(c, err)
		return
	}
	httpx.OK(c, resp)
}

// supabaseToken mints a fresh Supabase JWT for the authenticated user.
//
// @Summary      Mint Supabase JWT
// @Description  Returns a fresh Supabase ES256 JWT for direct Supabase PostgREST / Realtime / Storage access.
//               Soft-fail: if the ES256 signing key is not configured, returns 200 with empty token fields.
//               Call this when the mobile client's supabase_token has expired or was not received on login.
// @Tags         auth
// @Produce      json
// @Security     BearerAuth
// @Success      200  {object}  SupabaseTokenResponse
// @Failure      401  {object}  httpx.AppError
// @Failure      500  {object}  httpx.AppError
// @Router       /api/v1/auth/supabase-token [post]
func (h *Handler) supabaseToken(c *gin.Context) {
	userIDStr, _ := c.Get("userID")
	userID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid user id in token")
		return
	}

	token, expiresIn, err := h.svc.MintSupabaseToken(c.Request.Context(), userID)
	if err != nil {
		httpx.WriteError(c, err) // 500 — only fires when supabaseJWT IS configured but signing fails
		return
	}

	httpx.OK(c, SupabaseTokenResponse{
		SupabaseToken:          token,
		SupabaseTokenExpiresIn: expiresIn,
	})
}
