package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zrz616/dagforge/platform/internal/domain"
	"github.com/zrz616/dagforge/platform/internal/scheduler"
)

var (
	ErrNotFound     = errors.New("store: record not found")
	ErrNoJobReady   = errors.New("store: no claimable job")
	ErrDuplicate    = errors.New("store: duplicate record")
)

// PostgresStore implements persistence, transactional SKIP LOCKED job scheduling,
// lease recovery, and BuildKit cache-affinity indexing on PostgreSQL 16+.
type PostgresStore struct {
	pool *pgxpool.Pool
}

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool}
}

type CreateProjectParams struct {
	Slug                  string
	RepoURL               string
	DefaultBranch         string
	DaggerModulePath      string
	DefaultDaggerFunction string
	WebhookSecretNonce    []byte
	WebhookSecretCipher   []byte
}

func (s *PostgresStore) CreateProject(ctx context.Context, p CreateProjectParams) (domain.Project, error) {
	if p.DefaultBranch == "" {
		p.DefaultBranch = "main"
	}
	if p.DaggerModulePath == "" {
		p.DaggerModulePath = "."
	}
	if p.DefaultDaggerFunction == "" {
		p.DefaultDaggerFunction = "ci"
	}

	var out domain.Project
	err := s.pool.QueryRow(ctx, `
		INSERT INTO projects (
			slug, repo_url, default_branch, dagger_module_path, default_dagger_function,
			webhook_secret_nonce, webhook_secret_cipher
		) VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING id, slug, repo_url, default_branch, dagger_module_path, default_dagger_function,
		          webhook_secret_nonce, webhook_secret_cipher, enabled, created_at, updated_at
	`, p.Slug, p.RepoURL, p.DefaultBranch, p.DaggerModulePath, p.DefaultDaggerFunction,
		p.WebhookSecretNonce, p.WebhookSecretCipher,
	).Scan(
		&out.ID, &out.Slug, &out.RepoURL, &out.DefaultBranch, &out.DaggerModulePath,
		&out.DefaultDaggerFunction, &out.WebhookSecretNonce, &out.WebhookSecretCipher,
		&out.Enabled, &out.CreatedAt, &out.UpdatedAt,
	)
	if err != nil {
		return domain.Project{}, fmt.Errorf("store: create project: %w", err)
	}
	return out, nil
}

func (s *PostgresStore) GetProjectBySlug(ctx context.Context, slug string) (domain.Project, error) {
	var out domain.Project
	err := s.pool.QueryRow(ctx, `
		SELECT id, slug, repo_url, default_branch, dagger_module_path, default_dagger_function,
		       webhook_secret_nonce, webhook_secret_cipher, enabled, created_at, updated_at
		FROM projects
		WHERE slug = $1
	`, slug).Scan(
		&out.ID, &out.Slug, &out.RepoURL, &out.DefaultBranch, &out.DaggerModulePath,
		&out.DefaultDaggerFunction, &out.WebhookSecretNonce, &out.WebhookSecretCipher,
		&out.Enabled, &out.CreatedAt, &out.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Project{}, ErrNotFound
	}
	if err != nil {
		return domain.Project{}, fmt.Errorf("store: get project by slug: %w", err)
	}
	return out, nil
}

