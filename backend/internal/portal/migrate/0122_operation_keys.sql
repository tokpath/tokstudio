-- Human-issued credentials are tied to one existing membership. There is no
-- delegated key, cross-space grant, wildcard grant or reversible token column.
CREATE TABLE portal_operation_keys (
    id uuid PRIMARY KEY,
    operator_id uuid NOT NULL REFERENCES organization_operators(id),
    membership_id uuid NOT NULL REFERENCES organization_staff_memberships(id),
    name text NOT NULL CHECK (length(btrim(name)) BETWEEN 1 AND 100),
    token_hash text NOT NULL UNIQUE,
    hint text NOT NULL,
    status text NOT NULL CHECK (status IN ('active','disabled','revoked')),
    methods jsonb NOT NULL CHECK (jsonb_typeof(methods) = 'array' AND jsonb_array_length(methods)>0),
    version bigint NOT NULL DEFAULT 1,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    last_used_at timestamptz
);
CREATE INDEX portal_operation_keys_space ON portal_operation_keys(operator_id,created_at DESC,id DESC);

-- One row is both the audit fact and, for tools, its deduplication receipt.
-- No raw input, file bytes, invitations, credentials or destination data.
CREATE TABLE portal_operator_activity (
    id uuid PRIMARY KEY,
    operator_id uuid NOT NULL,
    staff_id uuid NOT NULL,
    key_id uuid REFERENCES portal_operation_keys(id),
    source text NOT NULL CHECK (source IN ('staff','tool','credential')),
    method text NOT NULL,
    request_id text NOT NULL,
    task_ref text NOT NULL DEFAULT '',
    target text NOT NULL DEFAULT '',
    result text NOT NULL,
    summary jsonb NOT NULL DEFAULT '{}',
    command_id uuid,
    fingerprint text NOT NULL DEFAULT '',
    receipt jsonb,
    created_at timestamptz NOT NULL,
    UNIQUE (key_id,command_id)
);
CREATE INDEX portal_operator_activity_by_space ON portal_operator_activity(operator_id, created_at DESC, id DESC);
CREATE INDEX portal_operator_activity_by_task ON portal_operator_activity(operator_id,task_ref) WHERE task_ref<>'';
CREATE INDEX portal_operator_activity_by_request ON portal_operator_activity(operator_id,request_id);
CREATE INDEX portal_operator_activity_by_tool ON portal_operator_activity(key_id,created_at DESC,id DESC) WHERE key_id IS NOT NULL;
CREATE UNIQUE INDEX portal_operator_staff_receipt ON portal_operator_activity(operator_id,staff_id,method,command_id) WHERE source='staff' AND command_id IS NOT NULL;
