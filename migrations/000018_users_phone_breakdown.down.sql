ALTER TABLE users
  DROP COLUMN IF EXISTS phone_country_code,
  DROP COLUMN IF EXISTS phone_national;
