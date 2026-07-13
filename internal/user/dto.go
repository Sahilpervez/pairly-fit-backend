package user

import (
	"github.com/google/uuid"
)

// OnboardingProfileRequest is the payload for updating profile during onboarding.
type OnboardingProfileRequest struct {
	DisplayName  *string `json:"display_name"`
	Birthdate    *string `json:"birthdate"` // "2000-01-15"
	Bio          *string `json:"bio" validate:"omitempty,max=500"`
	FitnessLevel *string `json:"fitness_level" validate:"omitempty,oneof=beginner intermediate advanced"`
}

// LocationRequest is the payload for setting user location.
type LocationRequest struct {
	Lat float64 `json:"lat" validate:"required,latitude"`
	Lng float64 `json:"lng" validate:"required,longitude"`
}

// PhotoUploadRequest is the payload for adding a photo.
type PhotoUploadRequest struct {
	URL      string `json:"url" validate:"required"`
	Position int    `json:"position" validate:"min=0,max=5"`
}

// PhotoPresignRequest asks for a presigned profile-photo upload URL.
type PhotoPresignRequest struct {
	ContentType string `json:"content_type" validate:"required,oneof=image/jpeg image/png image/webp"`
}

// PhotoPresignResponse is the presigned upload grant.
type PhotoPresignResponse struct {
	UploadURL string `json:"upload_url"` // presigned PUT target
	PublicURL string `json:"public_url"` // what mobile passes to POST /onboarding/photos {url}
	Key       string `json:"key"`        // profile-photos/<user_id>/<photo_uuid>.<ext>
	ExpiresIn int    `json:"expires_in"` // 3600
}

// WomenOnlyModeRequest is the payload for updating women-only mode.
type WomenOnlyModeRequest struct {
	Enabled bool `json:"enabled"`
}

// InterestsRequest is the payload for setting user interests.
type InterestsRequest struct {
	InterestIDs []uuid.UUID `json:"interest_ids" validate:"required"`
}

// TimingsRequest is the payload for setting workout timings.
type TimingsRequest struct {
	Slots []string `json:"slots" validate:"required"`
}

// GoalsRequest is the payload for setting fitness goals.
type GoalsRequest struct {
	Goals []string `json:"goals" validate:"required"`
}

// PhotoReorderRequest is the payload for reordering photos.
type PhotoReorderRequest struct {
	PhotoID  uuid.UUID `json:"photo_id" validate:"required"`
	Position int       `json:"position" validate:"min=0,max=5"`
}

// PhotoResponse is one profile photo with the id needed for delete/reorder.
type PhotoResponse struct {
	ID       uuid.UUID `json:"id"`
	URL      string    `json:"url"`
	Position int       `json:"position"`
}

// ProfileResponse is the full own-profile view.
type ProfileResponse struct {
	ID             uuid.UUID       `json:"id"`
	DisplayName    string          `json:"display_name"`
	Age            *int            `json:"age,omitempty"`
	Bio            string          `json:"bio"`
	Photos         []PhotoResponse `json:"photos"`
	Lat            *float64        `json:"lat"`
	Lng            *float64        `json:"lng"`
	City           string          `json:"city"`
	Country        string          `json:"country"`
	FitnessLevel   string          `json:"fitness_level"`
	WomenOnlyMode  bool            `json:"women_only_mode"`
	Interests      []string        `json:"interests"`
	WorkoutTimings []string        `json:"workout_timings"`
	FitnessGoals   []string        `json:"fitness_goals"`
	VerifiedGender string          `json:"verified_gender"`
	OnboardingDone bool            `json:"onboarding_completed"`
	IsPremium      bool            `json:"is_premium"`
}

// PublicProfileResponse is the public view of another user's profile.
type PublicProfileResponse struct {
	ID             uuid.UUID `json:"id"`
	DisplayName    string    `json:"display_name"`
	Age            *int      `json:"age,omitempty"`
	Bio            string    `json:"bio"`
	Photos         []string  `json:"photos"`
	City           string    `json:"city"`
	FitnessLevel   string    `json:"fitness_level"`
	VerifiedGender string    `json:"verified_gender"`
	Interests      []string  `json:"interests"`
	WorkoutTimings []string  `json:"workout_timings"`
}

// InterestResponse is the API view of an interest.
type InterestResponse struct {
	ID       uuid.UUID `json:"id"`
	Slug     string    `json:"slug"`
	Label    string    `json:"label"`
	Category string    `json:"category"`
}
