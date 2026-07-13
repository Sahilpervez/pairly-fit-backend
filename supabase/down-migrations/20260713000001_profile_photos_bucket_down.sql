-- approved-destructive: drops profile-photos bucket policies and deletes the bucket.
-- WARNING: deleting the bucket may remove stored profile photo objects.
-- Only run during a schema reset, never in production.

DROP POLICY IF EXISTS "profile_photos_delete_deny" ON storage.objects;
DROP POLICY IF EXISTS "profile_photos_update_deny" ON storage.objects;
DROP POLICY IF EXISTS "profile_photos_insert" ON storage.objects;

DELETE FROM storage.buckets WHERE id = 'profile-photos';
-- approved-destructive
