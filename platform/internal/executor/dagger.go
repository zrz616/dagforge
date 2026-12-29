package executor

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/zrz616/dagforge/platform/internal/domain"
)

// Result captures execution output and telemetry summary from a Dagger run.
type Result struct {
	Output        string
	CacheHitRatio *float64
}

// Runner executes a claimed RunJob against a Dagger Engine.
type Runner interface {
	Execute(ctx context.Context, job domain.RunJob, decryptedSecrets map[string]string) (Result, error)
}

// DaggerRunner drives a persistent Dagger Engine (via DAGGER_RUNNER_HOST) using the Dagger CLI/SDK
// while forwarding OpenTelemetry traces to the Control Plane and isolating secrets via env bindings.
type DaggerRunner struct {
	DaggerBinary      string
	RunnerHost        string
	OTLPEndpoint      string
	WorkspaceBaseDir  string
}

func NewDaggerRunner(runnerHost, otlpEndpoint string) *DaggerRunner {
	return &DaggerRunner{
		DaggerBinary:     "dagger",
		RunnerHost:       runnerHost,
		OTLPEndpoint:     otlpEndpoint,
		WorkspaceBaseDir: filepath.Join(os.TempDir(), "dagforge-workspaces"),
	}
}

func (r *DaggerRunner) Execute(ctx context.Context, job domain.RunJob, decryptedSecrets map[string]string) (Result, error) {
	if err := os.MkdirAll(r.WorkspaceBaseDir, 0o750); err != nil {
		return Result{}, fmt.Errorf("executor: create workspace base dir: %w", err)
	}
	workDir, err := os.MkdirTemp(r.WorkspaceBaseDir, "run-"+job.RunID.String()+"-*")
	if err != nil {
		return Result{}, fmt.Errorf("executor: create temp workspace: %w", err)
	}
	defer os.RemoveAll(workDir)

	if err := cloneCommit(ctx, job.RepoURL, job.CommitSHA, workDir); err != nil {
		return Result{}, err
	}

	args := []string{"call", "--progress=plain"}
	if job.DaggerModulePath != "" && job.DaggerModulePath != "." {
		args = append(args, "-m", job.DaggerModulePath)
	}
	args = append(args, job.DaggerFunction)

	keys := make([]string, 0, len(job.DaggerArgs))
	for k := range job.DaggerArgs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		args = append(args, fmt.Sprintf("--%s=%s", k, job.DaggerArgs[k]))
	}

	// Inject secrets exclusively via Dagger `env:<NAME>` Secret references so plaintext
	// never appears in CLI args, BuildKit cache keys, or OTel span attributes.
	env := append(os.Environ(),
		"DAGGER_RUNNER_HOST="+r.RunnerHost,
		"DAGFORGE_RUN_ID="+job.RunID.String(),
	)
	if r.OTLPEndpoint != "" {
		env = append(env,
			"OTEL_EXPORTER_OTLP_ENDPOINT="+r.OTLPEndpoint,
			"OTEL_RESOURCE_ATTRIBUTES=dagforge.run_id="+job.RunID.String(),
		)
	}

	if !job.IsForkPR {
		secretKeys := make([]string, 0, len(decryptedSecrets))
		for k := range decryptedSecrets {
			secretKeys = append(secretKeys, k)
		}
		sort.Strings(secretKeys)
		for _, k := range secretKeys {
			envKey := "DAGFORGE_SECRET_" + strings.ToUpper(k)
			flag := strings.ToLower(strings.ReplaceAll(k, "_", "-"))
			args = append(args, fmt.Sprintf("--%s=env:%s", flag, envKey))
			env = append(env, envKey+"="+decryptedSecrets[k])
		}
	}

	cmd := exec.CommandContext(ctx, r.DaggerBinary, args...)
	cmd.Dir = workDir
	cmd.Env = env

	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf

	if err := cmd.Run(); err != nil {
		return Result{Output: buf.String()}, fmt.Errorf("executor: dagger call failed: %w", err)
	}
	return Result{Output: buf.String()}, nil
}

func cloneCommit(ctx context.Context, repoURL, commitSHA, destDir string) error {
	runGit := func(args ...string) error {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = destDir
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("executor: git %s failed: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	if err := runGit("init"); err != nil {
		return err
	}
	if err := runGit("remote", "add", "origin", repoURL); err != nil {
		return err
	}
	if err := runGit("fetch", "--depth=1", "origin", commitSHA); err != nil {
		return err
	}
	return runGit("checkout", "FETCH_HEAD")
}
