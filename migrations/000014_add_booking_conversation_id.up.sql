-- migrations/000014_add_booking_conversation_id.up.sql
-- Adds a nullable conversation_id column to bookings.
-- Set by booking.Service.Confirm atomically with the status update and the
-- conversation.create.coach_dm outbox enqueue. Null for bookings that have
-- not been confirmed (pending/cancelled pre-confirmation) and for pre-B6
-- bookings that were confirmed before this column existed.
-- Used by booking.Service.Cancel to resolve the conversation_id for the
-- conversation.archive outbox event without a Supabase round-trip.

ALTER TABLE bookings ADD COLUMN conversation_id UUID;
