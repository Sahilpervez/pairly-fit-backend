CREATE TABLE session_feedback (
    booking_id uuid PRIMARY KEY REFERENCES bookings(id),
    coach_id   uuid NOT NULL,
    client_id  uuid NOT NULL,
    rating     smallint NOT NULL CHECK (rating BETWEEN 1 AND 5),
    comment    text,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_session_feedback_coach ON session_feedback (coach_id);
