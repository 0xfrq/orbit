-- 0001_initial_schema.up.sql
-- Orbit authoritative metadata schema (PostgreSQL 16).
-- Conventions: UUID primary keys, timestamptz, snake_case, explicit CHECKs for
-- bounded enums, composite foreign keys that keep tenant/project/env coherent.

-- ---------------------------------------------------------------- identity
CREATE TABLE users (
    id                uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    email             text NOT NULL,
    password_hash     text NOT NULL,
    display_name      text NOT NULL,
    email_verified_at timestamptz,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now(),
    deleted_at        timestamptz,
    CONSTRAINT users_email_lowercase CHECK (email = lower(email)),
    CONSTRAINT users_email_length CHECK (char_length(email) BETWEEN 3 AND 320),
    CONSTRAINT users_display_name_length CHECK (char_length(display_name) BETWEEN 1 AND 100),
    CONSTRAINT users_password_hash_present CHECK (char_length(password_hash) >= 20)
);
CREATE UNIQUE INDEX users_email_active_unique ON users (email) WHERE deleted_at IS NULL;

CREATE TABLE refresh_sessions (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id         uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    token_hash      bytea NOT NULL UNIQUE,
    family_id       uuid NOT NULL,
    parent_id       uuid REFERENCES refresh_sessions (id) ON DELETE SET NULL,
    replaced_by     uuid REFERENCES refresh_sessions (id) ON DELETE SET NULL,
    device_metadata jsonb NOT NULL DEFAULT '{}'::jsonb,
    expires_at      timestamptz NOT NULL,
    revoked_at      timestamptz,
    revoked_reason  text NOT NULL DEFAULT '',
    rotated_at      timestamptz,
    created_at      timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT refresh_sessions_token_hash_length CHECK (octet_length(token_hash) = 32)
);
CREATE INDEX refresh_sessions_user_live ON refresh_sessions (user_id, expires_at) WHERE revoked_at IS NULL;
CREATE INDEX refresh_sessions_family ON refresh_sessions (family_id);
CREATE INDEX refresh_sessions_expiry ON refresh_sessions (expires_at);

-- ----------------------------------------------------------- organizations
CREATE TABLE organizations (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name       text NOT NULL,
    slug       text NOT NULL UNIQUE,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT organizations_name_length CHECK (char_length(name) BETWEEN 1 AND 100),
    CONSTRAINT organizations_slug_format CHECK (slug ~ '^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$')
);

CREATE TABLE organization_members (
    organization_id uuid NOT NULL REFERENCES organizations (id) ON DELETE CASCADE,
    user_id         uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    role            text NOT NULL,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (organization_id, user_id),
    CONSTRAINT organization_members_role CHECK (role IN ('owner', 'admin', 'developer', 'viewer'))
);
CREATE INDEX organization_members_user ON organization_members (user_id);

-- ---------------------------------------------------------------- projects
CREATE TABLE projects (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    organization_id uuid NOT NULL REFERENCES organizations (id) ON DELETE CASCADE,
    name            text NOT NULL,
    slug            text NOT NULL,
    description     text NOT NULL DEFAULT '',
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    UNIQUE (organization_id, slug),
    UNIQUE (organization_id, id),
    CONSTRAINT projects_name_length CHECK (char_length(name) BETWEEN 1 AND 100),
    CONSTRAINT projects_slug_format CHECK (slug ~ '^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$'),
    CONSTRAINT projects_description_length CHECK (char_length(description) <= 500)
);
CREATE INDEX projects_org_created ON projects (organization_id, created_at DESC, id DESC);

CREATE TABLE environments (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id uuid NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    name       text NOT NULL,
    slug       text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (project_id, slug),
    UNIQUE (project_id, id),
    CONSTRAINT environments_name_length CHECK (char_length(name) BETWEEN 1 AND 100),
    CONSTRAINT environments_slug_format CHECK (slug ~ '^[a-z0-9]([a-z0-9-]{0,28}[a-z0-9])?$')
);

