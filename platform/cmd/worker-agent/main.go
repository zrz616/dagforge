package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zrz616/dagforge/platform/internal/domain"
	"github.com/zrz616/dagforge/platform/internal/executor"
	"github.com/zrz616/dagforge/platform/internal/store"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	hostname, _ := os.Hostname()
	workerID := envOrDefault("WORKER_ID", hostname)
	dsn := envOrDefault("DATABASE_URL", "postgres://dagforge:dagforge_dev_password@localhost:5432/dagforge?sslmode=disable")
	daggerHost := envOrDefault("DAGGER_RUNNER_HOST", "tcp://localhost:1234")
	otlpEndpoint := os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")
	slots := envIntOrDefault("WORKER_CPU_SLOTS", 4)
	leaseTTL := 30 * time.Second

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		logger.Error("connect postgres failed", "err", err)
		os.Exit(1)
	}
	defer pool.Close()

	pgStore := store.NewPostgresStore(pool)
	runner := executor.NewDaggerRunner(daggerHost, otlpEndpoint)

	workerMeta := domain.Worker{
		ID:               workerID,
		Hostname:         hostname,
		DaggerEngineAddr: daggerHost,
		Status:           domain.WorkerOnline,
		CPUSlots:         slots,
		DiskUsagePct:     0,
	}

	if err := pgStore.RegisterOrHeartbeatWorker(ctx, workerMeta); err != nil {
		logger.Error("initial worker registration failed", "err", err)
		os.Exit(1)
	}
	logger.Info("worker-agent registered", "worker_id", workerID, "dagger_host", daggerHost, "slots", slots)

	// Heartbeat loop
	go func() {
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := pgStore.RegisterOrHeartbeatWorker(ctx, workerMeta); err != nil {
					logger.Error("worker heartbeat failed", "err", err)
				}
			}
		}
	}()

	sem := make(chan struct{}, slots)
	var wg sync.WaitGroup
	pollTicker := time.NewTicker(1 * time.Second)
	defer pollTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			logger.Info("worker-agent draining active jobs")
			wg.Wait()
			return
		case <-pollTicker.C:
			select {
			case sem <- struct{}{}:
			default:
				continue
			}

			job, err := pgStore.ClaimNextJob(ctx, workerID, leaseTTL)
			if errors.Is(err, store.ErrNoJobReady) {
				<-sem
				continue
			}
			if err != nil {
				<-sem
				logger.Error("claim job failed", "err", err)
				continue
			}

			wg.Add(1)
			go func(j domain.RunJob) {
				defer wg.Done()
				defer func() { <-sem }()
				runClaimedJob(ctx, pgStore, runner, workerID, leaseTTL, j, logger)
			}(job)
		}
	}
}

func runClaimedJob(
	parentCtx context.Context,
	pgStore *store.PostgresStore,
	runner executor.Runner,
	workerID string,
	leaseTTL time.Duration,
	job domain.RunJob,
	logger *slog.Logger,
) {
	jobCtx, cancelJob := context.WithCancel(parentCtx)
	defer cancelJob()

	logger.Info("executing job", "job_id", job.ID, "run_id", job.RunID, "function", job.DaggerFunction)

	// Renew lease & propagate UI cancellation to running Dagger session.
	doneRenew := make(chan struct{})
	go func() {
		ticker := time.NewTicker(leaseTTL / 3)
		defer ticker.Stop()
		for {
			select {
			case <-doneRenew:
				return
			case <-jobCtx.Done():
				return
			case <-ticker.C:
				cancelReq, err := pgStore.RenewJobLease(parentCtx, job.ID, workerID, leaseTTL)
				if err != nil {
					logger.Warn("lease renew failed; canceling local execution", "job_id", job.ID, "err", err)
					cancelJob()
					return
				}
				if cancelReq {
					logger.Info("cancellation requested; aborting dagger execution", "job_id", job.ID)
					cancelJob()
					return
				}
			}
		}
	}()

	res, execErr := runner.Execute(jobCtx, job, nil)
	close(doneRenew)

	finalStatus := domain.JobSucceeded
	errMsg := ""
	if execErr != nil {
		if errors.Is(jobCtx.Err(), context.Canceled) {
			finalStatus = domain.JobCanceled
			errMsg = "canceled"
		} else {
			finalStatus = domain.JobFailed
			errMsg = execErr.Error()
		}
	}

	completeCtx, cancelComplete := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelComplete()
	if err := pgStore.CompleteJob(completeCtx, job, workerID, finalStatus, res.CacheHitRatio, errMsg); err != nil {
		logger.Error("complete job failed", "job_id", job.ID, "err", err)
		return
	}
	logger.Info("job finished", "job_id", job.ID, "status", finalStatus)
}

func envOrDefault(k, fallback string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return fallback
}

func envIntOrDefault(k string, fallback int) int {
	if raw := os.Getenv(k); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			return n
		}
	}
	return fallback
}
