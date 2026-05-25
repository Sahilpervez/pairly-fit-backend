package admin

import (
	"errors"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/platform/httpx"
	"github.com/pairly/fit-backend/internal/platform/validator"
)

// Handler exposes admin endpoints via Gin.
type Handler struct{ svc *Service }

// NewHandler creates a new admin Handler.
func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

// Register mounts admin user- and report-management routes. The caller
// MUST mount this on a group already protected by
// RequireRole(domain.RoleAdmin); the handler performs no role check.
func (h *Handler) Register(admin *gin.RouterGroup) {
	users := admin.Group("/users")
	{
		users.GET("", h.listUsers)
		users.POST("/:id/ban", h.banUser)
		users.POST("/:id/unban", h.unbanUser)
		users.DELETE("/:id", h.deleteUser)
	}
	reports := admin.Group("/reports")
	{
		reports.GET("", h.listReports)
		reports.POST("/:id/resolve", h.resolveReport)
	}
}

// writeAdminError translates admin domain sentinels to httpx errors.
// admin.ErrNotFound ("not found") is a different value than
// httpx.ErrNotFound ("not_found"), so it must be mapped explicitly —
// passing it raw to httpx.WriteError would fall through to 500.
func writeAdminError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, ErrNotFound):
		httpx.WriteError(c, httpx.ErrNotFound)
	default:
		httpx.WriteError(c, err)
	}
}

// listUsers handles GET /api/v1/admin/users.
//
//	@Summary		List users (admin)
//	@Description	Paginated user list with optional email substring filter. Admin-only.
//	@Tags			admin
//	@Produce		json
//	@Security		BearerAuth
//	@Param			q		query		string	false	"Email substring filter"
//	@Param			limit	query		int		false	"Max items (default 20)"
//	@Param			offset	query		int		false	"Pagination offset (default 0)"
//	@Success		200		{object}	PaginatedUsers
//	@Failure		401		{object}	httpx.AppError
//	@Failure		403		{object}	httpx.AppError
//	@Router			/admin/users [get]
func (h *Handler) listUsers(c *gin.Context) {
	var req ListUsersRequest
	if err := c.ShouldBindQuery(&req); err != nil {
		httpx.BadRequest(c, "invalid query params", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}
	if req.Limit <= 0 {
		req.Limit = 20
	}
	if req.Offset < 0 {
		req.Offset = 0
	}

	users, total, err := h.svc.ListUsers(c.Request.Context(), req.Q, req.Limit, req.Offset)
	if err != nil {
		writeAdminError(c, err)
		return
	}

	httpx.OK(c, PaginatedUsers{
		Users:  users,
		Total:  total,
		Limit:  req.Limit,
		Offset: req.Offset,
	})
}

// banUser handles POST /api/v1/admin/users/:id/ban.
//
//	@Summary		Ban a user (admin)
//	@Description	Sets is_banned=true. Idempotent; unknown id returns 204 (see design Risk #1).
//	@Tags			admin
//	@Security		BearerAuth
//	@Param			id	path	string	true	"User ID (UUID)"
//	@Success		204
//	@Failure		400	{object}	httpx.AppError
//	@Failure		401	{object}	httpx.AppError
//	@Failure		403	{object}	httpx.AppError
//	@Router			/admin/users/{id}/ban [post]
func (h *Handler) banUser(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.BadRequest(c, "invalid user id", nil)
		return
	}

	if err := h.svc.BanUser(c.Request.Context(), id); err != nil {
		writeAdminError(c, err)
		return
	}

	httpx.NoContent(c)
}

// unbanUser handles POST /api/v1/admin/users/:id/unban.
//
//	@Summary		Unban a user (admin)
//	@Description	Sets is_banned=false. Idempotent; unknown id returns 204 (see design Risk #1).
//	@Tags			admin
//	@Security		BearerAuth
//	@Param			id	path	string	true	"User ID (UUID)"
//	@Success		204
//	@Failure		400	{object}	httpx.AppError
//	@Failure		401	{object}	httpx.AppError
//	@Failure		403	{object}	httpx.AppError
//	@Router			/admin/users/{id}/unban [post]
func (h *Handler) unbanUser(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.BadRequest(c, "invalid user id", nil)
		return
	}

	if err := h.svc.UnbanUser(c.Request.Context(), id); err != nil {
		writeAdminError(c, err)
		return
	}

	httpx.NoContent(c)
}

