-- approved-destructive: drops all bucket policies and deletes the bucket.
-- WARNING: CASCADE deletes all stored objects in the chat-attachments bucket.
-- Only run during a schema reset, never in production.

DROP POLICY IF EXISTS "chat_attachments_delete_deny" ON storage.objects;
DROP POLICY IF EXISTS "chat_attachments_update_deny" ON storage.objects;
DROP POLICY IF EXISTS "chat_attachments_insert" ON storage.objects;
DROP POLICY IF EXISTS "chat_attachments_select" ON storage.objects;

DELETE FROM storage.buckets WHERE id = 'chat-attachments';
-- approved-destructive