// RecordWebhookDelivery returns true if this delivery_id is new, or false if it was already processed.
func (s *PostgresStore) RecordWebhookDelivery(ctx context.Context, provider, deliveryID, eventType string, projectID *uuid.UUID, payloadSHA256 string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO webhook_deliveries (provider, delivery_id, event_type, project_id, payload_sha256)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (provider, delivery_id) DO NOTHING
	`, provider, deliveryID, eventType, projectID, payloadSHA256)
	if err != nil {
		return false, fmt.Errorf("store: record webhook delivery: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func (s *PostgresStore) ListWorkerCandidates(ctx context.Context, projectID uuid.UUID, gitBranch string) ([]scheduler.Candidate, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT w.id, w.hostname, w.dagger_engine_addr, w.dagger_engine_version,
		       w.status, w.cpu_slots, w.used_slots, w.disk_usage_pct, w.last_heartbeat_at,
		       a.project_id, a.git_branch, a.dagger_module_hash, a.run_count, a.hit_rate_ema, a.last_used_at
		FROM workers w
		LEFT JOIN LATERAL (
			SELECT project_id, git_branch, dagger_module_hash, run_count, hit_rate_ema, last_used_at
			FROM worker_cache_affinity
			WHERE worker_id = w.id AND project_id = $1
			ORDER BY (git_branch = $2) DESC, last_used_at DESC
			LIMIT 1
		) a ON TRUE
		WHERE w.status = 'online'
	`, projectID, gitBranch)
	if err != nil {
		return nil, fmt.Errorf("store: list worker candidates: %w", err)
	}
	defer rows.Close()

	var candidates []scheduler.Candidate
	for rows.Next() {
		var w domain.Worker
		var status string
		var affProjectID *uuid.UUID
		var affBranch, affModuleHash *string
		var affRunCount *int
		var affHitRate *float64
		var affLastUsed *time.Time

		if err := rows.Scan(
			&w.ID, &w.Hostname, &w.DaggerEngineAddr, &w.DaggerEngineVersion,
			&status, &w.CPUSlots, &w.UsedSlots, &w.DiskUsagePct, &w.LastHeartbeatAt,
			&affProjectID, &affBranch, &affModuleHash, &affRunCount, &affHitRate, &affLastUsed,
		); err != nil {
			return nil, fmt.Errorf("store: scan worker candidate: %w", err)
		}
		w.Status = domain.WorkerStatus(status)

		cand := scheduler.Candidate{Worker: w}
		if affProjectID != nil && affBranch != nil && affRunCount != nil && affHitRate != nil && affLastUsed != nil {
			modHash := ""
			if affModuleHash != nil {
				modHash = *affModuleHash
			}
			cand.Affinity = &domain.WorkerAffinity{
				WorkerID:         w.ID,
				ProjectID:        *affProjectID,
				GitBranch:        *affBranch,
				DaggerModuleHash: modHash,
				RunCount:         *affRunCount,
				HitRateEMA:       *affHitRate,
				LastUsedAt:       *affLastUsed,
			}
		}
		candidates = append(candidates, cand)
	}
	return candidates, rows.Err()
}

type EnqueueRunParams struct {
	ProjectID         uuid.UUID
	TriggerEvent      string
	TriggerActor      string
	GitRef            string
	GitBranch         string
	CommitSHA         string
	IsForkPR          bool
	DaggerModuleHash  string
	DaggerFunction    string
	DaggerArgs        map[string]string
	ReproCommand      string
	Priority          int
	PreferredWorkerID *string
}

