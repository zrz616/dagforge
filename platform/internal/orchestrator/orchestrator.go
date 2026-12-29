package orchestrator

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/zrz616/dagforge/platform/internal/domain"
	"github.com/zrz616/dagforge/platform/internal/scheduler"
	"github.com/zrz616/dagforge/platform/internal/store"
)

// TriggerRequest carries all inputs needed to schedule a new CI or CD pipeline run.
type TriggerRequest struct {
	Project          domain.Project
	TriggerEvent     string
	TriggerActor     string
	GitRef           string
	GitBranch        string
	CommitSHA        string
	IsForkPR         bool
	DaggerModuleHash string
	DaggerFunction   string
	DaggerArgs       map[string]string
	SecretNames      []string
	Priority         int
}

// Orchestrator decouples the Control Plane API from the underlying execution backend.
// Phase 1 uses PostgresOrchestrator (SKIP LOCKED + Cache Affinity);
// Phase 3 plugs in TemporalOrchestrator for durable multi-stage CD releases.
type Orchestrator interface {
	StartRun(ctx context.Context, req TriggerRequest) (domain.PipelineRun, error)
	CancelRun(ctx context.Context, runID uuid.UUID) error
}

// PostgresOrchestrator schedules runs directly into PostgreSQL with BuildKit cache-affinity hints.
type PostgresOrchestrator struct {
	store     *store.PostgresStore
	schedCfg  scheduler.Config
}

func NewPostgresOrchestrator(s *store.PostgresStore, cfg scheduler.Config) *PostgresOrchestrator {
	return &PostgresOrchestrator{
		store:    s,
		schedCfg: cfg,
	}
}

func (o *PostgresOrchestrator) StartRun(ctx context.Context, req TriggerRequest) (domain.PipelineRun, error) {
	fn := req.DaggerFunction
	if fn == "" {
		fn = req.Project.DefaultDaggerFunction
	}
	branch := req.GitBranch
	if branch == "" {
		branch = req.Project.DefaultBranch
	}

	var preferredWorker *string
	if candidates, err := o.store.ListWorkerCandidates(ctx, req.Project.ID, branch); err == nil {
		sel := scheduler.SelectBestWorker(candidates, req.Project.ID, branch, req.DaggerModuleHash, time.Now().UTC(), o.schedCfg)
		if sel.Found {
			id := sel.WorkerID
			preferredWorker = &id
		}
	}

	repro := domain.BuildLocalReproCommand(
		req.Project.DaggerModulePath,
		fn,
		req.CommitSHA,
		req.DaggerArgs,
		req.SecretNames,
	)

	return o.store.EnqueueRun(ctx, store.EnqueueRunParams{
		ProjectID:         req.Project.ID,
		TriggerEvent:      req.TriggerEvent,
		TriggerActor:      req.TriggerActor,
		GitRef:            req.GitRef,
		GitBranch:         branch,
		CommitSHA:         req.CommitSHA,
		IsForkPR:          req.IsForkPR,
		DaggerModuleHash:  req.DaggerModuleHash,
		DaggerFunction:    fn,
		DaggerArgs:        req.DaggerArgs,
		ReproCommand:      repro,
		Priority:          req.Priority,
		PreferredWorkerID: preferredWorker,
	})
}

func (o *PostgresOrchestrator) CancelRun(ctx context.Context, runID uuid.UUID) error {
	return o.store.RequestCancelRun(ctx, runID)
}
