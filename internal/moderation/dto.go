package moderation

import (
	"github.com/google/uuid"
)

// ReportRequest is the payload for creating a report.
type ReportRequest struct {
	TargetUserID uuid.UUID `json:"target_user_id" validate:"required"`
	Reason       string    `json:"reason" validate:"required"`
	Details      *string   `json:"details,omitempty"`
}

// BlockRequest is the payload for blocking a user.
type BlockRequest struct {
	UserID uuid.UUID `json:"user_id" validate:"required"`
}

// ResolveReportRequest is the payload for resolving a report.
type ResolveReportRequest struct {
	Status string `json:"status" validate:"required,oneof=reviewed dismissed"`
}

// ReportResponse is the API view of a report.
type ReportResponse struct {
	ID           uuid.UUID `json:"id"`
	ReporterID   uuid.UUID `json:"reporter_id"`
	TargetUserID uuid.UUID `json:"target_user_id"`
	Reason       string    `json:"reason"`
	Details      *string   `json:"details,omitempty"`
	Status       string    `json:"status"`
	CreatedAt    string    `json:"created_at"`
}

// BlockResponse is the API view of a block.
type BlockResponse struct {
	BlockedID uuid.UUID `json:"blocked_id"`
	CreatedAt string    `json:"created_at"`
}