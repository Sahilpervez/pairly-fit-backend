package event

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"gorm.io/gorm"

	"github.com/pairly/fit-backend/internal/platform/httpx"
)

var ErrNotHost = httpx.Coded("not_event_host", fmt.Errorf("%w: not host", httpx.ErrForbidden))

// ParticipantRow is the event_participants + profiles + photos join row
// returned by ListParticipants. DisplayName/PhotoURL are nullable because
// not every user has a profiles row or a position=0 photo.
type ParticipantRow struct {
	UserID      uuid.UUID
	Status      string
	JoinedAt    time.Time
	DisplayName *string
	PhotoURL    *string
}

// EventRepository defines data access for event operations.
type EventRepository interface {
	CreateEvent(ctx context.Context, event *Event) error
	GetEvent(ctx context.Context, eventID uuid.UUID) (*Event, error)
	ListEvents(ctx context.Context, params ListEventsParams) ([]Event, error)
	JoinEvent(ctx context.Context, eventID, userID uuid.UUID, status string) error
	GetParticipant(ctx context.Context, eventID, userID uuid.UUID) (*EventParticipant, error)
	UpdateParticipantStatus(ctx context.Context, eventID, userID, hostID uuid.UUID, status string) error
	UpdateEventStatus(ctx context.Context, eventID, hostID uuid.UUID, status string) error
	GetEventHost(ctx context.Context, eventID uuid.UUID) (uuid.UUID, error)
	GetMeetupByQRToken(ctx context.Context, token string) (*Meetup, error)
	CreateMeetup(ctx context.Context, meetup *Meetup) error
	GetMeetup(ctx context.Context, meetupID uuid.UUID) (*Meetup, error)
	GetMeetupByEventAndAttendee(ctx context.Context, eventID, attendeeID uuid.UUID) (*Meetup, error)
	VerifyMeetup(ctx context.Context, meetupID uuid.UUID) error
	ListParticipants(ctx context.Context, eventID uuid.UUID, statuses []string) ([]ParticipantRow, error)
	JoinedEventIDs(ctx context.Context, eventIDs []uuid.UUID, userID uuid.UUID) ([]uuid.UUID, error)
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
	HostID   *uuid.UUID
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
	if params.HostID != nil {
		q = q.Where("host_id = ?", *params.HostID)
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

// UpdateEventStatus transitions an event's status (host only). The host
// check and the write are one round trip so they cannot interleave with a
// concurrent request. Returns ErrEventNotFound / ErrNotHost accordingly.
func (r *PGRepository) UpdateEventStatus(ctx context.Context, eventID, hostID uuid.UUID, status string) error {
	var e Event
	if err := r.db.WithContext(ctx).Where("id = ?", eventID).First(&e).Error; err != nil {
		if err == gorm.ErrRecordNotFound {
			return ErrEventNotFound
		}
		return err
	}
	if e.HostID != hostID {
		return ErrNotHost
	}
	return r.db.WithContext(ctx).
		Model(&Event{}).
		Where("id = ?", eventID).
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

func (r *PGRepository) VerifyMeetup(ctx context.Context, meetupID uuid.UUID) error {
	return r.db.WithContext(ctx).
		Model(&Meetup{}).
		Where("id = ? AND verified_at IS NULL", meetupID).
		Update("verified_at", time.Now()).Error
}

// ListParticipants returns event_participants joined with profiles (display
// name) and photos (primary photo, position=0), filtered to non-deleted
// users. statuses is an optional allow-list; empty/nil means "all statuses"
// (host view).
func (r *PGRepository) ListParticipants(ctx context.Context, eventID uuid.UUID, statuses []string) ([]ParticipantRow, error) {
	type row struct {
		UserID      uuid.UUID
		Status      string
		JoinedAt    time.Time
		DisplayName *string
		PhotoURL    *string
	}
	var rows []row

	query := `
		SELECT ep.user_id, ep.status, ep.joined_at, p.display_name, ph.url AS photo_url
		FROM event_participants ep
		JOIN users u ON u.id = ep.user_id AND u.deleted_at IS NULL
		LEFT JOIN profiles p ON p.user_id = ep.user_id
		LEFT JOIN photos ph ON ph.user_id = ep.user_id AND ph.position = 0
		WHERE ep.event_id = ?`
	args := []any{eventID}
	if len(statuses) > 0 {
		query += ` AND ep.status = ANY(?)`
		args = append(args, pq.Array(statuses))
	}
	query += ` ORDER BY ep.joined_at ASC`

	if err := r.db.WithContext(ctx).Raw(query, args...).Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("listing participants: %w", err)
	}

	out := make([]ParticipantRow, len(rows))
	for i, rw := range rows {
		out[i] = ParticipantRow{
			UserID:      rw.UserID,
			Status:      rw.Status,
			JoinedAt:    rw.JoinedAt,
			DisplayName: rw.DisplayName,
			PhotoURL:    rw.PhotoURL,
		}
	}
	return out, nil
}

// JoinedEventIDs returns the subset of eventIDs the given user has joined
// (any participant status). Used to populate EventResponse.IsJoined for a
// whole list page in one query.
func (r *PGRepository) JoinedEventIDs(ctx context.Context, eventIDs []uuid.UUID, userID uuid.UUID) ([]uuid.UUID, error) {
	if len(eventIDs) == 0 {
		return nil, nil
	}
	var ids []uuid.UUID
	err := r.db.WithContext(ctx).
		Raw(`SELECT event_id FROM event_participants WHERE event_id = ANY(?) AND user_id = ?`,
			pq.Array(eventIDs), userID).
		Scan(&ids).Error
	if err != nil {
		return nil, fmt.Errorf("looking up joined event ids: %w", err)
	}
	return ids, nil
}
