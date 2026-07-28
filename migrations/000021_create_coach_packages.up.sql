CREATE TABLE coach_packages (
    id                 uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    coach_id           uuid NOT NULL REFERENCES coach_profiles(user_id) ON DELETE CASCADE,
    name               text NOT NULL,
    description        text,
    price_cents        integer NOT NULL CHECK (price_cents >= 0),
    sessions_per_month integer NOT NULL CHECK (sessions_per_month > 0),
    is_published       boolean NOT NULL DEFAULT false,
    created_at         timestamptz NOT NULL DEFAULT now(),
    updated_at         timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_coach_packages_coach_published ON coach_packages (coach_id) WHERE is_published;
