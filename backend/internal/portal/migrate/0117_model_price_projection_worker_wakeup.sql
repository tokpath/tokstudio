CREATE TRIGGER model_price_projection_worker_wakeup AFTER UPDATE OF price_projection_requested_version ON model_directory_settings
 FOR EACH ROW WHEN (OLD.price_projection_requested_version IS DISTINCT FROM NEW.price_projection_requested_version)
 EXECUTE FUNCTION notify_portal_worker('model_directory');
