BEGIN;

DROP TABLE IF EXISTS release_approvals;
DROP TYPE IF EXISTS approval_status;

DROP TABLE IF EXISTS run_spans;

DROP TRIGGER IF EXISTS trg_run_jobs_notify_queued ON run_jobs;
DROP FUNCTION IF EXISTS notify_dagforge_job_queued();
DROP TABLE IF EXISTS run_jobs;
DROP TYPE IF EXISTS job_status;

DROP TABLE IF EXISTS pipeline_runs;
DROP TYPE IF EXISTS run_status;

DROP TABLE IF EXISTS worker_cache_affinity;
DROP TABLE IF EXISTS workers;
DROP TYPE IF EXISTS worker_status;

DROP TABLE IF EXISTS webhook_deliveries;
DROP TABLE IF EXISTS project_secrets;
DROP TABLE IF EXISTS projects;

COMMIT;
