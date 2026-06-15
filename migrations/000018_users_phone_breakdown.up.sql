ALTER TABLE users
  ADD COLUMN phone_country_code TEXT,
  ADD COLUMN phone_national     TEXT;
-- NOTE: existing `phone` column already holds full E.164. No backfill needed
-- for existing rows; new phone signups will write all three columns.
