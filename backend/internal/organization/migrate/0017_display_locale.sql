-- Empty until a person makes an explicit selection. Locale changes are not credential changes.
ALTER TABLE organization_customers
  ADD COLUMN display_locale text NOT NULL DEFAULT ''
  CHECK (display_locale IN ('','zh','en','ja','ru','hi','ms','th'));
