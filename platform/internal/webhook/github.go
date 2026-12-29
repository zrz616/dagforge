package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Trigger represents a normalized Git event ready to be enqueued as a PipelineRun.
type Trigger struct {
	EventType    string
	Actor        string
	GitRef       string
	GitBranch    string
	CommitSHA    string
	RepoFullName string
	IsForkPR     bool
	Ignored      bool
	IgnoreReason string
}

// VerifyGitHubSignature validates X-Hub-Signature-256 using constant-time HMAC-SHA256 comparison.
func VerifyGitHubSignature(secret, payload []byte, signatureHeader string) bool {
	if len(secret) == 0 || !strings.HasPrefix(signatureHeader, "sha256=") {
		return false
	}
	providedHex := strings.TrimPrefix(signatureHeader, "sha256=")
	providedMAC, err := hex.DecodeString(providedHex)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(payload)
	expectedMAC := mac.Sum(nil)
	return hmac.Equal(providedMAC, expectedMAC)
}

// PayloadSHA256 returns the hex-encoded SHA-256 digest of a webhook payload for audit/idempotency records.
func PayloadSHA256(payload []byte) string {
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

type githubPushPayload struct {
	Ref        string `json:"ref"`
	After      string `json:"after"`
	Deleted    bool   `json:"deleted"`
	Pusher     struct{ Name string `json:"name"` } `json:"pusher"`
	Repository struct{ FullName string `json:"full_name"` } `json:"repository"`
}

type githubPRPayload struct {
	Action     string `json:"action"`
	Sender     struct{ Login string `json:"login"` } `json:"sender"`
	Repository struct{ FullName string `json:"full_name"` } `json:"repository"`
	PullRequest struct {
		Number int `json:"number"`
		Head   struct {
			Ref  string `json:"ref"`
			SHA  string `json:"sha"`
			Repo struct{ FullName string `json:"full_name"` } `json:"repo"`
		} `json:"head"`
		Base struct {
			Repo struct{ FullName string `json:"full_name"` } `json:"repo"`
		} `json:"base"`
	} `json:"pull_request"`
}

// ParseGitHubEvent normalizes supported GitHub webhook events (push, pull_request).
func ParseGitHubEvent(eventType string, payload []byte) (Trigger, error) {
	switch eventType {
	case "ping":
		return Trigger{EventType: "ping", Ignored: true, IgnoreReason: "ping event"}, nil

	case "push":
		var p githubPushPayload
		if err := json.Unmarshal(payload, &p); err != nil {
			return Trigger{}, fmt.Errorf("webhook: decode push payload: %w", err)
		}
		if p.Deleted || strings.Trim(p.After, "0") == "" {
			return Trigger{EventType: "push", Ignored: true, IgnoreReason: "branch deleted"}, nil
		}
		branch := strings.TrimPrefix(p.Ref, "refs/heads/")
		return Trigger{
			EventType:    "push",
			Actor:        p.Pusher.Name,
			GitRef:       p.Ref,
			GitBranch:    branch,
			CommitSHA:    p.After,
			RepoFullName: p.Repository.FullName,
		}, nil

	case "pull_request":
		var p githubPRPayload
		if err := json.Unmarshal(payload, &p); err != nil {
			return Trigger{}, fmt.Errorf("webhook: decode pull_request payload: %w", err)
		}
		switch p.Action {
		case "opened", "synchronize", "reopened":
		default:
			return Trigger{
				EventType:    "pull_request",
				Ignored:      true,
				IgnoreReason: "unsupported pull_request action: " + p.Action,
			}, nil
		}
		if p.PullRequest.Head.SHA == "" {
			return Trigger{}, errors.New("webhook: pull_request missing head sha")
		}
		isFork := p.PullRequest.Head.Repo.FullName != "" &&
			p.PullRequest.Base.Repo.FullName != "" &&
			!strings.EqualFold(p.PullRequest.Head.Repo.FullName, p.PullRequest.Base.Repo.FullName)

		return Trigger{
			EventType:    "pull_request",
			Actor:        p.Sender.Login,
			GitRef:       fmt.Sprintf("refs/pull/%d/head", p.PullRequest.Number),
			GitBranch:    p.PullRequest.Head.Ref,
			CommitSHA:    p.PullRequest.Head.SHA,
			RepoFullName: p.Repository.FullName,
			IsForkPR:     isFork,
		}, nil

	default:
		return Trigger{
			EventType:    eventType,
			Ignored:      true,
			IgnoreReason: "unsupported event type: " + eventType,
		}, nil
	}
}
