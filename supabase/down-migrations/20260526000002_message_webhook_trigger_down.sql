-- approved-destructive
DROP TRIGGER IF EXISTS trg_new_message_webhook ON public.messages;
DROP FUNCTION IF EXISTS fn_notify_new_message();
