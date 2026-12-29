package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zrz616/dagforge/platform/internal/api"
	"github.com/zrz616/dagforge/platform/internal/orchestrator"
	"github.com/zrz616/dagforge/platform/internal/scheduler"
	"github.com/zrz616/dagforge/platform/internal/secrets"
	"github.com/zrz616/dagforge/platform/internal/store"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	dsn := envOrDefault("DATABASE_URL", "postgres://dagforge:dagforge_dev_password@localhost:5432/dagforge?sslmode=disable")
	listenAddr := envOrDefault("LISTEN_ADDR", ":8080")

	var cipher *secrets.Cipher
	if masterKeyB64 := os.Getenv("DAGFORGE_MASTER_KEY_B64"); masterKeyB64 != "" {
		var err error
		cipher, err = secrets.NewCipherFromBase64(masterKeyB64)
		if err != nil {
			logger.Error("invalid DAGFORGE_MASTER_KEY_B64", "err", err)
			os.Exit(1)
		}
	} else {
		logger.Warn("DAGFORGE_MASTER_KEY_B64 not set; encrypted secret operations will be disabled")
	}

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		logger.Error("connect postgres failed", "err", err)
		os.Exit(1)
	}
	defer pool.Close()

	if err := pool.Ping(ctx); err != nil {
		logger.Error("ping postgres failed", "err", err)
		os.Exit(1)
	}

	pgStore := store.NewPostgresStore(pool)
	orch := orchestrator.NewPostgresOrchestrator(pgStore, scheduler.DefaultConfig())
	srv := api.NewServer(pgStore, orch, cipher, logger)

	// Background lease reaper recovers crashed worker jobs automatically.
	go func() {
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				requeued, failed, err := pgStore.ReapExpiredLeases(ctx)
				if err != nil {
					logger.Error("reap expired leases failed", "err", err)
					continue
				}
				if requeued > 0 || failed > 0 {
					logger.Info("reaped expired job leases", "requeued", requeued, "failed", failed)
				}
			}
		}
	}()

	httpSrv := &http.Server{
		Addr:              listenAddr,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		logger.Info("dagforge control-plane listening", "addr", listenAddr)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("http server error", "err", err)
			stop()
		}
	}()

	<-ctx.Done()
	logger.Info("shutting down control-plane")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutdownCtx)
}

func envOrDefault(k, fallback string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return fallback
}
