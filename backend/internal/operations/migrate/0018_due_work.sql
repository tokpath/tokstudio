CREATE INDEX operations_invoices_due_review ON operations_invoices(operator_id,last_reviewed_at,id) WHERE state='issued';
CREATE INDEX operations_exports_expiry ON operations_exports(expires_at,id) WHERE state<>'expired';
CREATE INDEX operations_deliveries_due ON operations_deliveries(next_attempt_at,notification_id) WHERE state='pending';
CREATE INDEX operations_deliveries_expired_lease ON operations_deliveries(lease_until,notification_id) WHERE state='processing';