-- ------------------------------------------------------------ repositories
CREATE TABLE repository_connections (
    id                    uuid PRIMARY KEY,
    organization_id       uuid NOT NULL REFERENCES organizations (id) ON DELETE CASCADE,
    provider              text NOT NULL,
    installation_id       text NOT NULL DEFAULT '',
    repository_identifier text NOT NULL,
    default_branch        text NOT NULL DEFAULT 'main',
    credential_ciphertext bytea,
    credential_key_version integer,
    credential_hint       text NOT NULL DEFAULT '',
    created_at            timestamptz NOT NULL DEFAULT now(),
    updated_at            timestamptz NOT NULL DEFAULT now(),
    UNIQUE (organization_id, provider, repository_identifier),
    CONSTRAINT repository_connections_provider CHECK (provider IN ('github')),
    CONSTRAINT repository_connections_identifier CHECK (repository_identifier ~ '^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$'),
    CONSTRAINT repository_connections_branch_format CHECK (default_branch ~ '^[A-Za-z0-9._/-]{1,200}$'),
    CONSTRAINT repository_connections_credential_pair CHECK ((credential_ciphertext IS NULL) = (credential_key_version IS NULL))
);

-- ------------------------------------------------------------ applications
CREATE TABLE applications (
    id                    uuid PRIMARY KEY,
    project_id            uuid NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    name                  text NOT NULL,
    slug                  text NOT NULL,
    repository_id         uuid REFERENCES repository_connections (id) ON DELETE SET NULL,
    default_branch        text NOT NULL DEFAULT 'main',
    build_configuration   jsonb NOT NULL DEFAULT '{"strategy":"dockerfile","dockerfile":"Dockerfile","context":"."}'::jsonb,
    runtime_configuration jsonb NOT NULL DEFAULT '{"port":8080,"replicas":1,"cpuRequest":"100m","cpuLimit":"500m","memoryRequest":"128Mi","memoryLimit":"512Mi","readinessPath":"/","livenessPath":"/","startupPath":"/","startupFailureThreshold":30,"startupPeriodSeconds":2}'::jsonb,
    created_at            timestamptz NOT NULL DEFAULT now(),
    updated_at            timestamptz NOT NULL DEFAULT now(),
    UNIQUE (project_id, slug),
    UNIQUE (project_id, id),
    CONSTRAINT applications_name_length CHECK (char_length(name) BETWEEN 1 AND 100),
    CONSTRAINT applications_slug_format CHECK (slug ~ '^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$'),
    CONSTRAINT applications_branch_format CHECK (default_branch ~ '^[A-Za-z0-9._/-]{1,200}$'),
    CONSTRAINT applications_build_config_object CHECK (jsonb_typeof(build_configuration) = 'object'),
    CONSTRAINT applications_runtime_config_object CHECK (jsonb_typeof(runtime_configuration) = 'object')
);
CREATE INDEX applications_project_created ON applications (project_id, created_at DESC, id DESC);

