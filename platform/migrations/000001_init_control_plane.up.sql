-- DagForge Control Plane Schema v1
-- Target: PostgreSQL 16+
-- Covers:
--   1. Multi-tenant projects & envelope-encrypted secrets
--   2. Webhook idempotency & deduplication
--   3. Worker registry & BuildKit cache-affinity index
--   4. Transactional SKIP LOCKED job queue with lease recovery
--   5. Pipeline runs, OTel DAG spans, and Phase-3 release approvals

BEGIN;

CREATE EXTENSION IF NOT EXISTS pgcrypto;

-- ---------------------------------------------------------------------------
-- 1. Projects & Secrets
-- ---------------------------------------------------------------------------

CREATE TABLE projects (
    id                      UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    slug                    TEXT NOT NULL UNIQUE,
    repo_url                TEXT NOT NULL,
    default_branch          TEXT NOT NULL DEFAULT 'main',
    dagger_module_path      TEXT NOT NULL DEFAULT '.',
    default_dagger_function TEXT NOT NULL DEFAULT 'ci',
    webhook_secret_nonce    BYTEA,
    webhook_secret_cipher   BYTEA,
    enabled                 BOOLEAN NOT NULL DEFAULT TRUE,
    created_at              TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at              TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE project_secrets (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id      UUID NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    name            TEXT NOT NULL,
    key_version     INT NOT NULL DEFAULT 1,
    nonce           BYTEA NOT NULL,
    ciphertext      BYTEA NOT NULL,
    allow_fork_pr   BOOLEAN NOT NULL DEFAULT FALSE,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (project_id, name)
);

-- ---------------------------------------------------------------------------
-- 2. Webhook Idempotency
-- ---------------------------------------------------------------------------

CREATE TABLE webhook_deliveries (
    provider        TEXT NOT NULL,            -- e.g. 'github', 'gitlab'
    delivery_id     TEXT NOT NULL,            -- X-GitHub-Delivery
    event_type      TEXT NOT NULL,            -- push, pull_request, etc.
    project_id      UUID REFERENCES projects(id) ON DELETE SET NULL,
    payload_sha256  TEXT NOT NULL,
    received_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (provider, delivery_id)
);

-- ---------------------------------------------------------------------------
-- 3. Workers & BuildKit Cache-Affinity Index
-- ---------------------------------------------------------------------------

CREATE TYPE worker_status AS ENUM ('online', 'draining', 'offline');

CREATE TABLE workers (
    id                      TEXT PRIMARY KEY, -- stable pod/host worker ID
    hostname                TEXT NOT NULL,
    dagger_engine_addr      TEXT NOT NULL,
    dagger_engine_version   TEXT NOT NULL DEFAULT '',
    status                  worker_status NOT NULL DEFAULT 'online',
    cpu_slots               INT NOT NULL DEFAULT 4 CHECK (cpu_slots > 0),
    used_slots              INT NOT NULL DEFAULT 0 CHECK (used_slots >= 0),
    disk_usage_pct          DOUBLE PRECISION NOT NULL DEFAULT 0 CHECK (disk_usage_pct >= 0 AND disk_usage_pct <= 100),
    labels                  JSONB NOT NULL DEFAULT '{}'::jsonb,
    last_heartbeat_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    created_at              TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at              TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_workers_online_heartbeat
    ON workers (status, last_heartbeat_at DESC)
    WHERE status = 'online';

-- Tracks warm BuildKit CAS cache affinity per worker/project/branch/module.
CREATE TABLE worker_cache_affinity (
    worker_id           TEXT NOT NULL REFERENCES workers(id) ON DELETE CASCADE,
    project_id          UUID NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    git_branch          TEXT NOT NULL,
    dagger_module_hash  TEXT NOT NULL DEFAULT '',
    run_count           INT NOT NULL DEFAULT 1,
    hit_rate_ema        DOUBLE PRECISION NOT NULL DEFAULT 0.0 CHECK (hit_rate_ema >= 0 AND hit_rate_ema <= 1),
    last_used_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (worker_id, project_id, git_branch)
);

CREATE INDEX idx_affinity_project_branch
    ON worker_cache_affinity (project_id, git_branch, last_used_at DESC);

-- ---------------------------------------------------------------------------
-- 4. Pipeline Runs & SKIP LOCKED Job Queue
-- ---------------------------------------------------------------------------

CREATE TYPE run_status AS ENUM (
    'queued',
    'running',
    'waiting_approval',
    'succeeded',
    'failed',
    'canceled'
);

CREATE TABLE pipeline_runs (
    id                      UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id              UUID NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    trigger_event           TEXT NOT NULL,            -- push | pull_request | manual | schedule
    trigger_actor           TEXT NOT NULL DEFAULT '',
    git_ref                 TEXT NOT NULL,
    git_branch              TEXT NOT NULL,
    commit_sha              TEXT NOT NULL,
    is_fork_pr              BOOLEAN NOT NULL DEFAULT FALSE,
    dagger_module_hash      TEXT NOT NULL DEFAULT '',
    dagger_function         TEXT NOT NULL,
    dagger_args             JSONB NOT NULL DEFAULT '{}'::jsonb,
    status                  run_status NOT NULL DEFAULT 'queued',
    repro_command           TEXT NOT NULL DEFAULT '',
    cache_hit_ratio         DOUBLE PRECISION,
    temporal_workflow_id    TEXT,                     -- nullable: populated in Phase 3 CD mode
    temporal_run_id         TEXT,
    error_summary           TEXT NOT NULL DEFAULT '',
    created_at              TIMESTAMPTZ NOT NULL DEFAULT now(),
    started_at              TIMESTAMPTZ,
    finished_at             TIMESTAMPTZ
);

CREATE INDEX idx_pipeline_runs_project_created
    ON pipeline_runs (project_id, created_at DESC);

CREATE INDEX idx_pipeline_runs_commit
    ON pipeline_runs (project_id, commit_sha);

CREATE TYPE job_status AS ENUM (
    'queued',
    'leased',
    'running',
    'succeeded',
    'failed',
    'canceled'
);

CREATE TABLE run_jobs (
    id                  UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    run_id              UUID NOT NULL UNIQUE REFERENCES pipeline_runs(id) ON DELETE CASCADE,
    project_id          UUID NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    git_branch          TEXT NOT NULL,
    dagger_module_hash  TEXT NOT NULL DEFAULT '',
    status              job_status NOT NULL DEFAULT 'queued',
    priority            INT NOT NULL DEFAULT 100,
    preferred_worker_id TEXT REFERENCES workers(id) ON DELETE SET NULL,
    assigned_worker_id  TEXT REFERENCES workers(id) ON DELETE SET NULL,
    lease_expires_at    TIMESTAMPTZ,
    attempt             INT NOT NULL DEFAULT 0,
    max_attempts        INT NOT NULL DEFAULT 3,
    cancel_requested    BOOLEAN NOT NULL DEFAULT FALSE,
    error_message       TEXT NOT NULL DEFAULT '',
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Fast queue claim index for SELECT ... FOR UPDATE SKIP LOCKED
CREATE INDEX idx_run_jobs_claimable
    ON run_jobs (priority ASC, created_at ASC)
    WHERE status = 'queued';

-- Fast lease reaper index to recover crashed workers
CREATE INDEX idx_run_jobs_expired_lease
    ON run_jobs (lease_expires_at ASC)
    WHERE status IN ('leased', 'running');

-- Notify waiting workers/schedulers when new jobs are enqueued
CREATE OR REPLACE FUNCTION notify_dagforge_job_queued() RETURNS trigger AS $$
BEGIN
    PERFORM pg_notify('dagforge_jobs_queued', NEW.id::text);
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER trg_run_jobs_notify_queued
    AFTER INSERT ON run_jobs
    FOR EACH ROW
    WHEN (NEW.status = 'queued')
    EXECUTE FUNCTION notify_dagforge_job_queued();

-- ---------------------------------------------------------------------------
-- 5. OpenTelemetry DAG Spans (Phase 2 Ready) & Release Approvals (Phase 3 Ready)
-- ---------------------------------------------------------------------------

CREATE TABLE run_spans (
    run_id          UUID NOT NULL REFERENCES pipeline_runs(id) ON DELETE CASCADE,
    trace_id        TEXT NOT NULL,
    span_id         TEXT NOT NULL,
    parent_span_id  TEXT NOT NULL DEFAULT '',
    name            TEXT NOT NULL,
    cached          BOOLEAN NOT NULL DEFAULT FALSE,
    status_code     TEXT NOT NULL DEFAULT 'UNSET',    -- UNSET | OK | ERROR
    started_at      TIMESTAMPTZ NOT NULL,
    ended_at        TIMESTAMPTZ,
    duration_ms     BIGINT NOT NULL DEFAULT 0,
    attributes      JSONB NOT NULL DEFAULT '{}'::jsonb,
    log_excerpt     TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (run_id, span_id)
);

CREATE INDEX idx_run_spans_run_started
    ON run_spans (run_id, started_at ASC);

CREATE TYPE approval_status AS ENUM ('pending', 'approved', 'rejected', 'expired');

CREATE TABLE release_approvals (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    run_id          UUID NOT NULL REFERENCES pipeline_runs(id) ON DELETE CASCADE,
    gate_type       TEXT NOT NULL,                    -- prod_deploy | security_waiver | db_migration
    required_role   TEXT NOT NULL DEFAULT 'owner',
    status          approval_status NOT NULL DEFAULT 'pending',
    approver        TEXT NOT NULL DEFAULT '',
    reason          TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    decided_at      TIMESTAMPTZ
);

CREATE INDEX idx_release_approvals_run_status
    ON release_approvals (run_id, status);

COMMIT;
