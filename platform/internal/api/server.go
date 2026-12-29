package api

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/google/uuid"
	"github.com/zrz616/dagforge/platform/internal/orchestrator"
	"github.com/zrz616/dagforge/platform/internal/secrets"
	"github.com/zrz616/dagforge/platform/internal/store"
	"github.com/zrz616/dagforge/platform/internal/webhook"
)

type Server struct {
	store  *store.PostgresStore
	orch   orchestrator.Orchestrator
	cipher *secrets.Cipher
	logger *slog.Logger
	mux    *http.ServeMux
}

func NewServer(s *store.PostgresStore, orch orchestrator.Orchestrator, c *secrets.Cipher, logger *slog.Logger) *Server {
	srv := &Server{
		store:  s,
		orch:   orch,
		cipher: c,
		logger: logger,
		mux:    http.NewServeMux(),
	}
	srv.routes()
	return srv
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.mux.HandleFunc("POST /api/v1/projects", s.handleCreateProject)
	s.mux.HandleFunc("POST /api/v1/projects/{slug}/runs", s.handleTriggerRun)
	s.mux.HandleFunc("GET /api/v1/runs", s.handleListRuns)
	s.mux.HandleFunc("GET /api/v1/runs/{id}", s.handleGetRun)
	s.mux.HandleFunc("POST /api/v1/runs/{id}/cancel", s.handleCancelRun)
	s.mux.HandleFunc("POST /api/v1/webhooks/github/{slug}", s.handleGitHubWebhook)
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

type createProjectRequest struct {
	Slug                  string `json:"slug"`
	RepoURL               string `json:"repo_url"`
	DefaultBranch         string `json:"default_branch"`
	DaggerModulePath      string `json:"dagger_module_path"`
	DefaultDaggerFunction string `json:"default_dagger_function"`
	WebhookSecret         string `json:"webhook_secret"`
}

func (s *Server) handleCreateProject(w http.ResponseWriter, r *http.Request) {
	var req createProjectRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body")
		return
	}
	if req.Slug == "" || req.RepoURL == "" {
		writeError(w, http.StatusBadRequest, "slug and repo_url are required")
		return
	}

	var nonce, ciphertext []byte
	if req.WebhookSecret != "" {
		if s.cipher == nil {
			writeError(w, http.StatusInternalServerError, "secret cipher not configured")
			return
		}
		var err error
		nonce, ciphertext, err = s.cipher.Encrypt([]byte(req.WebhookSecret), []byte("webhook:"+req.Slug))
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to encrypt webhook secret")
			return
		}
	}

	proj, err := s.store.CreateProject(r.Context(), store.CreateProjectParams{
		Slug:                  req.Slug,
		RepoURL:               req.RepoURL,
		DefaultBranch:         req.DefaultBranch,
		DaggerModulePath:      req.DaggerModulePath,
		DefaultDaggerFunction: req.DefaultDaggerFunction,
		WebhookSecretNonce:    nonce,
		WebhookSecretCipher:   ciphertext,
	})
	if err != nil {
		s.logger.Error("create project failed", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to create project")
		return
	}
	writeJSON(w, http.StatusCreated, proj)
}

type triggerRunRequest struct {
	GitRef           string            `json:"git_ref"`
	GitBranch        string            `json:"git_branch"`
	CommitSHA        string            `json:"commit_sha"`
	Actor            string            `json:"actor"`
	DaggerModuleHash string            `json:"dagger_module_hash"`
	DaggerFunction   string            `json:"dagger_function"`
	DaggerArgs       map[string]string `json:"dagger_args"`
}

func (s *Server) handleTriggerRun(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	proj, err := s.store.GetProjectBySlug(r.Context(), slug)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "project not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load project")
		return
	}

	var req triggerRunRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body")
		return
	}
	if req.CommitSHA == "" {
		writeError(w, http.StatusBadRequest, "commit_sha is required")
		return
	}
	if req.GitBranch == "" {
		req.GitBranch = proj.DefaultBranch
	}
	if req.GitRef == "" {
		req.GitRef = "refs/heads/" + req.GitBranch
	}

	run, err := s.orch.StartRun(r.Context(), orchestrator.TriggerRequest{
		Project:          proj,
		TriggerEvent:     "manual",
		TriggerActor:     req.Actor,
		GitRef:           req.GitRef,
		GitBranch:        req.GitBranch,
		CommitSHA:        req.CommitSHA,
		DaggerModuleHash: req.DaggerModuleHash,
		DaggerFunction:   req.DaggerFunction,
		DaggerArgs:       req.DaggerArgs,
	})
	if err != nil {
		s.logger.Error("start manual run failed", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to enqueue run")
		return
	}
	writeJSON(w, http.StatusAccepted, run)
}

func (s *Server) handleListRuns(w http.ResponseWriter, r *http.Request) {
	limit := 20
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			limit = n
		}
	}
	runs, err := s.store.ListRuns(r.Context(), limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list runs")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func (s *Server) handleGetRun(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid run id")
		return
	}
	run, err := s.store.GetRun(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "run not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load run")
		return
	}
	writeJSON(w, http.StatusOK, run)
}

func (s *Server) handleCancelRun(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid run id")
		return
	}
	err = s.orch.CancelRun(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "active run not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to cancel run")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "cancel_requested"})
}

func (s *Server) handleGitHubWebhook(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	proj, err := s.store.GetProjectBySlug(r.Context(), slug)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "project not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load project")
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, "failed to read body")
		return
	}

	if len(proj.WebhookSecretCipher) > 0 {
		if s.cipher == nil {
			writeError(w, http.StatusInternalServerError, "secret cipher not configured")
			return
		}
		secretBytes, err := s.cipher.Decrypt(proj.WebhookSecretNonce, proj.WebhookSecretCipher, []byte("webhook:"+proj.Slug))
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to decrypt webhook secret")
			return
		}
		if !webhook.VerifyGitHubSignature(secretBytes, body, r.Header.Get("X-Hub-Signature-256")) {
			writeError(w, http.StatusUnauthorized, "invalid webhook signature")
			return
		}
	}

	eventType := r.Header.Get("X-GitHub-Event")
	deliveryID := r.Header.Get("X-GitHub-Delivery")
	if deliveryID == "" {
		writeError(w, http.StatusBadRequest, "missing X-GitHub-Delivery header")
		return
	}

	isNew, err := s.store.RecordWebhookDelivery(r.Context(), "github", deliveryID, eventType, &proj.ID, webhook.PayloadSHA256(body))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to record delivery")
		return
	}
	if !isNew {
		writeJSON(w, http.StatusOK, map[string]string{"status": "duplicate_ignored"})
		return
	}

	trigger, err := webhook.ParseGitHubEvent(eventType, body)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if trigger.Ignored {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": trigger.IgnoreReason})
		return
	}

	run, err := s.orch.StartRun(r.Context(), orchestrator.TriggerRequest{
		Project:      proj,
		TriggerEvent: trigger.EventType,
		TriggerActor: trigger.Actor,
		GitRef:       trigger.GitRef,
		GitBranch:    trigger.GitBranch,
		CommitSHA:    trigger.CommitSHA,
		IsForkPR:     trigger.IsForkPR,
	})
	if err != nil {
		s.logger.Error("enqueue webhook run failed", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to enqueue run")
		return
	}
	writeJSON(w, http.StatusAccepted, run)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}