-- ------------------------------------------------------------- deployments
CREATE TABLE deployments (
    id                         uuid PRIMARY KEY,
    project_id                 uuid NOT NULL,
    application_id             uuid NOT NULL,
    environment_id             uuid NOT NULL,
    release_number             bigint NOT NULL,
    kind                       text NOT NULL DEFAULT 'deploy',
    status                     text NOT NULL,
    status_reason              text NOT NULL DEFAULT '',
    branch                     text NOT NULL DEFAULT '',
    commit_sha                 text NOT NULL DEFAULT '',
    commit_message             text NOT NULL DEFAULT '',
    image_ref                  text NOT NULL DEFAULT '',
    image_digest               text NOT NULL DEFAULT '',
    desired_state              jsonb NOT NULL DEFAULT '{}'::jsonb,
    observed_state             jsonb NOT NULL DEFAULT '{}'::jsonb,
    requested_by               uuid REFERENCES users (id) ON DELETE SET NULL,
    requested_by_kind          text NOT NULL DEFAULT 'user',
    source                     jsonb NOT NULL DEFAULT '{}'::jsonb,
    build_configuration        jsonb NOT NULL DEFAULT '{}'::jsonb,
    runtime_configuration      jsonb NOT NULL DEFAULT '{}'::jsonb,
    variables_snapshot         jsonb NOT NULL DEFAULT '{}'::jsonb,
    secrets_snapshot           bytea,
    secrets_snapshot_key_version integer,
    rollback_of                uuid REFERENCES deployments (id) ON DELETE SET NULL,
    supersedes_id              uuid REFERENCES deployments (id) ON DELETE SET NULL,
    ingress_url                text NOT NULL DEFAULT '',
    cancel_requested_at        timestamptz,
    worker_id                  text NOT NULL DEFAULT '',
    last_heartbeat_at          timestamptz,
    started_at                 timestamptz,
    completed_at               timestamptz,
    created_at                 timestamptz NOT NULL DEFAULT now(),
    updated_at                 timestamptz NOT NULL DEFAULT now(),
    UNIQUE (application_id, release_number),
    FOREIGN KEY (project_id, application_id) REFERENCES applications (project_id, id) ON DELETE CASCADE,
    FOREIGN KEY (project_id, environment_id) REFERENCES environments (project_id, id) ON DELETE CASCADE,
    CONSTRAINT deployments_release_positive CHECK (release_number > 0),
    CONSTRAINT deployments_kind CHECK (kind IN ('deploy', 'rollback')),
    CONSTRAINT deployments_status CHECK (status IN (
        'QUEUED', 'FETCHING_SOURCE', 'BUILDING', 'PUSHING_IMAGE', 'DEPLOYING',
        'WAITING_FOR_READINESS', 'RUNNING', 'FAILED', 'CANCELLING', 'CANCELLED',
        'ROLLING_BACK', 'ROLLED_BACK')),
    CONSTRAINT deployments_commit_sha_format CHECK (commit_sha = '' OR commit_sha ~ '^[0-9a-f]{40}$'),
    CONSTRAINT deployments_requested_by_kind CHECK (requested_by_kind IN ('user', 'system', 'reconciler')),
    CONSTRAINT deployments_terminal_completed CHECK ((status IN ('RUNNING', 'FAILED', 'CANCELLED', 'ROLLED_BACK')) = (completed_at IS NOT NULL)),
    CONSTRAINT deployments_rollback_target CHECK ((kind = 'rollback') = (rollback_of IS NOT NULL)),
    CONSTRAINT deployments_secrets_snapshot_pair CHECK ((secrets_snapshot IS NULL) = (secrets_snapshot_key_version IS NULL))
);

-- At most one in-flight pipeline per application + environment. RUNNING is a
-- successful settled state that a later release (or rollback) may supersede.
CREATE UNIQUE INDEX deployments_one_inflight_per_app_env
    ON deployments (application_id, environment_id)
    WHERE status NOT IN ('RUNNING', 'FAILED', 'CANCELLED', 'ROLLED_BACK');
CREATE INDEX deployments_app_created ON deployments (application_id, created_at DESC, id DESC);
CREATE INDEX deployments_env_created ON deployments (environment_id, created_at DESC, id DESC);
CREATE INDEX deployments_inflight_heartbeat ON deployments (status, last_heartbeat_at) WHERE status NOT IN ('RUNNING', 'FAILED', 'CANCELLED', 'ROLLED_BACK');
CREATE INDEX deployments_cancel_requested ON deployments (cancel_requested_at) WHERE cancel_requested_at IS NOT NULL AND status NOT IN ('RUNNING', 'FAILED', 'CANCELLED', 'ROLLED_BACK');
CREATE INDEX deployments_rollback_of ON deployments (rollback_of) WHERE rollback_of IS NOT NULL;

-- Per-environment runtime state: which release is current, the last observed
-- status from the agent, and the operator-requested replica count.
CREATE TABLE application_runtimes (
    project_id            uuid NOT NULL,
    application_id        uuid NOT NULL,
    environment_id        uuid NOT NULL,
    current_deployment_id uuid REFERENCES deployments (id) ON DELETE SET NULL,
    desired_replicas      integer NOT NULL,
    runtime_status        jsonb NOT NULL DEFAULT '{}'::jsonb,
    runtime_updated_at    timestamptz,
    updated_at            timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (application_id, environment_id),
    CONSTRAINT application_runtimes_desired_replicas CHECK (desired_replicas BETWEEN 0 AND 50),
    FOREIGN KEY (project_id, application_id) REFERENCES applications (project_id, id) ON DELETE CASCADE,
    FOREIGN KEY (project_id, environment_id) REFERENCES environments (project_id, id) ON DELETE CASCADE
);
CREATE INDEX application_runtimes_env ON application_runtimes (environment_id);
CREATE INDEX application_runtimes_current ON application_runtimes (current_deployment_id) WHERE current_deployment_id IS NOT NULL;

