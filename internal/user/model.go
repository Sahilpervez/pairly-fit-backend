package user

import (
	"time"

	"github.com/google/uuid"
)

// Every TableName() below must name a table an up-migration actually creates.
// Photo/WorkoutTiming/FitnessGoal used to return "user_photos",
// "user_workout_timings" and "user_fitness_goals", none of which exist — every
// GORM call routed through them would have failed with "relation does not
// exist" against a real Postgres (GAPS #19; the fakes in the unit tests never
// touch SQL, which is why it went unnoticed). model_test.go now pins each name
// against migrations/*.up.sql.

// Profile maps to the profiles table.
type Profile struct {
	UserID        uuid.UUID  `gorm:"type:uuid;primary_key"`
	DisplayName   *string    `gorm:"column:display_name"`
	Birthdate     *time.Time `gorm:"column:birthdate"`
	Bio           *string    `gorm:"column:bio"`
	Lat           *float64   `gorm:"column:lat"`
	Lng           *float64   `gorm:"column:lng"`
	Geohash       *string    `gorm:"column:location_geohash"`
	City          *string    `gorm:"column:city"`
	Country       *string    `gorm:"column:country"`
	FitnessLevel  string     `gorm:"not null;default:'beginner'"`
	WomenOnlyMode bool       `gorm:"column:women_only_mode;not null;default:false"`
	IsDiscoverable bool     `gorm:"column:is_discoverable;not null;default:true"`
	OnboardingDone bool     `gorm:"column:onboarding_completed;not null;default:false"`
	CreatedAt     time.Time  `gorm:"not null;default:now()"`
	UpdatedAt     time.Time  `gorm:"not null;default:now()"`
}

// TableName returns the table name for Profile.
func (Profile) TableName() string {
	return "profiles"
}

// Photo maps to the photos table.
type Photo struct {
	ID        uuid.UUID `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
	UserID    uuid.UUID `gorm:"column:user_id;not null"`
	URL       string    `gorm:"not null"`
	Position  int16     `gorm:"not null"`
	IsPrimary bool      `gorm:"column:is_primary;not null;default:false"`
	CreatedAt time.Time `gorm:"not null;default:now()"`
}

// TableName returns the table name for Photo.
func (Photo) TableName() string {
	return "photos"
}

// UserInterest maps to the user_interests table.
type UserInterest struct {
	UserID     uuid.UUID `gorm:"column:user_id;not null"`
	InterestID uuid.UUID `gorm:"column:interest_id;not null"`
}

// TableName returns the table name for UserInterest.
func (UserInterest) TableName() string {
	return "user_interests"
}

// WorkoutTiming maps to the workout_timings table.
type WorkoutTiming struct {
	UserID uuid.UUID `gorm:"column:user_id;not null"`
	Slot   string    `gorm:"not null"`
}

// TableName returns the table name for WorkoutTiming.
func (WorkoutTiming) TableName() string {
	return "workout_timings"
}

// FitnessGoal maps to the fitness_goals table.
type FitnessGoal struct {
	UserID   uuid.UUID `gorm:"column:user_id;not null"`
	GoalSlug string    `gorm:"column:goal_slug;not null"`
}

// TableName returns the table name for FitnessGoal.
func (FitnessGoal) TableName() string {
	return "fitness_goals"
}

// Interest maps to the interests seed table.
type Interest struct {
	ID       uuid.UUID `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
	Slug     string    `gorm:"uniqueIndex;not null"`
	Label    string    `gorm:"not null"`
	Category string    `gorm:"not null"`
}

// TableName returns the table name for Interest.
func (Interest) TableName() string {
	return "interests"
}