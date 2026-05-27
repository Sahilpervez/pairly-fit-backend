-- approved-destructive
DELETE FROM vault.secrets WHERE name IN ('pairly_webhook_secret', 'pairly_webhook_url');
