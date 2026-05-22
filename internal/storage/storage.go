package storage

import (
	"context"
	"time"

	"github.com/pairly/fit-backend/internal/config"
)

// UploadResult contains the result of a presigned upload operation.
type UploadResult struct {
	URL    string            // public URL of the uploaded file
	Key    string            // storage key
	Fields map[string]string // additional form fields (for S3 presigned POST, empty for Supabase)
}

// BlobStore is the interface for uploading and deleting blob objects.
type BlobStore interface {
	// PresignedUpload returns a presigned URL and storage key for uploading a file.
	PresignedUpload(ctx context.Context, key string, contentType string, ttl time.Duration) (UploadResult, error)
	// PublicURL returns the public URL for accessing a stored file by key.
	PublicURL(key string) string
	// Delete removes a stored file by key.
	Delete(ctx context.Context, key string) error
}

// New creates a BlobStore based on the configured blob store type.
func New(cfg *config.Config) (BlobStore, error) {
	switch cfg.BlobStore {
	case "s3":
		return NewS3Store(cfg.S3.Region, cfg.S3.Bucket, cfg.S3.AccessKey, cfg.S3.SecretKey, cfg.S3.Endpoint)
	default:
		return NewSupabaseStore(cfg.Supabase.URL, cfg.Supabase.ServiceRoleKey), nil
	}
}
