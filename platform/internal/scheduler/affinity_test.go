package scheduler

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/zrz616/dagforge/platform/internal/domain"
)

func TestSelectBestWorker_PrefersWarmCacheAffinity(t *testing.T) {
	now := time.Now().UTC()
	projectID := uuid.New()
	cfg := DefaultConfig()

	candidates := []Candidate{
		{
			Worker: domain.Worker{
				ID:              "worker-cold",
				Status:          domain.WorkerOnline,
				CPUSlots:        4,
				UsedSlots:       0,
				DiskUsagePct:    20,
				LastHeartbeatAt: now.Add(-5 * time.Second),
			},
		},
		{
			Worker: domain.Worker{
				ID:              "worker-warm",
				Status:          domain.WorkerOnline,
				CPUSlots:        4,
				UsedSlots:       1,
				DiskUsagePct:    45,
				LastHeartbeatAt: now.Add(-5 * time.Second),
			},
			Affinity: &domain.WorkerAffinity{
				WorkerID:         "worker-warm",
				ProjectID:        projectID,
				GitBranch:        "main",
				DaggerModuleHash: "modhash-1",
				HitRateEMA:       0.92,
				LastUsedAt:       now.Add(-10 * time.Minute),
			},
		},
	}

	res := SelectBestWorker(candidates, projectID, "main", "modhash-1", now, cfg)
	if !res.Found {
		t.Fatal("expected a worker to be selected")
	}
	if res.WorkerID != "worker-warm" {
		t.Fatalf("expected worker-warm due to BuildKit cache affinity, got %s (score=%.2f)", res.WorkerID, res.Score)
	}
}

func TestSelectBestWorker_FiltersUnhealthyAndFullWorkers(t *testing.T) {
	now := time.Now().UTC()
	projectID := uuid.New()
	cfg := DefaultConfig()

	candidates := []Candidate{
		{
			Worker: domain.Worker{
				ID:              "worker-stale",
				Status:          domain.WorkerOnline,
				CPUSlots:        4,
				UsedSlots:       0,
				DiskUsagePct:    10,
				LastHeartbeatAt: now.Add(-2 * time.Minute),
			},
		},
		{
			Worker: domain.Worker{
				ID:              "worker-disk-full",
				Status:          domain.WorkerOnline,
				CPUSlots:        4,
				UsedSlots:       0,
				DiskUsagePct:    90,
				LastHeartbeatAt: now,
			},
		},
		{
			Worker: domain.Worker{
				ID:              "worker-busy",
				Status:          domain.WorkerOnline,
				CPUSlots:        2,
				UsedSlots:       2,
				DiskUsagePct:    30,
				LastHeartbeatAt: now,
			},
		},
		{
			Worker: domain.Worker{
				ID:              "worker-healthy",
				Status:          domain.WorkerOnline,
				CPUSlots:        4,
				UsedSlots:       1,
				DiskUsagePct:    40,
				LastHeartbeatAt: now.Add(-3 * time.Second),
			},
		},
	}

	res := SelectBestWorker(candidates, projectID, "main", "", now, cfg)
	if !res.Found || res.WorkerID != "worker-healthy" {
		t.Fatalf("expected worker-healthy, got found=%v id=%s", res.Found, res.WorkerID)
	}
}
