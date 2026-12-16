-- Staff role and grant changes share the same compare-and-set revision.
ALTER TABLE organization_staff_memberships ADD COLUMN version bigint NOT NULL DEFAULT 1;