// EnqueueRun atomically creates a pipeline_runs row and a queued run_jobs row.
func (s *PostgresStore) EnqueueRun(ctx context.Context, p EnqueueRunParams) (domain.PipelineRun, error) {
	if p.Priority == 0 {
		p.Priority = 100
	}
	if p.DaggerArgs == nil {
		p.DaggerArgs = map[string]string{}
	}
	argsJSON, err := json.Marshal(p.DaggerArgs)
	if err != nil {
		return domain.PipelineRun{}, fmt.Errorf("store: marshal dagger args: %w", err)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return domain.PipelineRun{}, fmt.Errorf("store: begin enqueue tx: %w", err)
	}
	defer tx.Rollback(ctx)

	var run domain.PipelineRun
	var status string
	var rawArgs []byte
	err = tx.QueryRow(ctx, `
		INSERT INTO pipeline_runs (
			project_id, trigger_event, trigger_actor, git_ref, git_branch, commit_sha,
			is_fork_pr, dagger_module_hash, dagger_function, dagger_args, status, repro_command
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 'queued', $11)
		RETURNING id, project_id, trigger_event, trigger_actor, git_ref, git_branch, commit_sha,
		          is_fork_pr, dagger_module_hash, dagger_function, dagger_args, status,
		          repro_command, created_at
	`, p.ProjectID, p.TriggerEvent, p.TriggerActor, p.GitRef, p.GitBranch, p.CommitSHA,
		p.IsForkPR, p.DaggerModuleHash, p.DaggerFunction, argsJSON, p.ReproCommand,
	).Scan(
		&run.ID, &run.ProjectID, &run.TriggerEvent, &run.TriggerActor, &run.GitRef,
		&run.GitBranch, &run.CommitSHA, &run.IsForkPR, &run.DaggerModuleHash,
		&run.DaggerFunction, &rawArgs, &status, &run.ReproCommand, &run.CreatedAt,
	)
	if err != nil {
		return domain.PipelineRun{}, fmt.Errorf("store: insert pipeline_run: %w", err)
	}
	run.Status = domain.RunStatus(status)
	_ = json.Unmarshal(rawArgs, &run.DaggerArgs)

	_, err = tx.Exec(ctx, `
		INSERT INTO run_jobs (
			run_id, project_id, git_branch, dagger_module_hash,
			status, priority, preferred_worker_id
		) VALUES ($1, $2, $3, $4, 'queued', $5, $6)
	`, run.ID, p.ProjectID, p.GitBranch, p.DaggerModuleHash, p.Priority, p.PreferredWorkerID)
	if err != nil {
		return domain.PipelineRun{}, fmt.Errorf("store: insert run_job: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return domain.PipelineRun{}, fmt.Errorf("store: commit enqueue tx: %w", err)
	}
	return run, nil
}

func (s *PostgresStore) RegisterOrHeartbeatWorker(ctx context.Context, w domain.Worker) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO workers (
			id, hostname, dagger_engine_addr, dagger_engine_version,
			status, cpu_slots, disk_usage_pct, last_heartbeat_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, now(), now())
		ON CONFLICT (id) DO UPDATE SET
			hostname = EXCLUDED.hostname,
			dagger_engine_addr = EXCLUDED.dagger_engine_addr,
			dagger_engine_version = EXCLUDED.dagger_engine_version,
			status = EXCLUDED.status,
			cpu_slots = EXCLUDED.cpu_slots,
			disk_usage_pct = EXCLUDED.disk_usage_pct,
			last_heartbeat_at = now(),
			updated_at = now()
	`, w.ID, w.Hostname, w.DaggerEngineAddr, w.DaggerEngineVersion,
		string(w.Status), w.CPUSlots, w.DiskUsagePct,
	)
	if err != nil {
		return fmt.Errorf("store: worker heartbeat: %w", err)
	}
	return nil
}

// ClaimNextJob atomically claims the highest-priority job using FOR UPDATE SKIP LOCKED,
// prioritizing jobs that have cache affinity for this workerID.
func (s *PostgresStore) ClaimNextJob(ctx context.Context, workerID string, leaseTTL time.Duration) (domain.RunJob, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return domain.RunJob{}, fmt.Errorf("store: begin claim tx: %w", err)
	}
	defer tx.Rollback(ctx)

	var job domain.RunJob
	var rawArgs []byte
	var status string
	leaseUntil := time.Now().UTC().Add(leaseTTL)

	err = tx.QueryRow(ctx, `
		WITH next_job AS (
			SELECT id
			FROM run_jobs
			WHERE status = 'queued'
			  AND cancel_requested = FALSE
			  AND (
			      preferred_worker_id = $1
			      OR preferred_worker_id IS NULL
			      OR created_at < now() - interval '15 seconds'
			  )
			ORDER BY (preferred_worker_id = $1) DESC, priority ASC, created_at ASC
			FOR UPDATE SKIP LOCKED
			LIMIT 1
		)
		UPDATE run_jobs j
		SET status = 'running',
		    assigned_worker_id = $1,
		    lease_expires_at = $2,
		    attempt = j.attempt + 1,
		    updated_at = now()
		FROM next_job nj
		JOIN pipeline_runs r ON r.id = (SELECT run_id FROM run_jobs WHERE id = nj.id)
		JOIN projects p ON p.id = r.project_id
		WHERE j.id = nj.id
		RETURNING j.id, j.run_id, j.project_id, p.repo_url, r.commit_sha, j.git_branch,
		          p.dagger_module_path, j.dagger_module_hash, r.dagger_function, r.dagger_args,
		          r.is_fork_pr, j.status, j.priority, j.preferred_worker_id, j.assigned_worker_id,
		          j.lease_expires_at, j.attempt, j.max_attempts, j.cancel_requested
	`, workerID, leaseUntil).Scan(
		&job.ID, &job.RunID, &job.ProjectID, &job.RepoURL, &job.CommitSHA, &job.GitBranch,
		&job.DaggerModulePath, &job.DaggerModuleHash, &job.DaggerFunction, &rawArgs,
		&job.IsForkPR, &status, &job.Priority, &job.PreferredWorkerID, &job.AssignedWorkerID,
		&job.LeaseExpiresAt, &job.Attempt, &job.MaxAttempts, &job.CancelRequested,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.RunJob{}, ErrNoJobReady
	}
	if err != nil {
		return domain.RunJob{}, fmt.Errorf("store: claim job: %w", err)
	}
	job.Status = domain.JobStatus(status)
	_ = json.Unmarshal(rawArgs, &job.DaggerArgs)

	if _, err := tx.Exec(ctx, `
		UPDATE pipeline_runs
		SET status = 'running', started_at = COALESCE(started_at, now())
		WHERE id = $1
	`, job.RunID); err != nil {
		return domain.RunJob{}, fmt.Errorf("store: mark run running: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		UPDATE workers SET used_slots = used_slots + 1, updated_at = now() WHERE id = $1
	`, workerID); err != nil {
		return domain.RunJob{}, fmt.Errorf("store: increment worker slots: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return domain.RunJob{}, fmt.Errorf("store: commit claim tx: %w", err)
	}
	return job, nil
}

