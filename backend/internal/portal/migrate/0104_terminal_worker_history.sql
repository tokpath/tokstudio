CREATE INDEX durable_jobs_completed_object_age ON durable_jobs(completed_at,id)
 WHERE status='completed' AND exhausted_at IS NULL AND (
  (queue='portal-maintenance' AND kind IN ('usage','registration_reward','delivery'))
  OR (queue='portal-image-tasks' AND kind='image_task'));

CREATE INDEX durable_jobs_object_schedule_cycles ON durable_jobs(queue,kind,(regexp_replace(business_key, ':[0-9]+$', '')))
 WHERE kind IN ('usage','image_task','registration_reward','delivery');

CREATE INDEX operations_invoices_global_due_review ON operations_invoices(last_reviewed_at,operator_id)
 WHERE state='issued';
