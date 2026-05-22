CREATE TABLE profiles (
    user_id UUID PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    display_name TEXT,
    birthdate DATE,
    bio TEXT,
    lat DOUBLE PRECISION,
    lng DOUBLE PRECISION,
    location_geohash TEXT,
    city TEXT,
    country TEXT,
    fitness_level TEXT NOT NULL DEFAULT 'beginner',
    women_only_mode BOOLEAN NOT NULL DEFAULT FALSE,
    is_discoverable BOOLEAN NOT NULL DEFAULT TRUE,
    onboarding_completed BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_profiles_geohash ON profiles(location_geohash);
CREATE INDEX idx_profiles_discoverable ON profiles(is_discoverable);

CREATE TABLE photos (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    url TEXT NOT NULL,
    position SMALLINT NOT NULL CHECK (position >= 0 AND position <= 5),
    is_primary BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE(user_id, position)
);

CREATE INDEX idx_photos_user_id ON photos(user_id);