// deleteUser handles DELETE /api/v1/admin/users/:id.
//
//	@Summary		Delete a user (admin)
//	@Description	Soft-deletes a user account, revokes refresh tokens, writes an audit log entry, and enqueues a user.delete outbox event (no-op in B1; B2 wires the real dispatcher). Idempotent.
//	@Tags			admin
//	@Security		BearerAuth
//	@Param			id		path	string	true	"Target user ID (UUID)"
//	@Param			reason	query	string	false	"Deletion reason for audit log"
//	@Success		204
//	@Failure		400	{object}	httpx.AppError
//	@Failure		401	{object}	httpx.AppError
//	@Failure		403	{object}	httpx.AppError
//	@Router			/admin/users/{id} [delete]
func (h *Handler) deleteUser(c *gin.Context) {
	targetID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.BadRequest(c, "invalid user id", nil)
		return
	}

	adminIDStr, _ := c.Get("userID")
	adminID, err := uuid.Parse(adminIDStr.(string))
	if err != nil {
		httpx.Unauthorized(c, "invalid admin id in token")
		return
	}

	reason := c.Query("reason")

	if err := h.svc.DeleteUser(c.Request.Context(), adminID, targetID, reason); err != nil {
		writeAdminError(c, err)
		return
	}

	httpx.NoContent(c)
}

// listReports handles GET /api/v1/admin/reports.
//
//	@Summary		List reports (admin)
//	@Description	Paginated report list. Optional status equality filter (empty = all). Admin-only.
//	@Tags			admin
//	@Produce		json
//	@Security		BearerAuth
//	@Param			status	query		string	false	"Status equality filter (empty = all)"
//	@Param			limit	query		int		false	"Max items (default 20)"
//	@Param			offset	query		int		false	"Pagination offset (default 0)"
//	@Success		200		{object}	PaginatedReports
//	@Failure		401		{object}	httpx.AppError
//	@Failure		403		{object}	httpx.AppError
//	@Router			/admin/reports [get]
func (h *Handler) listReports(c *gin.Context) {
	var req ListReportsRequest
	if err := c.ShouldBindQuery(&req); err != nil {
		httpx.BadRequest(c, "invalid query params", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}
	if req.Limit <= 0 {
		req.Limit = 20
	}
	if req.Offset < 0 {
		req.Offset = 0
	}

	reports, total, err := h.svc.ListReports(c.Request.Context(), req.Status, req.Limit, req.Offset)
	if err != nil {
		writeAdminError(c, err)
		return
	}

	httpx.OK(c, PaginatedReports{
		Reports: reports,
		Total:   total,
		Limit:   req.Limit,
		Offset:  req.Offset,
	})
}

// resolveReport handles POST /api/v1/admin/reports/:id/resolve.
//
//	@Summary		Resolve a report (admin)
//	@Description	Sets report status to "reviewed" or "dismissed". Idempotent; unknown id returns 204 (see design Risk #1).
//	@Tags			admin
//	@Accept			json
//	@Security		BearerAuth
//	@Param			id		path	string					true	"Report ID (UUID)"
//	@Param			body	body	ResolveReportRequest	true	"Resolve payload"
//	@Success		204
//	@Failure		400	{object}	httpx.AppError
//	@Failure		401	{object}	httpx.AppError
//	@Failure		403	{object}	httpx.AppError
//	@Failure		422	{object}	httpx.AppError
//	@Router			/admin/reports/{id}/resolve [post]
func (h *Handler) resolveReport(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.BadRequest(c, "invalid report id", nil)
		return
	}

	var req ResolveReportRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}

	if err := h.svc.ResolveReport(c.Request.Context(), id, req.Status); err != nil {
		writeAdminError(c, err)
		return
	}

	httpx.NoContent(c)
}
