-- The export worker verifies the same filters and scope as the report.
ALTER TABLE operations_exports ADD COLUMN report_filter jsonb,
 ADD COLUMN report_scope text NOT NULL DEFAULT '';
