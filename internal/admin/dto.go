package admin

import (
	"github.com/google/uuid"
)

// ListUsersRequest holds query parameters for listing users.
type ListUsersRequest struct {
	Q      string `form:"q"`
	Limit  int    `form:"limit,default=20"`
	Offset int    `form:"offset,default=0"`
}

// ListReportsRequest holds query parameters for listing reports.
type ListReportsRequest struct {
	Status string `form:"status" validate:"omitempty,oneof=open reviewed dismissed"`
	Limit  int    `form:"limit,default=20"`
	Offset int    `form:"offset,default=0"`
}

// BanRequest is the payload for banning a user.
type BanRequest struct {
	UserID uuid.UUID `json:"user_id" validate:"required"`
}

// ResolveReportRequest is the payload for resolving a report.
type ResolveReportRequest struct {
	Status string `json:"status" validate:"required,oneof=reviewed dismissed"`
}

// UserListItem is a single user in the paginated list.
type UserListItem struct {
	ID             uuid.UUID `json:"id"`
	Email          string    `json:"email"`
	DisplayName    string    `json:"display_name"`
	Role           string    `json:"role"`
	VerifiedGender string    `json:"verified_gender"`
	IsBanned       bool      `json:"is_banned"`
	CreatedAt      string    `json:"created_at"`
}

// PaginatedUsers is the paginated user list response.
type PaginatedUsers struct {
	Users   []UserListItem `json:"users"`
	Total  int64          `json:"total"`
	Limit  int            `json:"limit"`
	Offset int            `json:"offset"`
}

// ReportListItem is a single report in the paginated list.
type ReportListItem struct {
	ID           uuid.UUID `json:"id"`
	ReporterID   uuid.UUID `json:"reporter_id"`
	TargetUserID uuid.UUID `json:"target_user_id"`
	Reason       string    `json:"reason"`
	Details      *string   `json:"details,omitempty"`
	Status       string    `json:"status"`
	CreatedAt    string    `json:"created_at"`
}

// PaginatedReports is the paginated report list response.
type PaginatedReports struct {
	Reports []ReportListItem `json:"reports"`
	Total   int64            `json:"total"`
	Limit   int              `json:"limit"`
	Offset  int              `json:"offset"`
}