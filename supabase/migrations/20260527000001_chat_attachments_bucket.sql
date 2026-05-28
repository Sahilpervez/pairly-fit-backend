-- supabase/migrations/20260527000001_chat_attachments_bucket.sql
-- Creates the chat-attachments storage bucket (private, 10 MB limit, image-only)
-- and installs RLS policies on storage.objects for the bucket.
--
-- Storage key format: chat/<conversation_id>/<message_id>.<ext>
--   Example: chat/018f5e6c-0001-7000-8000-000000000001/018f5e6c-0001-7000-8000-000000000099.jpg
--
-- RLS participant check: split_part(name, '/', 2)::uuid extracts the conversation_id
-- from the key and passes it to the existing chat_is_participant() helper (created in
-- supabase/migrations/20260525000001_chat_schema_baseline.sql).
--
-- See docs/phase5-supabase-chat-design.md §C.4 and §I.10 for design rationale.
-- See docs/phase5-supabase-chat-brief.md constraint #10 for storage layout decisions.

-- ---------------------------------------------------------------------------
-- 1. Bucket creation
-- ---------------------------------------------------------------------------
INSERT INTO storage.buckets (id, name, public, file_size_limit, allowed_mime_types)
VALUES (
  'chat-attachments',
  'chat-attachments',
  false,
  10485760,  -- 10 MB
  ARRAY['image/jpeg', 'image/png', 'image/webp', 'image/gif']
)
ON CONFLICT (id) DO NOTHING;

-- ---------------------------------------------------------------------------
-- 2. RLS policies on storage.objects
--
-- storage.objects has RLS enabled by default in Supabase — no ENABLE ROW LEVEL
-- SECURITY or FORCE ROW LEVEL SECURITY statement is required or valid here
-- (unlike the chat tables where we issued those DDL statements explicitly in
-- 20260525000002_chat_rls.sql). The policies are scoped to bucket_id.
-- ---------------------------------------------------------------------------

-- SELECT: caller must be a participant in the conversation whose id is the
--         second path segment of the storage key.
CREATE POLICY "chat_attachments_select"
  ON storage.objects
  FOR SELECT
  USING (
    bucket_id = 'chat-attachments'
    AND chat_is_participant(
      split_part(name, '/', 2)::uuid,
      auth.uid()::uuid
    )
  );

-- INSERT: same participant predicate. bucket_id guard prevents mis-targeting.
-- The mobile client PUTs bytes to the presigned URL returned by Go — this INSERT
-- policy is evaluated by Supabase Storage when the presigned token is redeemed.
CREATE POLICY "chat_attachments_insert"
  ON storage.objects
  FOR INSERT
  WITH CHECK (
    bucket_id = 'chat-attachments'
    AND chat_is_participant(
      split_part(name, '/', 2)::uuid,
      auth.uid()::uuid
    )
  );

-- UPDATE: deny. Attachments are immutable once uploaded.
CREATE POLICY "chat_attachments_update_deny"
  ON storage.objects
  FOR UPDATE
  USING (false);

-- DELETE: deny for v1. Sender-scoped deletion requires a join into the messages
-- table (verify sender_id = auth.uid() for the message referencing this key),
-- which is non-trivial in a single RLS predicate and risks cross-table scans on
-- every delete attempt. Deferred to the same phase as §DEFERRED message
-- soft-deletion. Until then, deletion is service_role-only (admin path).
-- See docs/supabase-chat-deferred-features.md §Message soft-deletion.
CREATE POLICY "chat_attachments_delete_deny"
  ON storage.objects
  FOR DELETE
  USING (false);