CREATE TABLE deployment_attempts (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    deployment_id   uuid NOT NULL REFERENCES deployments (id) ON DELETE CASCADE,
    attempt_number  integer NOT NULL,
    worker_identifier text NOT NULL,
    status          text NOT NULL,
    started_at      timestamptz NOT NULL DEFAULT now(),
    completed_at    timestamptz,
    error_code      text NOT NULL DEFAULT '',
    error_message   text NOT NULL DEFAULT '',
    UNIQUE (deployment_id, attempt_number),
    CONSTRAINT deployment_attempts_number_positive CHECK (attempt_number > 0),
    CONSTRAINT deployment_attempts_status CHECK (status IN ('STARTED', 'COMPLETED', 'FAILED', 'ABANDONED'))
);

CREATE TABLE deployment_events (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    seq           bigserial NOT NULL UNIQUE,
    deployment_id uuid NOT NULL REFERENCES deployments (id) ON DELETE CASCADE,
    event_type    text NOT NULL,
    message       text NOT NULL DEFAULT '',
    metadata      jsonb NOT NULL DEFAULT '{}'::jsonb,
    created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX deployment_events_deployment ON deployment_events (deployment_id, seq);

CREATE TABLE deployment_logs (
    id            bigserial PRIMARY KEY,
    deployment_id uuid NOT NULL REFERENCES deployments (id) ON DELETE CASCADE,
    stream        text NOT NULL,
    message       text NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT deployment_logs_stream CHECK (stream IN ('build', 'deploy', 'system')),
    CONSTRAINT deployment_logs_message_length CHECK (char_length(message) <= 8192)
);
CREATE INDEX deployment_logs_deployment ON deployment_logs (deployment_id, id);

CREATE TABLE deployment_artifacts (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    deployment_id uuid NOT NULL REFERENCES deployments (id) ON DELETE CASCADE,
    artifact_type text NOT NULL,
    object_key    text NOT NULL,
    checksum      text NOT NULL DEFAULT '',
    size_bytes    bigint NOT NULL DEFAULT 0,
    created_at    timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT deployment_artifacts_type CHECK (artifact_type IN ('build_log', 'deployment_plan')),
    CONSTRAINT deployment_artifacts_size CHECK (size_bytes >= 0)
);
CREATE INDEX deployment_artifacts_deployment ON deployment_artifacts (deployment_id);

-- ------------------------------------------------------------- operations
CREATE TABLE operations (
    id                   uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    organization_id      uuid NOT NULL REFERENCES organizations (id) ON DELETE CASCADE,
    operation_type       text NOT NULL,
    target_resource_type text NOT NULL,
    target_resource_id   uuid,
    idempotency_key      text,
    request_hash         text NOT NULL DEFAULT '',
    status               text NOT NULL,
    result_resource_id   uuid,
    response_code        integer,
    created_at           timestamptz NOT NULL DEFAULT now(),
    completed_at         timestamptz,
    CONSTRAINT operations_status CHECK (status IN ('PENDING', 'COMPLETED', 'FAILED')),
    CONSTRAINT operations_idempotency_key_length CHECK (idempotency_key IS NULL OR char_length(idempotency_key) BETWEEN 8 AND 200),
    CONSTRAINT operations_completed_consistency CHECK ((status = 'PENDING') = (completed_at IS NULL))
);
CREATE UNIQUE INDEX operations_idempotency_unique
    ON operations (organization_id, idempotency_key) WHERE idempotency_key IS NOT NULL;
CREATE INDEX operations_org_created ON operations (organization_id, created_at DESC, id DESC);

CREATE TABLE outbox_events (
    id             uuid PRIMARY KEY,
    aggregate_type text NOT NULL,
    aggregate_id   uuid NOT NULL,
    event_type     text NOT NULL,
    subject        text NOT NULL,
    payload        jsonb NOT NULL,
    headers        jsonb NOT NULL DEFAULT '{}'::jsonb,
    attempts       integer NOT NULL DEFAULT 0,
    last_error     text NOT NULL DEFAULT '',
    available_at   timestamptz NOT NULL DEFAULT now(),
    published_at   timestamptz,
    created_at     timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT outbox_attempts_nonnegative CHECK (attempts >= 0)
);
CREATE INDEX outbox_pending ON outbox_events (available_at, created_at) WHERE published_at IS NULL;
CREATE INDEX outbox_published_cleanup ON outbox_events (published_at) WHERE published_at IS NOT NULL;

CREATE TABLE processed_messages (
    consumer_name text NOT NULL,
    message_id    text NOT NULL,
    processed_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (consumer_name, message_id)
);
CREATE INDEX processed_messages_cleanup ON processed_messages (processed_at);

-- --------------------------------------------- environment configuration
CREATE TABLE environment_variables (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    environment_id uuid NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    name           text NOT NULL,
    value          text NOT NULL,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    UNIQUE (environment_id, name),
    CONSTRAINT environment_variables_name CHECK (name ~ '^[A-Z][A-Z0-9_]{0,127}$'),
    CONSTRAINT environment_variables_value_length CHECK (char_length(value) <= 16384)
);

CREATE TABLE environment_secrets (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    environment_id uuid NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    secret_name    text NOT NULL,
    encrypted_value bytea NOT NULL,
    key_version    integer NOT NULL,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    UNIQUE (environment_id, secret_name),
    CONSTRAINT environment_secrets_name CHECK (secret_name ~ '^[A-Z][A-Z0-9_]{0,127}$'),
    CONSTRAINT environment_secrets_key_version CHECK (key_version > 0),
    CONSTRAINT environment_secrets_ciphertext_length CHECK (octet_length(encrypted_value) >= 28)
);

-- ------------------------------------------------------------------ audit
CREATE TABLE audit_logs (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    organization_id uuid NOT NULL REFERENCES organizations (id) ON DELETE CASCADE,
    actor_id        uuid REFERENCES users (id) ON DELETE SET NULL,
    action          text NOT NULL,
    resource_type   text NOT NULL,
    resource_id     uuid,
    metadata        jsonb NOT NULL DEFAULT '{}'::jsonb,
    created_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX audit_logs_org_time ON audit_logs (organization_id, created_at DESC, id DESC);

-- ------------------------------------------------------ runtime telemetry
CREATE TABLE worker_heartbeats (
    worker_id        text PRIMARY KEY,
    component        text NOT NULL,
    started_at       timestamptz NOT NULL DEFAULT now(),
    last_heartbeat_at timestamptz NOT NULL DEFAULT now(),
    processed_jobs   bigint NOT NULL DEFAULT 0,
    version          text NOT NULL DEFAULT '',
    CONSTRAINT worker_heartbeats_component CHECK (component IN ('worker', 'outbox', 'reconciler')),
    CONSTRAINT worker_heartbeats_jobs CHECK (processed_jobs >= 0)
);
CREATE INDEX worker_heartbeats_component ON worker_heartbeats (component, last_heartbeat_at DESC);

CREATE TABLE runtime_samples (
    id               bigserial PRIMARY KEY,
    application_id   uuid NOT NULL REFERENCES applications (id) ON DELETE CASCADE,
    deployment_id    uuid REFERENCES deployments (id) ON DELETE SET NULL,
    cpu_millicores   integer NOT NULL,
    memory_bytes     bigint NOT NULL,
    ready_replicas   integer NOT NULL,
    desired_replicas integer NOT NULL,
    sampled_at       timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT runtime_samples_cpu_nonnegative CHECK (cpu_millicores >= 0),
    CONSTRAINT runtime_samples_memory_nonnegative CHECK (memory_bytes >= 0),
    CONSTRAINT runtime_samples_replicas_nonnegative CHECK (ready_replicas >= 0 AND desired_replicas >= 0)
);
CREATE INDEX runtime_samples_app_time ON runtime_samples (application_id, sampled_at DESC);
