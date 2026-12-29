package scheduler

import (
	"math"
	"time"

	"github.com/google/uuid"
	"github.com/zrz616/dagforge/platform/internal/domain"
)

// Candidate pairs a live Worker with its optional cache affinity record for a target job.
type Candidate struct {
	Worker   domain.Worker
	Affinity *domain.WorkerAffinity
}

// Config controls cache-affinity scoring weights and health thresholds.
type Config struct {
	HeartbeatTTL       time.Duration
	MaxDiskUsagePct    float64
	WeightBranchMatch  float64
	WeightModuleMatch  float64
	WeightHitRate      float64
	WeightFreshness    float64
	WeightFreeSlots    float64
	WeightDiskPenalty  float64
	FreshnessHalfLife  time.Duration
}

func DefaultConfig() Config {
	return Config{
		HeartbeatTTL:      45 * time.Second,
		MaxDiskUsagePct:   85.0,
		WeightBranchMatch: 40.0,
		WeightModuleMatch: 25.0,
		WeightHitRate:     20.0,
		WeightFreshness:   15.0,
		WeightFreeSlots:   20.0,
		WeightDiskPenalty: 30.0,
		FreshnessHalfLife: 6 * time.Hour,
	}
}

// SelectionResult contains the chosen worker ID and its computed affinity score.
type SelectionResult struct {
	WorkerID string
	Score    float64
	Found    bool
}

// SelectBestWorker chooses the optimal online worker for a job by balancing
// BuildKit local CAS cache affinity against available CPU slots and disk pressure.
func SelectBestWorker(
	candidates []Candidate,
	projectID uuid.UUID,
	gitBranch string,
	daggerModuleHash string,
	now time.Time,
	cfg Config,
) SelectionResult {
	var best SelectionResult
	best.Score = math.Inf(-1)

	for _, c := range candidates {
		w := c.Worker
		if w.Status != domain.WorkerOnline {
			continue
		}
		if now.Sub(w.LastHeartbeatAt) > cfg.HeartbeatTTL {
			continue
		}
		if w.CPUSlots <= 0 || w.UsedSlots >= w.CPUSlots {
			continue
		}
		if w.DiskUsagePct >= cfg.MaxDiskUsagePct {
			continue
		}

		score := scoreCandidate(c, projectID, gitBranch, daggerModuleHash, now, cfg)
		if !best.Found || score > best.Score || (score == best.Score && w.ID < best.WorkerID) {
			best = SelectionResult{
				WorkerID: w.ID,
				Score:    score,
				Found:    true,
			}
		}
	}

	return best
}

func scoreCandidate(
	c Candidate,
	projectID uuid.UUID,
	gitBranch string,
	daggerModuleHash string,
	now time.Time,
	cfg Config,
) float64 {
	w := c.Worker
	freeRatio := float64(w.CPUSlots-w.UsedSlots) / float64(w.CPUSlots)
	diskRatio := w.DiskUsagePct / 100.0

	score := cfg.WeightFreeSlots*freeRatio - cfg.WeightDiskPenalty*diskRatio

	if c.Affinity != nil && c.Affinity.ProjectID == projectID {
		if c.Affinity.GitBranch == gitBranch {
			score += cfg.WeightBranchMatch
		} else {
			// Same repository on a different branch still shares substantial BuildKit layers.
			score += cfg.WeightBranchMatch * 0.5
		}

		if daggerModuleHash != "" && c.Affinity.DaggerModuleHash == daggerModuleHash {
			score += cfg.WeightModuleMatch
		}

		score += cfg.WeightHitRate * clamp01(c.Affinity.HitRateEMA)

		age := now.Sub(c.Affinity.LastUsedAt)
		if age < 0 {
			age = 0
		}
		if cfg.FreshnessHalfLife > 0 {
			decay := math.Pow(0.5, float64(age)/float64(cfg.FreshnessHalfLife))
			score += cfg.WeightFreshness * decay
		}
	}

	return score
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}
