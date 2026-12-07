CREATE TRIGGER model_directory_worker_wakeup AFTER UPDATE OF requested_version ON model_directory_settings
 FOR EACH ROW WHEN (NEW.requested_version IS DISTINCT FROM OLD.requested_version)
 EXECUTE FUNCTION notify_portal_worker('model_directory');
