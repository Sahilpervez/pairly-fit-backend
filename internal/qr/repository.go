package qr

import (
	"context"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// QRRepository defines data access for QR meetup operations.
//
// This package is the sole owner of the meetups table (GAPS #10). internal/event
// used to declare its own Meetup model, its own meetup repo methods, its own
// copies of the ErrMeetupNotFound/ErrQRExpired/ErrAlreadyVerified sentinels and
// its own HMAC helper — two sources of truth for one table, where a fix to
// either silently missed the other. event now reaches meetups only through a
// consumer-local interface satisfied by an adapter in cmd/api/main.go.
type QRRepository interface {
	GetMeetupByQRToken(ctx context.Context, token string) (*Meetup, error)
	GetMeetup(ctx context.Context, meetupID uuid.UUID) (*Meetup, error)
	GetMeetupByEventAndAttendee(ctx context.Context, eventID, attendeeID uuid.UUID) (*Meetup, error)
	CreateMeetup(ctx context.Context, meetup *Meetup) error
	VerifyMeetup(ctx context.Context, meetupID uuid.UUID) error
	GetEvent(ctx context.Context, eventID uuid.UUID) (*Event, error)
}

// Event is this package's read-model of the events table. Only the columns
// the meetup issue/verify paths need are typed precisely; the rest exist so
// GORM can scan a row.
type Event struct {
	ID          uuid.UUID   `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
	HostID      uuid.UUID   `gorm:"column:host_id;not null"`
	Kind        string      `gorm:"not null;default:'event'"`
	Sport       string      `gorm:"not null"`
	Title       string      `gorm:"not null"`
	Description *string     `gorm:"column:description"`
	Lat         *float64    `gorm:"column:lat"`
	Lng         *float64    `gorm:"column:lng"`
	Geohash     *string     `gorm:"column:location_geohash"`
	Address     *string     `gorm:"column:address"`
	StartsAt    time.Time   `gorm:"column:starts_at;not null"`
	MaxParts    *int        `gorm:"column:max_participants"`
	Status      string      `gorm:"not null;default:'open'"`
	CreatedAt   interface{} `gorm:"not null;default:now()"`
	UpdatedAt   interface{} `gorm:"not null;default:now()"`
}

// PGRepository is the PostgreSQL implementation of QRRepository.
type PGRepository struct {
	db *gorm.DB
}

// NewPGRepository creates a new PGRepository.
func NewPGRepository(db *gorm.DB) *PGRepository {
	return &PGRepository{db: db}
}

var _ QRRepository = (*PGRepository)(nil)

func (r *PGRepository) GetMeetupByQRToken(ctx context.Context, token string) (*Meetup, error) {
	var m Meetup
	err := r.db.WithContext(ctx).Where("qr_token = ?", token).First(&m).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &m, nil
}

func (r *PGRepository) GetMeetup(ctx context.Context, meetupID uuid.UUID) (*Meetup, error) {
	var m Meetup
	err := r.db.WithContext(ctx).Where("id = ?", meetupID).First(&m).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &m, nil
}

func (r *PGRepository) GetMeetupByEventAndAttendee(ctx context.Context, eventID, attendeeID uuid.UUID) (*Meetup, error) {
	var m Meetup
	err := r.db.WithContext(ctx).
		Where("event_id = ? AND attendee_id = ?", eventID, attendeeID).
		First(&m).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &m, nil
}

func (r *PGRepository) CreateMeetup(ctx context.Context, meetup *Meetup) error {
	return r.db.WithContext(ctx).Create(meetup).Error
}

func (r *PGRepository) VerifyMeetup(ctx context.Context, meetupID uuid.UUID) error {
	return r.db.WithContext(ctx).
		Model(&Meetup{}).
		Where("id = ? AND verified_at IS NULL", meetupID).
		Update("verified_at", gorm.Expr("NOW()")).Error
}

func (r *PGRepository) GetEvent(ctx context.Context, eventID uuid.UUID) (*Event, error) {
	var e Event
	err := r.db.WithContext(ctx).Where("id = ?", eventID).First(&e).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &e, nil
}
