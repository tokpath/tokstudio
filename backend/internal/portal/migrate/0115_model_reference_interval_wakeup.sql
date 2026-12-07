CREATE TRIGGER model_pricing_interval_worker_wakeup AFTER UPDATE OF sync_interval_hours ON model_pricing_settings
 FOR EACH ROW WHEN (OLD.sync_interval_hours IS DISTINCT FROM NEW.sync_interval_hours)
 EXECUTE FUNCTION notify_portal_worker('model_pricing');

CREATE TRIGGER model_directory_interval_worker_wakeup AFTER UPDATE OF sync_interval_hours ON model_directory_settings
 FOR EACH ROW WHEN (OLD.sync_interval_hours IS DISTINCT FROM NEW.sync_interval_hours)
 EXECUTE FUNCTION notify_portal_worker('model_directory');