// RenewJobLease extends the lease of a running job and returns whether cancellation was requested.
func (s *PostgresStore) RenewJobLease(ctx context.Context, jobID uuid.UUID, workerID string, leaseTTL time.Duration) (cancelRequested bool, err error) {
	leaseUntil := time.Now().UTC().Add(leaseTTL)
	err = s.pool.QueryRow(ctx, `
		UPDATE run_jobs
		SET lease_expires_at = $3, updated_at = now()
		WHERE id = $1 AND assigned_worker_id = $2 AND status = 'running'
		RETURNING cancel_requested
	`, jobID, workerID, leaseUntil).Scan(&cancelRequested)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, ErrNotFound
	}
	return cancelRequested, err
}

// CompleteJob records terminal execution state, releases the worker slot, and updates BuildKit cache affinity.
func (s *PostgresStore) CompleteJob(ctx context.Context, job domain.RunJob, workerID string, finalStatus domain.JobStatus, cacheHitRatio *float64, errMsg string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("store: begin complete tx: %w", err)
	}
	defer tx.Rollback(ctx)

	_, err = tx.Exec(ctx, `
		UPDATE run_jobs
		SET status = $2, lease_expires_at = NULL, error_message = $3, updated_at = now()
		WHERE id = $1
	`, job.ID, string(finalStatus), errMsg)
	if err != nil {
		return fmt.Errorf("store: update run_job complete: %w", err)
	}

	runStatus := domain.RunStatus(finalStatus)
	_, err = tx.Exec(ctx, `
		UPDATE pipeline_runs
		SET status = $2, cache_hit_ratio = COALESCE($3, cache_hit_ratio),
		    error_summary = $4, finished_at = now()
		WHERE id = $1
	`, job.RunID, string(runStatus), cacheHitRatio, errMsg)
	if err != nil {
		return fmt.Errorf("store: update pipeline_run complete: %w", err)
	}

	_, err = tx.Exec(ctx, `
		UPDATE workers SET used_slots = GREATEST(used_slots - 1, 0), updated_at = now() WHERE id = $1
	`, workerID)
	if err != nil {
		return fmt.Errorf("store: decrement worker slots: %w", err)
	}

	hitRate := 0.0
	if cacheHitRatio != nil {
		hitRate = *cacheHitRatio
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO worker_cache_affinity (
			worker_id, project_id, git_branch, dagger_module_hash, run_count, hit_rate_ema, last_used_at
		) VALUES ($1, $2, $3, $4, 1, $5, now())
		ON CONFLICT (worker_id, project_id, git_branch) DO UPDATE SET
			dagger_module_hash = EXCLUDED.dagger_module_hash,
			run_count = worker_cache_affinity.run_count + 1,
			hit_rate_ema = 0.7 * worker_cache_affinity.hit_rate_ema + 0.3 * EXCLUDED.hit_rate_ema,
			last_used_at = now()
	`, workerID, job.ProjectID, job.GitBranch, job.DaggerModuleHash, hitRate)
	if err != nil {
		return fmt.Errorf("store: upsert worker cache affinity: %w", err)
	}

	return tx.Commit(ctx)
}

// ReapExpiredLeases recovers jobs held by crashed workers: requeuing if attempts remain, otherwise failing.
func (s *PostgresStore) ReapExpiredLeases(ctx context.Context) (requeued int64, failed int64, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("store: begin reap tx: %w", err)
	}
	defer tx.Rollback(ctx)

	// Requeue expired jobs with remaining attempts
	tagRequeued, err := tx.Exec(ctx, `
		WITH expired AS (
			SELECT id, run_id, assigned_worker_id
			FROM run_jobs
			WHERE status IN ('leased', 'running')
			  AND lease_expires_at < now()
			  AND attempt < max_attempts
			FOR UPDATE SKIP LOCKED
		),
		release_workers AS (
			UPDATE workers w
			SET used_slots = GREATEST(w.used_slots - sub.cnt, 0), updated_at = now()
			FROM (
				SELECT assigned_worker_id, COUNT(*) AS cnt
				FROM expired
				WHERE assigned_worker_id IS NOT NULL
				GROUP BY assigned_worker_id
			) sub
			WHERE w.id = sub.assigned_worker_id
		)
		UPDATE run_jobs j
		SET status = 'queued',
		    assigned_worker_id = NULL,
		    lease_expires_at = NULL,
		    error_message = 'worker lease expired; requeued automatically',
		    updated_at = now()
		FROM expired e
		WHERE j.id = e.id
	`)
	if err != nil {
		return 0, 0, fmt.Errorf("store: requeue expired leases: %w", err)
	}

	// Mark expired jobs that exhausted max_attempts as failed
	tagFailed, err := tx.Exec(ctx, `
		WITH exhausted AS (
			SELECT id, run_id, assigned_worker_id
			FROM run_jobs
			WHERE status IN ('leased', 'running')
			  AND lease_expires_at < now()
			  AND attempt >= max_attempts
			FOR UPDATE SKIP LOCKED
		),
		fail_runs AS (
			UPDATE pipeline_runs r
			SET status = 'failed', error_summary = 'worker lease expired after max attempts', finished_at = now()
			FROM exhausted e
			WHERE r.id = e.run_id
		),
		release_workers AS (
			UPDATE workers w
			SET used_slots = GREATEST(w.used_slots - sub.cnt, 0), updated_at = now()
			FROM (
				SELECT assigned_worker_id, COUNT(*) AS cnt
				FROM exhausted
				WHERE assigned_worker_id IS NOT NULL
				GROUP BY assigned_worker_id
			) sub
			WHERE w.id = sub.assigned_worker_id
		)
		UPDATE run_jobs j
		SET status = 'failed',
		    lease_expires_at = NULL,
		    error_message = 'worker lease expired after max attempts',
		    updated_at = now()
		FROM exhausted e
		WHERE j.id = e.id
	`)
	if err != nil {
		return 0, 0, fmt.Errorf("store: fail exhausted leases: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, 0, fmt.Errorf("store: commit reap tx: %w", err)
	}
	return tagRequeued.RowsAffected(), tagFailed.RowsAffected(), nil
}

func (s *PostgresStore) RequestCancelRun(ctx context.Context, runID uuid.UUID) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	tag, err := tx.Exec(ctx, `
		UPDATE run_jobs
		SET cancel_requested = TRUE,
		    status = CASE WHEN status = 'queued' THEN 'canceled'::job_status ELSE status END,
		    updated_at = now()
		WHERE run_id = $1 AND status IN ('queued', 'leased', 'running')
	`, runID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}

	_, err = tx.Exec(ctx, `
		UPDATE pipeline_runs
		SET status = CASE WHEN status = 'queued' THEN 'canceled'::run_status ELSE status END,
		    finished_at = CASE WHEN status = 'queued' THEN now() ELSE finished_at END
		WHERE id = $1
	`, runID)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *PostgresStore) GetRun(ctx context.Context, runID uuid.UUID) (domain.PipelineRun, error) {
	var run domain.PipelineRun
	var status string
	var rawArgs []byte
	err := s.pool.QueryRow(ctx, `
		SELECT id, project_id, trigger_event, trigger_actor, git_ref, git_branch, commit_sha,
		       is_fork_pr, dagger_module_hash, dagger_function, dagger_args, status,
		       repro_command, cache_hit_ratio, temporal_workflow_id, error_summary,
		       created_at, started_at, finished_at
		FROM pipeline_runs
		WHERE id = $1
	`, runID).Scan(
		&run.ID, &run.ProjectID, &run.TriggerEvent, &run.TriggerActor, &run.GitRef,
		&run.GitBranch, &run.CommitSHA, &run.IsForkPR, &run.DaggerModuleHash,
		&run.DaggerFunction, &rawArgs, &status, &run.ReproCommand, &run.CacheHitRatio,
		&run.TemporalWorkflowID, &run.ErrorSummary, &run.CreatedAt, &run.StartedAt, &run.FinishedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.PipelineRun{}, ErrNotFound
	}
	if err != nil {
		return domain.PipelineRun{}, err
	}
	run.Status = domain.RunStatus(status)
	_ = json.Unmarshal(rawArgs, &run.DaggerArgs)
	return run, nil
}

func (s *PostgresStore) ListRuns(ctx context.Context, limit int) ([]domain.PipelineRun, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, project_id, trigger_event, trigger_actor, git_ref, git_branch, commit_sha,
		       is_fork_pr, dagger_module_hash, dagger_function, dagger_args, status,
		       repro_command, cache_hit_ratio, temporal_workflow_id, error_summary,
		       created_at, started_at, finished_at
		FROM pipeline_runs
		ORDER BY created_at DESC
		LIMIT $1
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var runs []domain.PipelineRun
	for rows.Next() {
		var run domain.PipelineRun
		var status string
		var rawArgs []byte
		if err := rows.Scan(
			&run.ID, &run.ProjectID, &run.TriggerEvent, &run.TriggerActor, &run.GitRef,
			&run.GitBranch, &run.CommitSHA, &run.IsForkPR, &run.DaggerModuleHash,
			&run.DaggerFunction, &rawArgs, &status, &run.ReproCommand, &run.CacheHitRatio,
			&run.TemporalWorkflowID, &run.ErrorSummary, &run.CreatedAt, &run.StartedAt, &run.FinishedAt,
		); err != nil {
			return nil, err
		}
		run.Status = domain.RunStatus(status)
		_ = json.Unmarshal(rawArgs, &run.DaggerArgs)
		runs = append(runs, run)
	}
	return runs, rows.Err()
}
