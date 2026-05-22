CREATE TABLE interests (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    slug TEXT UNIQUE NOT NULL,
    label TEXT NOT NULL,
    category TEXT NOT NULL
);

CREATE TABLE user_interests (
    user_id UUID REFERENCES users(id) ON DELETE CASCADE,
    interest_id UUID REFERENCES interests(id) ON DELETE CASCADE,
    PRIMARY KEY (user_id, interest_id)
);

CREATE TABLE workout_timings (
    user_id UUID REFERENCES users(id) ON DELETE CASCADE,
    slot TEXT NOT NULL,
    PRIMARY KEY (user_id, slot)
);

CREATE TABLE fitness_goals (
    user_id UUID REFERENCES users(id) ON DELETE CASCADE,
    goal_slug TEXT NOT NULL,
    PRIMARY KEY (user_id, goal_slug)
);

INSERT INTO interests (slug, label, category) VALUES
    ('gym', 'Gym', 'sport'),
    ('running', 'Running', 'sport'),
    ('yoga', 'Yoga', 'sport'),
    ('cycling', 'Cycling', 'sport'),
    ('swimming', 'Swimming', 'sport'),
    ('basketball', 'Basketball', 'sport'),
    ('football', 'Football', 'sport'),
    ('tennis', 'Tennis', 'sport'),
    ('boxing', 'Boxing', 'sport'),
    ('crossfit', 'CrossFit', 'sport'),
    ('pilates', 'Pilates', 'sport'),
    ('martial_arts', 'Martial Arts', 'sport'),
    ('hiking', 'Hiking', 'sport'),
    ('volleyball', 'Volleyball', 'sport'),
    ('badminton', 'Badminton', 'sport'),
    ('weight_loss', 'Weight Loss', 'goal'),
    ('muscle_gain', 'Muscle Gain', 'goal'),
    ('endurance', 'Endurance', 'goal'),
    ('flexibility', 'Flexibility', 'goal'),
    ('general_fitness', 'General Fitness', 'goal'),
    ('stress_relief', 'Stress Relief', 'goal');
