package chatadmin

import (
	"slices"

	"github.com/google/uuid"
)

// isParticipant returns true if userID appears in the participants slice.
// Used by Service.PresignAttachmentUpload after fetching chat_participants
// from Supabase. Kept in repository.go to preserve the 5-file convention and
// separate data-shape concerns from service orchestration logic.
func isParticipant(participants []uuid.UUID, userID uuid.UUID) bool {
	return slices.Contains(participants, userID)
}
