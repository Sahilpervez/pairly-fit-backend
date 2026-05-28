package chatadmin

// PresignAttachmentUploadRequest is the JSON body for
// POST /conversations/:id/attachments/presign.
type PresignAttachmentUploadRequest struct {
	// ContentType must be one of the four allowed image MIME types.
	// binding:"required" is checked by gin's ShouldBindJSON (missing field → 400).
	// validate:"oneof=..." is checked by validator.Validate (wrong value → 422).
	ContentType string `json:"content_type" binding:"required" validate:"oneof=image/jpeg image/png image/webp image/gif"`
}

// PresignAttachmentUploadResponse is the response for a successful presign.
type PresignAttachmentUploadResponse struct {
	// UploadURL is the presigned PUT URL. Mobile PUTs bytes directly here.
	UploadURL string `json:"upload_url"`
	// AttachmentKey is the storage key (chat/<conv_id>/<msg_id>.<ext>).
	// Mobile passes this as `attachment_key` when inserting the messages row.
	AttachmentKey string `json:"attachment_key"`
	// MessageID is the pre-generated UUID for the messages row.
	// Mobile uses this as the messages row's `id` on INSERT.
	MessageID string `json:"message_id"`
	// ExpiresIn is the number of seconds until the presigned URL expires (3600).
	ExpiresIn int `json:"expires_in"`
}
