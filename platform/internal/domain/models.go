package domain

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
)

type WorkerStatus string

const (
	WorkerOnline   WorkerStatus = "online"
	WorkerDraining WorkerStatus = "draining"
	WorkerOffline  WorkerStatus = "offline"
)

type RunStatus string

const (
	RunQueued          RunStatus = "queued"
	RunRunning         RunStatus = "running"
	RunWaitingApproval RunStatus = "waiting_approval"
	RunSucceeded       RunStatus = "succeeded"
	RunFailed          RunStatus = "failed"
	RunCanceled        RunStatus = "canceled"
)

type JobStatus string

const (
	JobQueued    JobStatus = "queued"
	JobLeased    JobStatus = "leased"
	JobRunning   JobStatus = "running"
	JobSucceeded JobStatus = "succeeded"
	JobFailed    JobStatus = "failed"
	JobCanceled  JobStatus = "canceled"
)

type Project struct {
	ID                    uuid.UUID `json:"id"`
	Slug                  string    `json:"slug"`
	RepoURL               string    `json:"repo_url"`
	DefaultBranch         string    `json:"default_branch"`
	DaggerModulePath      string    `json:"dagger_module_path"`
	DefaultDaggerFunction string    `json:"default_dagger_function"`
	WebhookSecretNonce    []byte    `json:"-"`
	WebhookSecretCipher   []byte    `json:"-"`
	Enabled               bool      `json:"enabled"`
	CreatedAt             time.Time `json:"created_at"`
	UpdatedAt             time.Time `json:"updated_at"`
}

type Worker struct {
	ID                  string       `json:"id"`
	Hostname            string       `json:"hostname"`
	DaggerEngineAddr    string       `json:"dagger_engine_addr"`
	DaggerEngineVersion string       `json:"dagger_engine_version"`
	Status              WorkerStatus `json:"status"`
	CPUSlots            int          `json:"cpu_slots"`
	UsedSlots           int          `json:"used_slots"`
	DiskUsagePct        float64      `json:"disk_usage_pct"`
	LastHeartbeatAt     time.Time    `json:"last_heartbeat_at"`
}

type WorkerAffinity struct {
	WorkerID         string    `json:"worker_id"`
	ProjectID        uuid.UUID `json:"project_id"`
	GitBranch        string    `json:"git_branch"`
	DaggerModuleHash string    `json:"dagger_module_hash"`
	RunCount         int       `json:"run_count"`
	HitRateEMA       float64   `json:"hit_rate_ema"`
	LastUsedAt       time.Time `json:"last_used_at"`
}

type PipelineRun struct {
	ID                 uuid.UUID         `json:"id"`
	ProjectID          uuid.UUID         `json:"project_id"`
	TriggerEvent       string            `json:"trigger_event"`
	TriggerActor       string            `json:"trigger_actor"`
	GitRef             string            `json:"git_ref"`
	GitBranch          string            `json:"git_branch"`
	CommitSHA          string            `json:"commit_sha"`
	IsForkPR           bool              `json:"is_fork_pr"`
	DaggerModuleHash   string            `json:"dagger_module_hash"`
	DaggerFunction     string            `json:"dagger_function"`
	DaggerArgs         map[string]string `json:"dagger_args"`
	Status             RunStatus         `json:"status"`
	ReproCommand       string            `json:"repro_command"`
	CacheHitRatio      *float64          `json:"cache_hit_ratio,omitempty"`
	TemporalWorkflowID *string           `json:"temporal_workflow_id,omitempty"`
	ErrorSummary       string            `json:"error_summary,omitempty"`
	CreatedAt          time.Time         `json:"created_at"`
	StartedAt          *time.Time        `json:"started_at,omitempty"`
	FinishedAt         *time.Time        `json:"finished_at,omitempty"`
}

type RunJob struct {
	ID                uuid.UUID  `json:"id"`
	RunID             uuid.UUID  `json:"run_id"`
	ProjectID         uuid.UUID  `json:"project_id"`
	RepoURL           string     `json:"repo_url,omitempty"`
	CommitSHA         string     `json:"commit_sha,omitempty"`
	GitBranch         string     `json:"git_branch"`
	DaggerModulePath  string     `json:"dagger_module_path,omitempty"`
	DaggerModuleHash  string     `json:"dagger_module_hash"`
	DaggerFunction    string     `json:"dagger_function,omitempty"`
	DaggerArgs        map[string]string `json:"dagger_args,omitempty"`
	IsForkPR          bool       `json:"is_fork_pr"`
	Status            JobStatus  `json:"status"`
	Priority          int        `json:"priority"`
	PreferredWorkerID *string    `json:"preferred_worker_id,omitempty"`
	AssignedWorkerID  *string    `json:"assigned_worker_id,omitempty"`
	LeaseExpiresAt    *time.Time `json:"lease_expires_at,omitempty"`
	Attempt           int        `json:"attempt"`
	MaxAttempts       int        `json:"max_attempts"`
	CancelRequested   bool       `json:"cancel_requested"`
	ErrorMessage      string     `json:"error_message,omitempty"`
}

// BuildLocalReproCommand generates a copy-pasteable Dagger CLI command that lets
// developers reproduce a CI run locally with identical commit and non-secret args.
func BuildLocalReproCommand(modulePath, function string, commitSHA string, args map[string]string, secretNames []string) string {
	parts := []string{"dagger", "call"}
	if modulePath != "" && modulePath != "." {
		parts = append(parts, "-m", shellQuote(modulePath))
	}
	parts = append(parts, function)

	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("--%s=%s", k, shellQuote(args[k])))
	}

	sortedSecrets := append([]string(nil), secretNames...)
	sort.Strings(sortedSecrets)
	for _, s := range sortedSecrets {
		flag := strings.ToLower(strings.ReplaceAll(s, "_", "-"))
		parts = append(parts, fmt.Sprintf("--%s=env:%s", flag, s))
	}

	cmd := strings.Join(parts, " ")
	if commitSHA != "" {
		return fmt.Sprintf("git checkout %s && %s", commitSHA, cmd)
	}
	return cmd
}

func shellQuote(v string) string {
	if v == "" {
		return "''"
	}
	if !strings.ContainsAny(v, " \t\n'\"\\$`!&|;<>()") {
		return v
	}
	return "'" + strings.ReplaceAll(v, "'", `'\''`) + "'"
}
