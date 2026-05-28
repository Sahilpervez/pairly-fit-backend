package chatadmin

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// SupabaseClient is satisfied by *supabase.Client.
// Defined here (consumer package) so chatadmin does not import internal/supabase.
//
// Compile-time check is omitted here: placing
//   var _ chatadmin.SupabaseClient = (*supabase.Client)(nil)
// in internal/supabase/ would create an import cycle, and placing it here
// would require importing internal/supabase. Both directions cause cycles.
// The interface satisfaction is verified at the cmd/api/main.go wiring call site.
type SupabaseClient interface {
	GetConversationParticipants(ctx context.Context, conversationID uuid.UUID) ([]uuid.UUID, error)
	CreatePresignedUploadURL(ctx context.Context, bucket, key string, ttl time.Duration) (uploadURL, token string, err error)
}
