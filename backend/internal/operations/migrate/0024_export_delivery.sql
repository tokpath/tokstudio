-- Existing files already contain Chinese CSV. Never rewrite their bytes or
-- broaden the scope of a job queued before this migration.
ALTER TABLE operations_exports
    ADD COLUMN locale text NOT NULL DEFAULT 'zh' CHECK (locale IN ('zh','en','ja','ru','hi','ms','th')),
    ADD COLUMN request_scope text NOT NULL DEFAULT '' CHECK (request_scope IN ('','self','platform','subject'));
