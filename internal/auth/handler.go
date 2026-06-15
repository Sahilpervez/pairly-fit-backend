package auth

import (
	"errors"
	"net/http"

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
	var unverifiedErr *UnverifiedLoginError
	switch {
	case errors.As(err, &unverifiedErr):
		c.JSON(http.StatusForbidden, unverifiedEnvelope{
			Error: httpx.AppError{
				Code:    "email_not_verified",
				Message: "please verify your email to continue",
			},
			Data: &UnverifiedLoginData{
				VerificationToken: unverifiedErr.VerificationToken,
				ExpiresIn:         unverifiedErr.ExpiresIn,
			},
		})
	case errors.Is(err, ErrTooManyRequests):
		c.JSON(http.StatusTooManyRequests, httpx.AppError{
			Code:    "too_many_requests",
			Message: "please wait before requesting a new code",
		})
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
		auth.POST("/email/verify", h.verifyEmail)
		auth.POST("/email/otp/resend", h.resendOTP)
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

// signUp handles user registration.
//
// @Summary Register a new user
// @Description Creates an unverified account, fires OTP email asynchronously, and returns a verification token (no app tokens).
// @Tags auth
// @Accept json
// @Produce json
// @Param request body SignUpRequest true "Sign up payload"
// @Success 201 {object} SignUpResponse
// @Failure 409 {object} httpx.AppError
// @Failure 422 {object} httpx.AppError
// @Router /auth/signup [post]
func (h *Handler) signUp(c *gin.Context) {
	var req SignUpRequest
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

// login authenticates a user.
//
// @Summary Login
// @Description Authenticates a user with email and password, returns tokens. Unverified users receive a 403 with a verification token to resume the OTP flow.
// @Tags auth
// @Accept json
// @Produce json
// @Param request body LoginRequest true "Login payload"
// @Success 200 {object} AuthResponse
// @Failure 401 {object} httpx.AppError
// @Failure 403 {object} unverifiedEnvelope
// @Failure 422 {object} httpx.AppError
// @Router /auth/login [post]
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

// refresh refreshes an access token.
//
// @Summary Refresh access token
// @Description Issues a new access token given a valid refresh token
// @Tags auth
// @Accept json
// @Produce json
// @Param request body RefreshRequest true "Refresh token payload"
// @Success 200 {object} AuthResponse
// @Failure 401 {object} httpx.AppError
// @Router /auth/refresh [post]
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

// logout revokes the refresh token.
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
// @Router /auth/logout [post]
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
// @Router /auth/oauth/google [post]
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
// @Router /auth/oauth/apple [post]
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

// verifyEmail verifies email with OTP.
//
// @Summary Verify email with OTP
// @Description Exchanges a verification token + OTP code for full auth tokens. Marks the account as verified.
// @Tags auth
// @Accept json
// @Produce json
// @Param request body VerifyEmailRequest true "Verification token and OTP code"
// @Success 200 {object} AuthResponse
// @Failure 400 {object} httpx.AppError
// @Failure 422 {object} httpx.AppError
// @Router /auth/email/verify [post]
func (h *Handler) verifyEmail(c *gin.Context) {
	var req VerifyEmailRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	resp, err := h.svc.VerifyEmail(c.Request.Context(), req)
	if err != nil {
		writeAuthError(c, err)
		return
	}
	httpx.OK(c, resp)
}

// resendOTP resends an OTP to the user.
//
// @Summary Resend OTP
// @Description Rotates the OTP and verification token for an unverified user. Subject to 30-second cooldown.
// @Tags auth
// @Accept json
// @Produce json
// @Param request body ResendOTPRequest true "Current verification token"
// @Success 200 {object} SignUpResponse
// @Failure 400 {object} httpx.AppError
// @Failure 422 {object} httpx.AppError
// @Failure 429 {object} httpx.AppError
// @Router /auth/email/otp/resend [post]
func (h *Handler) resendOTP(c *gin.Context) {
	var req ResendOTPRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	resp, err := h.svc.ResendOTP(c.Request.Context(), req)
	if err != nil {
		writeAuthError(c, err)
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
// @Router /auth/face-scan/verify [post]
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
// @Router /auth/me [get]
func (h *Handler) me(c *gin.Context) {
	userIDStr, _ := c.Get("userID")
	userID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid user id in token")
		return
	}

	user, onboardingDone, err := h.svc.Me(c.Request.Context(), userID)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	httpx.OK(c, user.ToResponse(onboardingDone))
}

// phoneFirebase authenticates a user via a Firebase phone ID token.
//
// @Summary Login with Firebase phone
// @Description Verifies a Firebase phone ID token and returns auth tokens, creating an account if needed
// @Tags auth
// @Accept json
// @Produce json
// @Param request body PhoneFirebaseRequest true "Firebase ID token with country_code and phone_number"
// @Success 200 {object} AuthResponse
// @Failure 400 {object} httpx.AppError
// @Failure 401 {object} httpx.AppError
// @Failure 422 {object} httpx.AppError
// @Router /auth/phone/firebase [post]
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
	resp, err := h.svc.PhoneFirebaseLogin(c.Request.Context(), req)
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
//
//	Soft-fail: if the ES256 signing key is not configured, returns 200 with empty token fields.
//	Call this when the mobile client's supabase_token has expired or was not received on login.
//
// @Tags         auth
// @Produce      json
// @Security     BearerAuth
// @Success      200  {object}  SupabaseTokenResponse
// @Failure      401  {object}  httpx.AppError
// @Failure      500  {object}  httpx.AppError
// @Router       /auth/supabase-token [post]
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
