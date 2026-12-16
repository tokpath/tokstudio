-- A machine request is private even from a different tool of the same employee.
ALTER TABLE operations_exports ADD COLUMN tool_id uuid;
CREATE INDEX operations_exports_requester ON operations_exports(operator_id,requested_by,tool_id,created_at DESC,id DESC);
