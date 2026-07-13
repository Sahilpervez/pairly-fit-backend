-- supabase/migrations/20260713000001_profile_photos_bucket.sql
-- Creates the public profile-photos storage bucket (10 MB limit, image-only)
-- and installs owner-scoped insert-only RLS policies on storage.objects.
--
-- Backend key format: profile-photos/<user_id>/<photo_uuid>.<ext>
-- Supabase storage.objects.name stores the path inside the bucket:
--   <user_id>/<photo_uuid>.<ext>
--
-- See docs/backend-p123-design.md for profile-photo upload design rationale.

-- ---------------------------------------------------------------------------
-- 1. Bucket creation
-- ---------------------------------------------------------------------------
INSERT INTO storage.buckets (id, name, public, file_size_limit, allowed_mime_types)
VALUES (
  'profile-photos',
  'profile-photos',
  true,
  10485760,
  ARRAY['image/jpeg', 'image/png', 'image/webp']
)
ON CONFLICT (id) DO NOTHING;

-- ---------------------------------------------------------------------------
-- 2. RLS policies on storage.objects
--
-- Public bucket: no SELECT policy is needed for reads via /object/public/*.
-- Uploads are issued through service-role presigned URLs, but this INSERT policy
-- keeps direct storage writes owner-scoped in depth.
-- ---------------------------------------------------------------------------

CREATE POLICY "profile_photos_insert"
  ON storage.objects
  FOR INSERT
  WITH CHECK (
    bucket_id = 'profile-photos'
    AND split_part(name, '/', 1)::uuid = auth.uid()::uuid
  );

CREATE POLICY "profile_photos_update_deny"
  ON storage.objects
  FOR UPDATE
  USING (false);

CREATE POLICY "profile_photos_delete_deny"
  ON storage.objects
  FOR DELETE
  USING (false);
