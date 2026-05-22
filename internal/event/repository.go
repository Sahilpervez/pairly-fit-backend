package event

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

var ErrNotHost = errors.New("not host")

// EventRepository defines data access for event operations.
type EventRepository interface {
	CreateEvent(ctx context.Context, event *Event) error
	GetEvent(ctx context.Context, eventID uuid.UUID) (*Event, error)
	ListEvents(ctx context.Context, params ListEventsParams) ([]Event, error)
	JoinEvent(ctx context.Context, eventID, userID uuid.UUID, status string) error
	GetParticipant(ctx context.Context, eventID, userID uuid.UUID) (*EventParticipant, error)
	UpdateParticipantStatus(ctx context.Context, eventID, userID, hostID uuid.UUID, status string) error
	GetEventHost(ctx context.Context, eventID uuid.UUID) (uuid.UUID, error)
	GetMeetupByQRToken(ctx context.Context, token string) (*Meetup, error)
	CreateMeetup(ctx context.Context, meetup *Meetup) error
	GetMeetup(ctx context.Context, meetupID uuid.UUID) (*Meetup, error)
	VerifyMeetup(ctx context.Context, meetupID uuid.UUID) error
}

// ListEventsParams holds filtering options for listing events.
type ListEventsParams struct {
	Sport    string
	Kind     string
	Lat      *float64
	Lng      *float64
	RadiusKm float64
	From     string
	To       string
	Limit    int
	Offset   int
}

// PGRepository is the PostgreSQL implementation of EventRepository.
type PGRepository struct {
	db *gorm.DB
}

// NewPGRepository creates a new PGRepository.
func NewPGRepository(db *gorm.DB) *PGRepository {
	return &PGRepository{db: db}
}

var _ EventRepository = (*PGRepository)(nil)

func (r *PGRepository) CreateEvent(ctx context.Context, event *Event) error {
	return r.db.WithContext(ctx).Create(event).Error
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

func (r *PGRepository) ListEvents(ctx context.Context, params ListEventsParams) ([]Event, error) {
	var events []Event
	q := r.db.WithContext(ctx).Model(&Event{}).Where("status = 'open'")

	if params.Kind != "" {
		q = q.Where("kind = ?", params.Kind)
	}
	if params.Sport != "" {
		q = q.Where("sport = ?", params.Sport)
	}
	if params.Lat != nil && params.Lng != nil && params.RadiusKm > 0 {
		latDelta := params.RadiusKm / 111.0
		lngDelta := params.RadiusKm / (111.0 * 0.64)
		q = q.Where("lat BETWEEN ? AND ? AND lng BETWEEN ? AND ?",
			*params.Lat-latDelta, *params.Lat+latDelta,
			*params.Lng-lngDelta, *params.Lng+lngDelta)
	}
	if params.From != "" {
		q = q.Where("starts_at >= ?", params.From)
	}
	if params.To != "" {
		q = q.Where("starts_at <= ?", params.To)
	}

	q = q.Order("starts_at ASC")
	if params.Limit > 0 {
		q = q.Limit(params.Limit)
	}
	if params.Offset > 0 {
		q = q.Offset(params.Offset)
	}

	if err := q.Find(&events).Error; err != nil {
		return nil, err
	}
	return events, nil
}

func (r *PGRepository) JoinEvent(ctx context.Context, eventID, userID uuid.UUID, status string) error {
	ep := EventParticipant{
		EventID: eventID,
		UserID:  userID,
		Status:  status,
	}
	return r.db.WithContext(ctx).Create(&ep).Error
}

func (r *PGRepository) GetParticipant(ctx context.Context, eventID, userID uuid.UUID) (*EventParticipant, error) {
	var ep EventParticipant
	err := r.db.WithContext(ctx).
		Where("event_id = ? AND user_id = ?", eventID, userID).
		First(&ep).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &ep, nil
}

func (r *PGRepository) UpdateParticipantStatus(ctx context.Context, eventID, userID, hostID uuid.UUID, status string) error {
	var e Event
	if err := r.db.WithContext(ctx).Where("id = ?", eventID).First(&e).Error; err != nil {
		return err
	}
	if e.HostID != hostID {
		return ErrNotHost
	}
	return r.db.WithContext(ctx).
		Model(&EventParticipant{}).
		Where("event_id = ? AND user_id = ?", eventID, userID).
		Update("status", status).Error
}

func (r *PGRepository) GetEventHost(ctx context.Context, eventID uuid.UUID) (uuid.UUID, error) {
	var e Event
	err := r.db.WithContext(ctx).Select("host_id").Where("id = ?", eventID).First(&e).Error
	if err != nil {
		return uuid.Nil, err
	}
	return e.HostID, nil
}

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

func (r *PGRepository) CreateMeetup(ctx context.Context, meetup *Meetup) error {
	return r.db.WithContext(ctx).Create(meetup).Error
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

func (r *PGRepository) VerifyMeetup(ctx context.Context, meetupID uuid.UUID) error {
	return r.db.WithContext(ctx).
		Model(&Meetup{}).
		Where("id = ? AND verified_at IS NULL", meetupID).
		Update("verified_at", time.Now()).Error
}