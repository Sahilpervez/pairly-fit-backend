CREATE TABLE events (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    host_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    kind TEXT NOT NULL DEFAULT 'event' CHECK (kind IN ('event', 'partner_request')),
    sport TEXT NOT NULL,
    title TEXT NOT NULL,
    description TEXT,
    lat DOUBLE PRECISION,
    lng DOUBLE PRECISION,
    location_geohash TEXT,
    address TEXT,
    starts_at TIMESTAMPTZ NOT NULL,
    max_participants INT,
    status TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'closed', 'cancelled')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_events_host ON events(host_id);
CREATE INDEX idx_events_starts_at ON events(starts_at);
CREATE INDEX idx_events_sport ON events(sport);
CREATE INDEX idx_events_geohash ON events(location_geohash);
CREATE INDEX idx_events_status ON events(status);

CREATE TABLE event_participants (
    event_id UUID REFERENCES events(id) ON DELETE CASCADE,
    user_id UUID REFERENCES users(id) ON DELETE CASCADE,
    status TEXT NOT NULL DEFAULT 'requested' CHECK (status IN ('requested', 'accepted', 'declined', 'cancelled')),
    joined_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (event_id, user_id)
);

CREATE INDEX idx_event_participants_user ON event_participants(user_id);

CREATE TABLE meetups (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    event_id UUID NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    host_id UUID NOT NULL REFERENCES users(id),
    attendee_id UUID NOT NULL REFERENCES users(id),
    qr_token TEXT UNIQUE NOT NULL,
    qr_expires_at TIMESTAMPTZ NOT NULL,
    verified_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE(event_id, attendee_id)
);

CREATE INDEX idx_meetups_event ON meetups(event_id);
CREATE INDEX idx_meetups_qr_token ON meetups(qr_token);
CREATE INDEX idx_meetups_attendee ON meetups(attendee_id);
